package main

import (
	"context"
	db "dataverification/client"
	dao "dataverification/dao"
	handlers "dataverification/handlers"
	"dataverification/router"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// Configuration (environment variables):
//
//	MONGO_URI         required, e.g. mongodb://user:pass@host:27017/
//	SHEET_ID          Google Sheet ID to keep results in; if unset, a CSV file is used
//	SHEET_TAB         tab name in that sheet (default "Sheet1")
//	CSV_PATH          CSV file when SHEET_ID is unset (default ~/Downloads/verification_file.csv)
//	DASHBOARD_BASE_URL, DASHBOARD_ADMIN_EMAIL, DASHBOARD_ADMIN_PASSWORD, SLACK_WEBHOOK_URL
//
// With -once, the program verifies yesterday (UTC), or the UTC day given by
// -date YYYY-MM-DD, posts to Slack and exits non-zero on failure. Without it, it serves GET /verify_data on :9070.
func main() {
	once := flag.Bool("once", false, "run one verification for yesterday (UTC) and exit")
	day := flag.String("date", "", "with -once, verify this UTC day (YYYY-MM-DD) instead of yesterday")
	flag.Parse()

	mongoURI := os.Getenv("MONGO_URI")
	if mongoURI == "" {
		log.Fatal("MONGO_URI is not set")
	}

	ctx := context.Background()
	store, err := newStore(ctx)
	if err != nil {
		log.Fatal(err)
	}

	mongoClient, ctx, err := db.Connect(mongoURI)
	if err != nil {
		log.Fatal(err)
	}
	defer mongoClient.Disconnect(ctx)

	service := dao.MongoDBInstance{
		Client: mongoClient,
		Ctx:    ctx,
		Store:  store,
	}

	if *once {
		start, end := handlers.DefaultWindow(time.Now())
		if *day != "" {
			d, err := time.Parse(time.DateOnly, *day)
			if err != nil {
				log.Fatalf("bad -date %q: want YYYY-MM-DD", *day)
			}
			start, end = d, d.AddDate(0, 0, 1)
		}
		log.Printf("verifying sellers created %s to %s; results to %s", start.Format(time.DateOnly), end.Format(time.DateOnly), store)
		if err := handlers.RunAndNotify(service, start, end); err != nil {
			mongoClient.Disconnect(ctx)
			log.Fatal(err)
		}
		log.Print("done")
		return
	}

	handler := handlers.NewHandlers(service)
	r := router.NewRouter(handler)
	fmt.Println("Starting at 9070")
	log.Fatal(http.ListenAndServe(":9070", r))
}

func newStore(ctx context.Context) (dao.RowStore, error) {
	if id := os.Getenv("SHEET_ID"); id != "" {
		tab := os.Getenv("SHEET_TAB")
		if tab == "" {
			tab = "Sheet1"
		}
		return dao.NewSheetStore(ctx, id, tab)
	}
	path := os.Getenv("CSV_PATH")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path = filepath.Join(home, "Downloads", "verification_file.csv")
	}
	return dao.CSVStore{Path: path}, nil
}
