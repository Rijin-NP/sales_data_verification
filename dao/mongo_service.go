package service

import (
	"context"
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
func (md MongoDBInstance) VerifySellers(startDate, endDate time.Time) error {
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
		return err
	}
	defer profileCursor.Close(md.Ctx)
	verifiedSellers := []*models.Profiles{}
	if err := profileCursor.All(md.Ctx, &verifiedSellers); err != nil {
		return err
	}

	verifier, err := NewDashboardVerifier()
	if err != nil {
		verifier = nil
	} else {
		defer verifier.Close()
	}

	return md.UpdateResults(verifiedSellers, verifier)
}

func (md MongoDBInstance) UpdateResults(verifiedSellers []*models.Profiles, verifier *DashboardVerifier) error {
	headers, existingData, err := loadExisting(md.Store)
	if err != nil {
		return err
	}

	for _, data := range verifiedSellers {
		revenue, err := md.GetRevenueData(data.Geo, data.ProfileId)
		if err != nil {
			return err
		}
		productCount, err := md.GetProductCount(data.Geo, data.ProfileId)
		if err != nil {
			return err
		}
		createdAtStr := data.CreatedAt.UTC().Format("02-Jan-2006")
		key := data.ProfileId + data.Email + createdAtStr
		var status, findings, products string
		products = strconv.FormatInt(productCount, 10)
		if data.LastAnalyzedAt == nil {
			status = "Syncing"
		} else {
			status = "Synced"
		}
		if verifier != nil {
			findings, _ = verifier.GetFindings(data.AccountId)
		}
		if existingRow, found := existingData[key]; found {
			existingRow[5] = status
			existingRow[6] = findings
			existingRow[7] = products
			existingData[key] = existingRow
		} else {
			existingData[key] = []string{
				data.ProfileId,
				data.AccountId,
				createdAtStr,
				data.Email,
				data.Geo,
				status,
				findings,
				products,
				strconv.FormatFloat(revenue, 'f', 2, 64),
			}
		}

	}

	return saveSorted(md.Store, headers, existingData)
}

// resultColumns is the number of columns UpdateResults reads and writes.
const resultColumns = 9

func loadExisting(store RowStore) ([]string, map[string][]string, error) {
	headers, rows, err := store.Load()
	if err != nil {
		return nil, nil, err
	}
	if headers == nil {
		headers = DefaultHeaders
	}
	existingData := make(map[string][]string)
	for _, row := range rows {
		// Sheets drops trailing empty cells, so pad short rows.
		for len(row) < resultColumns {
			row = append(row, "")
		}
		key := row[0] + row[3] + row[2]
		existingData[key] = row
	}
	return headers, existingData, nil
}

func saveSorted(store RowStore, headers []string, existingData map[string][]string) error {
	rows := make([][]string, 0, len(existingData))
	for _, row := range existingData {
		rows = append(rows, row)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		di, erri := time.Parse("02-Jan-2006", rows[i][2])
		dj, errj := time.Parse("02-Jan-2006", rows[j][2])
		if erri != nil || errj != nil {
			return false
		}
		return di.Before(dj)
	})
	return store.Save(headers, rows)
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
