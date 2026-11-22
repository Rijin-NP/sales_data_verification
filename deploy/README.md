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
