# Build
FROM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /out/dataverification ./cmd

# Run: headless Chrome is needed by the dashboard checks (chromedp).
FROM chromedp/headless-shell:159.0.8154.13
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tzdata \
 && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/dataverification /usr/local/bin/dataverification
ENV PATH="/headless-shell:${PATH}"
ENTRYPOINT ["/usr/local/bin/dataverification"]
CMD ["-once"]
