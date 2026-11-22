package service

import (
	"context"
	"fmt"
	"log"
	"sort"
	"strconv"
	"time"

	"dataverification/models"
	"dataverification/queries"

	"go.mongodb.org/mongo-driver/mongo"
)

type MongoDBInstance struct {
	Client *mongo.Client
	Ctx    context.Context
	Store  RowStore
}

func (md MongoDBInstance) Collection(dbName, collName string) *mongo.Collection {
	return md.Client.Database(dbName).Collection(collName)
}

// Summary describes one verification run.
type Summary struct {
	Sellers      int // sellers found for the window
	Written      int // rows written to the store
	WithFindings int // sellers with at least one dashboard finding
	Duration     time.Duration
}

func (md MongoDBInstance) VerifySellers(startDate, endDate time.Time) (Summary, error) {
	began := time.Now()
	query := queries.GetSellerVerificationQuery(startDate, endDate)

	// Retry to ride out brief Mongo connectivity blips.
	var profileCursor *mongo.Cursor
	var err error
	for range 5 {
		profileCursor, err = md.Collection("seller_auth_db", "profiles").Aggregate(context.Background(), query)
		if err == nil {
			break
		}
		time.Sleep(15 * time.Second)
	}
	if err != nil {
		return Summary{}, err
	}
	defer profileCursor.Close(md.Ctx)
	verifiedSellers := []*models.Profiles{}
	if err := profileCursor.All(md.Ctx, &verifiedSellers); err != nil {
		return Summary{}, err
	}

	verifier, err := NewDashboardVerifier()
	if err != nil {
		log.Printf("dashboard checks disabled: %v", err)
		verifier = nil
	} else {
		defer verifier.Close()
	}

	sum, err := md.UpdateResults(verifiedSellers, verifier)
	sum.Duration = time.Since(began)
	return sum, err
}

// UpdateResults checks each seller and writes its row as soon as it is done,
// so a run that is cut short keeps the sellers it finished. Sellers are
// handled oldest first, which leaves the newest at the top of the sheet.
func (md MongoDBInstance) UpdateResults(verifiedSellers []*models.Profiles, verifier *DashboardVerifier) (Summary, error) {
	sort.SliceStable(verifiedSellers, func(i, j int) bool {
		return createdAt(verifiedSellers[i]).Before(createdAt(verifiedSellers[j]))
	})
	sum := Summary{Sellers: len(verifiedSellers)}
	profilesPerAccount := map[string]int{}
	for _, p := range verifiedSellers {
		profilesPerAccount[p.AccountId]++
	}
	log.Printf("%d seller profiles (%d accounts) to verify", sum.Sellers, len(profilesPerAccount))

	for i, data := range verifiedSellers {
		t0 := time.Now()
		revenue, err := md.GetRevenueData(data.Geo, data.ProfileId)
		if err != nil {
			return sum, fmt.Errorf("revenue for %s: %w", data.ProfileId, err)
		}
		productCount, err := md.GetProductCount(data.Geo, data.ProfileId)
		if err != nil {
			return sum, fmt.Errorf("product count for %s: %w", data.ProfileId, err)
		}
		status := "Synced"
		if data.LastAnalyzedAt == nil {
			status = "Syncing"
		}
		var findings string
		if verifier != nil {
			// The dashboard shows one marketplace at a time, so the revenue
			// cross-check is only meaningful for single-marketplace accounts.
			findings, _ = verifier.GetFindings(data.AccountId, revenue, profilesPerAccount[data.AccountId] == 1)
		}
		row := []string{
			data.ProfileId,
			data.AccountId,
			createdAt(data).UTC().Format(dateLayout),
			data.Email,
			data.Geo,
			status,
			findings,
			strconv.FormatInt(productCount, 10),
			strconv.FormatFloat(revenue, 'f', 2, 64),
		}
		if err := md.Store.Upsert([][]string{row}); err != nil {
			return sum, err
		}
		sum.Written++
		if findings != "" {
			sum.WithFindings++
		}
		log.Printf("seller %d/%d %s (%s) %s in %.0fs; findings: %s",
			i+1, sum.Sellers, data.ProfileId, data.Geo, status, time.Since(t0).Seconds(), orNone(findings))
	}
	return sum, nil
}

func createdAt(p *models.Profiles) time.Time {
	if p.CreatedAt == nil {
		return time.Time{}
	}
	return *p.CreatedAt
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func (md MongoDBInstance) GetRevenueData(geo, profileID string) (revenue float64, err error) {
	sellerCollection := "seller_daily_" + geo
	selleQuery := queries.GetSellerDataQuery(profileID)
	sellerDailyCursor, err := md.Collection("seller_dashboard_db", sellerCollection).Aggregate(context.Background(), selleQuery)
	if err != nil {
		return 0.00, nil
	}
	defer sellerDailyCursor.Close(md.Ctx)
	var sellerDataList []models.SellerDaily
	if err := sellerDailyCursor.All(md.Ctx, &sellerDataList); err != nil {
		return 0.00, err
	}
	if len(sellerDataList) > 0 {
		revenue = sellerDataList[0].Revenue
	} else {
		revenue = 0.00
	}

	return revenue, nil
}

func (md MongoDBInstance) GetProductCount(geo, profileID string) (productCount int64, err error) {
	ingestionCollection := "seller_ingestion_pool_" + geo
	productCountQuery := queries.GetProductCountQuery(profileID)
	productCountCursor, err := md.Collection("seller_ingestion_db", ingestionCollection).Aggregate(context.Background(), productCountQuery)
	if err != nil {
		return 0, err
	}
	defer productCountCursor.Close(md.Ctx)
	var result models.ProductCount
	if productCountCursor.Next(md.Ctx) {
		if err := productCountCursor.Decode(&result); err != nil {
			return 0, err
		}
		return result.Count, nil
	}
	return 0, nil
}
