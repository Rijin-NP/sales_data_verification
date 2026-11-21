# Deploying the daily verification job

The job runs as a Kubernetes CronJob in the `sales` namespace on
`goseller-cluster`, every day at **08:00 IST**. It verifies sellers created
yesterday (UTC), writes the results to a Google Sheet and posts the outcome
to Slack. Inside the cluster it reaches Mongo over the internal service, so
there's no IP allowlist to maintain.

## One-time setup

```sh
PROJECT=goseller
GSA=sales-verification@$PROJECT.iam.gserviceaccount.com

# 1. Google service account the job runs as (no key file: Workload Identity)
gcloud iam service-accounts create sales-verification --project=$PROJECT \
  --display-name="Sales data verification job"
gcloud iam service-accounts add-iam-policy-binding $GSA --project=$PROJECT \
  --role=roles/iam.workloadIdentityUser \
  --member="serviceAccount:$PROJECT.svc.id.goog[sales/sales-verification]"
gcloud services enable sheets.googleapis.com --project=$PROJECT
```

2. **Results sheet.** Create a Google Sheet, import the existing
   `verification_file.csv` into its first tab (File → Import → Replace current
   sheet; untick "Convert text to numbers, dates and formulas"), and share
   the sheet with `sales-verification@goseller.iam.gserviceaccount.com` as
   **Editor**. The sheet ID is the long part of its URL:
   `docs.google.com/spreadsheets/d/<SHEET_ID>/edit`. If the tab isn't named
   `Sheet1`, change `SHEET_TAB` in `cronjob.yaml`.

3. **Secret** (fill in real values; don't commit them):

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
