package service

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

// Result rows have these columns, in this order.
const (
	colProfileID = iota
	colAccountID
	colCreatedAt
	colEmail
	colGeo
	colStatus
	colFindings
	colProducts
	colRevenue
	resultColumns
)

const dateLayout = "02-Jan-2006"

// DefaultHeaders is written when the destination is empty.
var DefaultHeaders = []string{"Profile ID", "Account ID", "Created At", "Email", "Geo", "Status", "Findings", "Products", "Revenue"}

// RowStore keeps verification results between runs. Upsert takes one full
// result row per seller: if a row with the same profile ID, email and
// created-at date and marketplace exists, its Status, Findings and Products are updated;
// otherwise the row is added.
type RowStore interface {
	Upsert(results [][]string) error
	String() string
}

// rowKey identifies a seller row: one per seller ID, email, marketplace and
// created-at date. (A seller connecting many marketplaces at once has one
// profile, so one row, per marketplace.) Dates are normalised so
// "9-Oct-2026" and "09-Oct-2026" match.
func rowKey(row []string) string {
	date := strings.TrimSpace(row[colCreatedAt])
	if t, err := time.Parse("2-Jan-2006", date); err == nil {
		date = t.Format(dateLayout)
	}
	return strings.Join([]string{
		strings.TrimSpace(row[colProfileID]),
		strings.ToLower(strings.TrimSpace(row[colEmail])),
		strings.ToLower(strings.TrimSpace(row[colGeo])),
		date,
	}, "|")
}

func pad(row []string) []string {
	for len(row) < resultColumns {
		row = append(row, "")
	}
	return row
}

// ---- CSV ----

// CSVStore keeps results in a local CSV file, sorted oldest first.
type CSVStore struct {
	Path string
}

func (s CSVStore) String() string { return s.Path }

func (s CSVStore) Upsert(results [][]string) error {
	headers, rows, err := s.load()
	if err != nil {
		return err
	}
	if headers == nil {
		headers = DefaultHeaders
	}
	byKey := make(map[string][]string, len(rows))
	order := make([]string, 0, len(rows))
	for _, row := range rows {
		row = pad(row)
		k := rowKey(row)
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = row
	}
	for _, r := range results {
		k := rowKey(r)
		if existing, found := byKey[k]; found {
			existing[colStatus] = r[colStatus]
			existing[colFindings] = r[colFindings]
			existing[colProducts] = r[colProducts]
			continue
		}
		byKey[k] = r
		order = append(order, k)
	}
	out := make([][]string, 0, len(order))
	for _, k := range order {
		out = append(out, byKey[k])
	}
	sort.SliceStable(out, func(i, j int) bool {
		di, erri := time.Parse("2-Jan-2006", out[i][colCreatedAt])
		dj, errj := time.Parse("2-Jan-2006", out[j][colCreatedAt])
		if erri != nil || errj != nil {
			return false
		}
		return di.Before(dj)
	})
	return s.save(headers, out)
}

func (s CSVStore) load() ([]string, [][]string, error) {
	file, err := os.Open(s.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	records, err := csv.NewReader(bufio.NewReader(file)).ReadAll()
	if err != nil {
		return nil, nil, err
	}
	if len(records) == 0 {
		return nil, nil, nil
	}
	return records[0], records[1:], nil
}

func (s CSVStore) save(headers []string, rows [][]string) error {
	file, err := os.OpenFile(s.Path, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		return err
	}
	defer file.Close()
	writer := csv.NewWriter(bufio.NewWriter(file))
	if err := writer.Write(headers); err != nil {
		return err
	}
	if err := writer.WriteAll(rows); err != nil {
		return err
	}
	return writer.Error()
}

// ---- Google Sheets ----

// SheetStore keeps results in one tab of a Google Sheet that people also
// edit. It only ever writes columns A–I: existing rows are updated in place
// (Status, Findings, Products) and new sellers are inserted as whole rows
// under the header, newest first, so other columns stay aligned. Dates and
// numbers are written as real values. Credentials come from Application
// Default Credentials (Workload Identity on GKE).
type SheetStore struct {
	SpreadsheetID string
	Tab           string
	svc           *sheets.Service
}

func NewSheetStore(ctx context.Context, spreadsheetID, tab string) (*SheetStore, error) {
	svc, err := sheets.NewService(ctx, option.WithScopes(sheets.SpreadsheetsScope))
	if err != nil {
		return nil, fmt.Errorf("sheets client: %w", err)
	}
	return &SheetStore{SpreadsheetID: spreadsheetID, Tab: tab, svc: svc}, nil
}

func (s *SheetStore) String() string {
	return fmt.Sprintf("Google Sheet %s (tab %q)", s.SpreadsheetID, s.Tab)
}

// sheetPlan is what Upsert will change. Row numbers are 1-based sheet rows.
type sheetPlan struct {
	updates map[int][]string // sheet row -> new [Status, Findings, Products]
	inserts [][]string       // new rows, newest first
}

// planSheetUpsert matches results against the tab's existing rows
// (including the header row at index 0).
func planSheetUpsert(existing [][]string, results [][]string) sheetPlan {
	rowOf := make(map[string]int, len(existing))
	for i, row := range existing {
		if i == 0 || len(row) == 0 {
			continue
		}
		k := rowKey(pad(append([]string(nil), row...)))
		if _, seen := rowOf[k]; !seen {
			rowOf[k] = i + 1
		}
	}
	plan := sheetPlan{updates: map[int][]string{}}
	queued := map[string]bool{}
	for _, r := range results {
		k := rowKey(r)
		if n, found := rowOf[k]; found {
			plan.updates[n] = []string{r[colStatus], r[colFindings], r[colProducts]}
			continue
		}
		if !queued[k] {
			queued[k] = true
			plan.inserts = append(plan.inserts, r)
		}
	}
	sort.SliceStable(plan.inserts, func(i, j int) bool {
		di, _ := time.Parse(dateLayout, plan.inserts[i][colCreatedAt])
		dj, _ := time.Parse(dateLayout, plan.inserts[j][colCreatedAt])
		return di.After(dj)
	})
	return plan
}

// cellValue converts a result column to the value type the sheet uses.
func cellValue(col int, v string) interface{} {
	switch col {
	case colCreatedAt:
		if t, err := time.Parse("2-Jan-2006", v); err == nil {
			// Sheets date serial: days since 1899-12-30.
			return t.Sub(time.Date(1899, 12, 30, 0, 0, 0, 0, time.UTC)).Hours() / 24
		}
	case colProducts, colRevenue:
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f
		}
	}
	return v
}

