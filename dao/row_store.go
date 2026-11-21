package service

import (
	"bufio"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"os"

	"google.golang.org/api/option"
	"google.golang.org/api/sheets/v4"
)

// DefaultHeaders is written when the destination is empty.
var DefaultHeaders = []string{"Profile ID", "Account ID", "Created At", "Email", "Geo", "Status", "Findings", "Products", "Revenue"}

// RowStore is where verification results are kept between runs. Load returns
// the header row and the data rows; Save replaces the stored contents.
type RowStore interface {
	Load() (headers []string, rows [][]string, err error)
	Save(headers []string, rows [][]string) error
	String() string
}

// CSVStore keeps results in a local CSV file.
type CSVStore struct {
	Path string
}

func (s CSVStore) String() string { return s.Path }

func (s CSVStore) Load() ([]string, [][]string, error) {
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

func (s CSVStore) Save(headers []string, rows [][]string) error {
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

// SheetStore keeps results in one tab of a Google Sheet. Credentials come from
// Application Default Credentials (Workload Identity on GKE, or
// `gcloud auth application-default login` locally).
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

func (s *SheetStore) Load() ([]string, [][]string, error) {
	resp, err := s.svc.Spreadsheets.Values.Get(s.SpreadsheetID, s.Tab+"!A:Z").
		ValueRenderOption("FORMATTED_VALUE").Do()
	if err != nil {
		return nil, nil, fmt.Errorf("read sheet: %w", err)
	}
	if len(resp.Values) == 0 {
		return nil, nil, nil
	}
	records := make([][]string, len(resp.Values))
	for i, row := range resp.Values {
		records[i] = make([]string, len(row))
		for j, cell := range row {
			records[i][j] = fmt.Sprint(cell)
		}
	}
	return records[0], records[1:], nil
}

func (s *SheetStore) Save(headers []string, rows [][]string) error {
	values := make([][]interface{}, 0, len(rows)+1)
	for _, row := range append([][]string{headers}, rows...) {
		cells := make([]interface{}, len(row))
		for j, v := range row {
			cells[j] = v
		}
		values = append(values, cells)
	}
	// RAW keeps values exactly as written (dates and "0.00" stay text).
	_, err := s.svc.Spreadsheets.Values.Update(s.SpreadsheetID, s.Tab+"!A1",
		&sheets.ValueRange{Values: values}).ValueInputOption("RAW").Do()
	if err != nil {
		return fmt.Errorf("write sheet: %w", err)
	}
	// Clear anything left below the new data.
	_, err = s.svc.Spreadsheets.Values.Clear(s.SpreadsheetID,
		fmt.Sprintf("%s!A%d:Z", s.Tab, len(values)+1), &sheets.ClearValuesRequest{}).Do()
	if err != nil {
		return fmt.Errorf("clear sheet tail: %w", err)
	}
	return nil
}
