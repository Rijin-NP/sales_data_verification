package service

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestCSVUpsertUpdatesExistingAndAppendsNewSortedByDate(t *testing.T) {
	in := "Profile ID,Account ID,Created At,Email,Geo,Status,Findings,Products,Revenue\n" +
		"B,acc2,28-Oct-2026,b@x.com,in,Syncing,\"refunds_no_data, orders\",0,730.00\n" +
		"A,acc1,9-Oct-2026,a@x.com,us,Synced,,0,0.00\n"
	results := [][]string{
		{"B", "acc2", "28-Oct-2026", "b@x.com", "in", "Synced", "", "12", "999.00"}, // existing: revenue kept
		{"C", "acc3", "01-Nov-2026", "c@x.com", "uk", "Syncing", "", "0", "5.00"},   // new
		{"A", "acc1", "09-Oct-2026", "a@x.com", "us", "Synced", "x", "3", "1.00"},   // existing, zero-padded date
	}
	want := "Profile ID,Account ID,Created At,Email,Geo,Status,Findings,Products,Revenue\n" +
		"A,acc1,9-Oct-2026,a@x.com,us,Synced,x,3,0.00\n" +
		"B,acc2,28-Oct-2026,b@x.com,in,Synced,,12,730.00\n" +
		"C,acc3,01-Nov-2026,c@x.com,uk,Syncing,,0,5.00\n"

	path := filepath.Join(t.TempDir(), "v.csv")
	if err := os.WriteFile(path, []byte(in), 0644); err != nil {
		t.Fatal(err)
	}
	if err := (CSVStore{Path: path}).Upsert(results); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	if string(got) != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

func TestCSVUpsertCreatesFileWithHeaders(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.csv")
	if err := (CSVStore{Path: path}).Upsert([][]string{{"A", "a", "01-Nov-2026", "e", "us", "Synced", "", "0", "0.00"}}); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(path)
	want := "Profile ID,Account ID,Created At,Email,Geo,Status,Findings,Products,Revenue\nA,a,01-Nov-2026,e,us,Synced,,0,0.00\n"
	if string(got) != want {
		t.Fatalf("got\n%s", got)
	}
}

func TestPlanSheetUpsert(t *testing.T) {
	existing := [][]string{
		{"Seller Id", "Account ID", "created_at", "Email", "Geo", "Status", "Findings", "Products", "Revenue"},
		{"A1", "acc1", "19-Nov-2026", "a@x.com", "in", "Syncing"}, // short row: trailing cells omitted by Sheets
		{"B1", "acc2", "9-Oct-2026", "b@x.com", "us", "Synced", "", "0", "0"},
	}
	results := [][]string{
		{"A1", "acc1", "19-Nov-2026", "a@x.com", "in", "Synced", "f", "4", "10.00"},
		{"B1", "acc2", "09-Oct-2026", "b@x.com", "us", "Synced", "", "0", "0.00"},
		{"N1", "n1", "20-Nov-2026", "n1@x.com", "in", "Syncing", "", "0", "0.00"},
		{"N2", "n2", "21-Nov-2026", "n2@x.com", "in", "Syncing", "", "0", "0.00"},
		{"N1", "n1", "20-Nov-2026", "n1@x.com", "in", "Syncing", "", "0", "0.00"}, // duplicate result
	}
	plan := planSheetUpsert(existing, results)

	wantUpdates := map[int][]string{2: {"Synced", "f", "4"}, 3: {"Synced", "", "0"}}
	if !reflect.DeepEqual(plan.updates, wantUpdates) {
		t.Fatalf("updates = %v, want %v", plan.updates, wantUpdates)
	}
	if len(plan.inserts) != 2 || plan.inserts[0][0] != "N2" || plan.inserts[1][0] != "N1" {
		t.Fatalf("inserts = %v, want N2 then N1", plan.inserts)
	}
}

func TestCellValueTypes(t *testing.T) {
	if got := cellValue(colCreatedAt, "19-Nov-2026"); got != 46345.0 {
		t.Fatalf("date serial = %v, want 46345 (matches the sheet)", got)
	}
	if got := cellValue(colRevenue, "235615.00"); got != 235615.0 {
		t.Fatalf("revenue = %v", got)
	}
	if got := cellValue(colAccountID, "104340"); got != "104340" {
		t.Fatalf("account id should stay text, got %#v", got)
	}
}

// One seller connecting many marketplaces at once has one profile per geo;
// each must get its own row (regression: 23 geos collapsed into one row).
func TestPlanSheetUpsertKeepsOneRowPerMarketplace(t *testing.T) {
	existing := [][]string{
		DefaultHeaders,
		{"A3SPO8ZIQ9AOVW", "acc", "20-Nov-2026", "Siyasud233@gmail.com", "in", "Syncing", "", "0", "0"},
	}
	var results [][]string
	for _, geo := range []string{"in", "us", "uk", "ca", "ae", "au"} {
		results = append(results, []string{"A3SPO8ZIQ9AOVW", "acc", "20-Nov-2026", "siyasud233@gmail.com", geo, "Synced", "", "0", "0.00"})
	}
	plan := planSheetUpsert(existing, results)
	if len(plan.updates) != 1 || plan.updates[2] == nil {
		t.Fatalf("updates = %v, want row 2 (the existing 'in' row)", plan.updates)
	}
	if len(plan.inserts) != 5 {
		t.Fatalf("got %d inserts, want 5 (us, uk, ca, ae, au)", len(plan.inserts))
	}
}
