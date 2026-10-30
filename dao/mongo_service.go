package service

import (
	"bufio"
	"context"
	"os"
	"sort"
	"strconv"
	"time"

	"dataverification/models"
	"dataverification/queries"
	"encoding/csv"

	"go.mongodb.org/mongo-driver/mongo"
)

type MongoDBInstance struct {
	Client *mongo.Client
	Ctx    context.Context
}

func (md MongoDBInstance) Collection(dbName, collName string) *mongo.Collection {
	return md.Client.Database(dbName).Collection(collName)
}
func (md MongoDBInstance) VerifySellers(startDate, endDate time.Time) error {
	query := queries.GetSellerVerificationQuery(startDate, endDate)

	// Retry to handle transient portforward restarts (ThrottleInterval is 30s).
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

	return md.UpdateCsv(verifiedSellers, verifier)
}

func (md MongoDBInstance) UpdateCsv(verifiedSellers []*models.Profiles, verifier *DashboardVerifier) error {
	filePath := "/Users/spurge/Downloads/verification_file.csv"

	headers, existingData, err := readExistingCsvData(filePath)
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
		createdAtStr := data.CreatedAt.In(time.Local).Format("02-Jan-2006")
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

	return writeCsvData(filePath, headers, existingData)
}

func readExistingCsvData(filePath string) ([]string, map[string][]string, error) {
	file, err := os.Open(filePath)
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	reader := csv.NewReader(bufio.NewReader(file))
	existingRecords, err := reader.ReadAll()
	if err != nil {
		return nil, nil, err
	}

	existingData := make(map[string][]string)
	if len(existingRecords) == 0 {
		return nil, existingData, nil
	}
	headers := existingRecords[0]
	for _, row := range existingRecords[1:] {
		key := row[0] + row[3] + row[2]
		existingData[key] = row
	}

	return headers, existingData, nil
}

func writeCsvData(filePath string, headers []string, existingData map[string][]string) error {
	rows := make([][]string, 0, len(existingData))
	for _, row := range existingData {
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool {
		di, erri := time.Parse("02-Jan-2006", rows[i][2])
		dj, errj := time.Parse("02-Jan-2006", rows[j][2])
		if erri != nil || errj != nil {
			return false
		}
		return di.Before(dj)
	})

	file, err := os.OpenFile(filePath, os.O_RDWR|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := csv.NewWriter(bufio.NewWriter(file))
	defer writer.Flush()
	if headers != nil {
		err = writer.Write(headers)
		if err != nil {
			return err
		}
	}
	for _, row := range rows {
		err = writer.Write(row)
		if err != nil {
			return err
		}
	}
	return nil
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
