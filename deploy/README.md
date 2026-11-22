# Deploying the daily verification job

The job runs as a Kubernetes CronJob in the `sales` namespace on
`goseller-cluster`, every day at **08:00 IST**. It verifies sellers created
yesterday (UTC), adds them to the team's Google Sheet and posts the outcome
to Slack. Inside the cluster it reaches Mongo over the internal service, so
there's no IP allowlist to maintain.

## One-time setup

The job runs as the existing `sales-ksa` Kubernetes service account, which
Workload Identity already maps to the Google service account
`sales-apps@goseller.iam.gserviceaccount.com`, so no IAM changes are needed.
The Sheets API is already enabled on `goseller`.

1. **Results sheet.** Results go to the `verification_file` tab of the team's
   tracking sheet (`SHEET_ID` in the Secret, `SHEET_TAB` in `cronjob.yaml`).
   The sheet must be shared with `sales-apps@goseller.iam.gserviceaccount.com`
   as **Editor**. The job only writes columns A–I and expects row 1 to be the
   header: it updates Status/Findings/Products on rows it already knows
   (matched by Seller Id + Email + created_at) and inserts new sellers as
   whole rows under the header, newest first. Other columns and tabs are
   never touched.

2. **Secret** (fill in real values; don't commit them):

```sh
kubectl -n sales create secret generic sales-verification \
  --from-literal=MONGO_URI='mongodb://root:<password>@seller-dash-mongodb.sales.svc.cluster.local:27017/' \
  --from-literal=DASHBOARD_ADMIN_EMAIL='<email>' \
  --from-literal=DASHBOARD_ADMIN_PASSWORD='<password>' \
  --from-literal=SLACK_WEBHOOK_URL='<webhook url>' \
  --from-literal=SHEET_ID='<sheet id>'
```

## Build, push and deploy (every release)

```sh
TAG=$(git rev-parse HEAD)
IMAGE=us.gcr.io/goseller/sales-data-verification:$TAG
docker build --platform linux/amd64 -t $IMAGE .
docker push $IMAGE
sed "s#REPLACE_WITH_GIT_SHA#$TAG#" deploy/cronjob.yaml | kubectl apply -f -
```

## Run it now and check

```sh
kubectl -n sales create job --from=cronjob/sales-data-verification sdv-manual-$(date +%s)
kubectl -n sales get jobs -l job-name --sort-by=.metadata.creationTimestamp | tail -3
kubectl -n sales logs -f job/<job name from above>
```

A successful run logs `done`, posts "Sales data verification completed" to
Slack and adds or updates rows in the sheet. A failure posts "FAILED: …" to
Slack and the job shows as Failed.

## Running locally

`go run ./cmd -once` with `MONGO_URI` and the other variables set. Without
`SHEET_ID`, results go to `~/Downloads/verification_file.csv` (or `CSV_PATH`).
To use the sheet locally, run
`gcloud auth application-default login --scopes=https://www.googleapis.com/auth/spreadsheets,https://www.googleapis.com/auth/cloud-platform`
first.

## What the Findings column means

Each seller's dashboard is opened as that seller (admin login) and these
pages are checked: `home`, the profit dashboard tabs (`overview`, `revenue`,
`profits`, `inventory`, `regional_inventory`, `refunds`, `traffic`,
`catalog`) and `ads`. Findings are joined with `|`; empty means nothing was
found.

| Finding | Meaning |
|---|---|
| `<page>_page_timeout` | The page didn't load within 35 s. |
| `<page>_slow_load` | A dashboard API call was still pending 15 s after opening the page. |
| `<page>_section_unavailable` | The page redirected back to the home dashboard (not enabled for this seller). |
| `profit_dashboard_unavailable` | Every profit dashboard tab redirected (replaces the per-tab findings). |
| `<page>_redirected_to_login` | The admin session was lost; remaining pages were skipped. |
| `<page>_blank_page` | The page rendered almost no text. |
| `<page>_no_data` | A "No data" / "No records" placeholder is shown. |
| `<page>_error_message` | An error message is shown ("Something went wrong", "Failed to load", …). |
| `<page>_stuck_loading` | Spinners or grey skeleton placeholders are still showing 8 s after the page's API calls finished, i.e. the data never arrived. |
| `<page>_invalid_values` | The page shows `NaN`, `undefined` or `Infinity`. |
| `<page>_js_exception` | The page threw an uncaught JavaScript error. |
| `<feature>_api_error:<status>` | A dashboard API call returned an HTTP error. |
| `<feature>_api_failed` | A dashboard API call failed at the network level. |
| `<feature>_api_slow` | A dashboard API call took more than 8 s. |
| `net_profit_negative` | The overview's Net Profit card is negative. |
| `dashboard_revenue_zero_db_has_sales` | The overview's revenue card shows 0, but Mongo has revenue for the seller (since May 2025). |
| `dashboard_has_revenue_db_zero` | The overview shows revenue, but Mongo has none. |
| `login_failed:<reason>` | Couldn't switch the admin session to this seller. |

Rows are written one seller at a time, so a run that is cut short keeps
the sellers it finished. The job log has one line per seller, and Slack
gets a summary (sellers checked, how many had findings, run time).
