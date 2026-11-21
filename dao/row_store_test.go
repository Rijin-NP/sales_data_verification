package service

import (
	"os"
	"path/filepath"
	"testing"
)

type memStore struct {
	headers []string
	rows    [][]string
}

func (m *memStore) Load() ([]string, [][]string, error) { return m.headers, m.rows, nil }
func (m *memStore) Save(h []string, r [][]string) error { m.headers, m.rows = h, r; return nil }
func (m *memStore) String() string                      { return "memory" }

func TestCSVRoundTripIsLossless(t *testing.T) {
	in := "Profile ID,Account ID,Created At,Email,Geo,Status,Findings,Products,Revenue\n" +
		"B,acc2,28-Oct-2026,b@x.com,in,Synced,\"refunds_no_data, orders\",0,730.00\n" +
		"A,acc1,27-Oct-2026,a@x.com,us,Synced,,0,0.00\n"
	want := "Profile ID,Account ID,Created At,Email,Geo,Status,Findings,Products,Revenue\n" +
		"A,acc1,27-Oct-2026,a@x.com,us,Synced,,0,0.00\n" +
		"B,acc2,28-Oct-2026,b@x.com,in,Synced,\"refunds_no_data, orders\",0,730.00\n"

	path := filepath.Join(t.TempDir(), "v.csv")
	if err := os.WriteFile(path, []byte(in), 0644); err != nil {
		t.Fatal(err)
	}
	store := CSVStore{Path: path}
	headers, data, err := loadExisting(store)
	if err != nil {
		t.Fatal(err)
	}
	if err := saveSorted(store, headers, data); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestShortRowsArePaddedAndEmptyStoreGetsHeaders(t *testing.T) {
	// Google Sheets omits trailing empty cells.
	m := &memStore{headers: DefaultHeaders, rows: [][]string{{"A", "acc1", "27-Oct-2026", "a@x.com", "us"}}}
	_, data, err := loadExisting(m)
	if err != nil {
		t.Fatal(err)
	}
	row := data["A"+"a@x.com"+"27-Oct-2026"]
	if len(row) != resultColumns {
		t.Fatalf("row has %d columns, want %d", len(row), resultColumns)
	}

	empty := &memStore{}
	headers, _, err := loadExisting(empty)
	if err != nil {
		t.Fatal(err)
	}
	if len(headers) != len(DefaultHeaders) {
		t.Fatalf("empty store headers = %v", headers)
	}
}