func (s *SheetStore) Upsert(results [][]string) error {
	resp, err := s.svc.Spreadsheets.Values.Get(s.SpreadsheetID, s.Tab+"!A:I").
		ValueRenderOption("FORMATTED_VALUE").Do()
	if err != nil {
		return fmt.Errorf("read sheet: %w", err)
	}
	existing := make([][]string, len(resp.Values))
	for i, row := range resp.Values {
		existing[i] = make([]string, len(row))
		for j, cell := range row {
			existing[i][j] = fmt.Sprint(cell)
		}
	}
	plan := planSheetUpsert(existing, results)
	log.Printf("sheet: %d existing rows, %d results, %d rows to update, %d to insert",
		max(len(existing)-1, 0), len(results), len(plan.updates), len(plan.inserts))

	// 1. In-place updates of Status/Findings/Products on existing rows.
	if len(plan.updates) > 0 {
		var data []*sheets.ValueRange
		for n, v := range plan.updates {
			data = append(data, &sheets.ValueRange{
				Range:  fmt.Sprintf("%s!F%d:H%d", s.Tab, n, n),
				Values: [][]interface{}{{v[0], v[1], cellValue(colProducts, v[2])}},
			})
		}
		if _, err := s.svc.Spreadsheets.Values.BatchUpdate(s.SpreadsheetID,
			&sheets.BatchUpdateValuesRequest{ValueInputOption: "RAW", Data: data}).Do(); err != nil {
			return fmt.Errorf("update rows: %w", err)
		}
	}

	// 2. Insert whole rows under the header for new sellers, then fill A–I.
	if n := len(plan.inserts); n > 0 {
		sheetID, err := s.sheetID()
		if err != nil {
			return err
		}
		insert := &sheets.Request{InsertDimension: &sheets.InsertDimensionRequest{
			Range: &sheets.DimensionRange{SheetId: sheetID, Dimension: "ROWS",
				StartIndex: 1, EndIndex: int64(1 + n)},
			InheritFromBefore: false, // take formatting from the data row below
		}}
		if _, err := s.svc.Spreadsheets.BatchUpdate(s.SpreadsheetID,
			&sheets.BatchUpdateSpreadsheetRequest{Requests: []*sheets.Request{insert}}).Do(); err != nil {
			return fmt.Errorf("insert rows: %w", err)
		}
		values := make([][]interface{}, n)
		for i, r := range plan.inserts {
			values[i] = make([]interface{}, resultColumns)
			for c := 0; c < resultColumns; c++ {
				values[i][c] = cellValue(c, r[c])
			}
		}
		if _, err := s.svc.Spreadsheets.Values.Update(s.SpreadsheetID,
			fmt.Sprintf("%s!A2:I%d", s.Tab, 1+n),
			&sheets.ValueRange{Values: values}).ValueInputOption("RAW").Do(); err != nil {
			return fmt.Errorf("write new rows: %w", err)
		}
	}
	return nil
}

func (s *SheetStore) sheetID() (int64, error) {
	ss, err := s.svc.Spreadsheets.Get(s.SpreadsheetID).Fields("sheets.properties").Do()
	if err != nil {
		return 0, fmt.Errorf("read sheet tabs: %w", err)
	}
	for _, sh := range ss.Sheets {
		if sh.Properties.Title == s.Tab {
			return sh.Properties.SheetId, nil
		}
	}
	return 0, fmt.Errorf("tab %q not found in sheet %s", s.Tab, s.SpreadsheetID)
}
