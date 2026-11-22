package service

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	selEmail    = `input[type="email"], input[name="email"], input[placeholder*="mail" i]`
	selPassword = `input[type="password"], input[name="password"]`
	selSubmit   = `button[type="submit"]`

	// A page counts as loaded once no dashboard API call has been in flight
	// for apiQuietPeriod, or, for pages that poll, once nothing is in flight
	// after pollingPageWait. It gets at least minPageWait (so the app can
	// start its requests). If a single call is still pending at maxPageWait,
	// the page is reported slow.
	minPageWait     = 800 * time.Millisecond
	apiQuietPeriod  = 1200 * time.Millisecond
	pollingPageWait = 6 * time.Second
	maxPageWait     = 15 * time.Second
	// Skeleton placeholders get this much extra time to be replaced by data.
	skeletonGrace = 8 * time.Second
	renderSettle  = 300 * time.Millisecond
	pageTimeout   = 35 * time.Second

	// An API call slower than this is reported as <feature>_api_slow.
	slowAPICall = 8 * time.Second
	// A page with less visible text than this is reported as blank.
	blankPageChars = 40
)

// crawlRoutes are the dashboard pages inspected per seller. name is used in findings.
// isProfit marks profit-dashboard tabs, which collapse into one finding when all fail.
var crawlRoutes = []struct {
	name, path string
	isProfit   bool
}{
	{"home", "/seller/dashboard", false},
	{"overview", "/seller/profit-dashboard/overview", true},
	{"revenue", "/seller/profit-dashboard/revenue", true},
	{"profits", "/seller/profit-dashboard/seller-profits", true},
	{"inventory", "/seller/profit-dashboard/seller-inventory", true},
	{"regional_inventory", "/seller/profit-dashboard/regional-inventory", true},
	{"refunds", "/seller/profit-dashboard/refunds", true},
	{"traffic", "/seller/profit-dashboard/traffic", true},
	{"catalog", "/seller/profit-dashboard/catalog", true},
	{"ads", "/seller/ppc", false},
}

// jsMetric extracts the value of the first metric card whose label matches.
func jsMetric(labelRegex string) string {
	return fmt.Sprintf(`(function(){
		const cards = document.querySelectorAll('app-metric-card, mat-card, [class*="card"]');
		for (const card of cards) {
			if (new RegExp(%q, 'i').test(card.innerText)) {
				const val = card.querySelector('span[class*="text-xl"], span[class*="font-semibold"]');
				if (val) return val.innerText.trim();
			}
		}
		return '';
	})()`, "^\\s*"+labelRegex)
}

// jsPageCheck inspects the rendered page for visible problems.
const jsPageCheck = `(function(){
	const vis = el => el.offsetParent !== null;
	const txt = el => (el.innerText || '').trim();
	const leaves = [...document.querySelectorAll('div,p,span,h1,h2,h3,h4,td,mat-error,simple-snack-bar')]
		.filter(el => el.children.length === 0 && vis(el));
	const noData = leaves.filter(el =>
		/^(no data|no data available|no records found|no records|nothing to show|data not available|no result)/i.test(txt(el))).length;
	const errorMsg = leaves.filter(el =>
		/(something went wrong|failed to load|error loading|unable to load|could not load|internal server error|please try again later)/i.test(txt(el))).length;
	const spinEls = [...document.querySelectorAll(
		'mat-spinner, mat-progress-spinner, .spinner, .loader, [class*="skeleton"]')]
		.filter(vis);
	const spinners = spinEls.length;
	const spinnerDesc = spinEls.slice(0, 3).map(el => {
		const r = el.getBoundingClientRect();
		return el.tagName.toLowerCase() + '.' + String(el.className || '').trim().split(/\s+/).slice(0, 3).join('.') +
			'[' + Math.round(r.width) + 'x' + Math.round(r.height) + ']';
	}).join(' ');
	const body = ((document.body && document.body.innerText) || '').trim();
	const invalid = /(^|[^A-Za-z])(NaN|undefined|Infinity)([^A-Za-z]|$)/.test(body);
	return {noData, errorMsg, spinners, spinnerDesc, bodyLen: body.length, invalid};
})()`

type pageCheck struct {
	NoData      int    `json:"noData"`
	ErrorMsg    int    `json:"errorMsg"`
	Spinners    int    `json:"spinners"`
	SpinnerDesc string `json:"spinnerDesc"`
	BodyLen     int    `json:"bodyLen"`
	Invalid     bool   `json:"invalid"`
}

type apiFailure struct {
	kind    string // "error" (HTTP >= 400), "failed" (network failure), "slow"
	status  int
	feature string
}

type pageResult struct {
	name          string
	elapsed       time.Duration
	unavailable   bool // redirected back to /seller/dashboard
	loginRedirect bool // session lost: redirected to a login page
	timedOut      bool
	slow          bool // a dashboard API call still pending at maxPageWait
	noData        bool
	jsException   bool
	errorMessage  bool
	stuckLoading  bool // spinners/skeletons still visible after skeletonGrace
	blank         bool
	invalidValues bool
}

type DashboardVerifier struct {
	ctx    context.Context
	cancel context.CancelFunc

	mu           sync.Mutex
	apiFail      []apiFailure
	jsErr        []string
	inflight     map[network.RequestID]inflightReq
	lastActivity time.Time

	crawled map[string]crawlOutcome // by account ID, for this run
}

type inflightReq struct {
	url     string
	started time.Time
}

// isDashboardAPI reports whether a request is one of the dashboard's own data calls.
func isDashboardAPI(rawURL string, t network.ResourceType) bool {
	return (t == network.ResourceTypeXHR || t == network.ResourceTypeFetch) &&
		strings.Contains(rawURL, "sellerapp.com")
}

func NewDashboardVerifier() (*DashboardVerifier, error) {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("headless", true),
		chromedp.Flag("no-sandbox", true),
		chromedp.DisableGPU,
		chromedp.NoFirstRun,
		chromedp.NoDefaultBrowserCheck,
	)
	allocCtx, _ := chromedp.NewExecAllocator(context.Background(), opts...)
	ctx, cancel := chromedp.NewContext(allocCtx, chromedp.WithErrorf(func(format string, args ...interface{}) {
		// Newer Chrome sends DOM events chromedp doesn't know; they are harmless.
		if strings.Contains(format, "unhandled") || strings.Contains(fmt.Sprintf(format, args...), "unhandled node event") {
			return
		}
		log.Printf("chromedp: "+format, args...)
	}))

	dv := &DashboardVerifier{ctx: ctx, cancel: cancel,
		inflight: map[network.RequestID]inflightReq{}, crawled: map[string]crawlOutcome{}}

	// Track dashboard API calls (for load detection, failures and slowness)
	// and uncaught JS exceptions throughout the session.
	chromedp.ListenTarget(ctx, func(ev interface{}) {
		dv.mu.Lock()
		defer dv.mu.Unlock()
		switch e := ev.(type) {
		case *network.EventRequestWillBeSent:
			if isDashboardAPI(e.Request.URL, e.Type) {
				dv.inflight[e.RequestID] = inflightReq{url: e.Request.URL, started: time.Now()}
				dv.lastActivity = time.Now()
			}
		case *network.EventResponseReceived:
			if e.Response.Status >= 400 && strings.Contains(e.Response.URL, "api.sellerapp.com") {
				dv.apiFail = append(dv.apiFail, apiFailure{"error", int(e.Response.Status), apiFeature(e.Response.URL)})
			}
		case *network.EventLoadingFinished:
			if r, ok := dv.inflight[e.RequestID]; ok {
				if time.Since(r.started) > slowAPICall {
					dv.apiFail = append(dv.apiFail, apiFailure{"slow", 0, apiFeature(r.url)})
				}
				delete(dv.inflight, e.RequestID)
				dv.lastActivity = time.Now()
			}
		case *network.EventLoadingFailed:
			if r, ok := dv.inflight[e.RequestID]; ok {
				if !e.Canceled {
					dv.apiFail = append(dv.apiFail, apiFailure{"failed", 0, apiFeature(r.url)})
				}
				delete(dv.inflight, e.RequestID)
				dv.lastActivity = time.Now()
			}
		case *runtime.EventExceptionThrown:
			dv.jsErr = append(dv.jsErr, e.ExceptionDetails.Text)
		}
	})

	if err := chromedp.Run(ctx, network.Enable()); err != nil {
		cancel()
		return nil, fmt.Errorf("failed to launch browser: %w", err)
	}
	return dv, nil
}

func (dv *DashboardVerifier) Close() { dv.cancel() }

// reset clears everything captured so far, before loading a new page.
func (dv *DashboardVerifier) reset() {
	dv.mu.Lock()
	defer dv.mu.Unlock()
	dv.apiFail, dv.jsErr = nil, nil
	dv.inflight = map[network.RequestID]inflightReq{}
	dv.lastActivity = time.Now()
}

// drain returns and clears the errors captured since the last reset/drain.
func (dv *DashboardVerifier) drain() ([]apiFailure, []string) {
	dv.mu.Lock()
	defer dv.mu.Unlock()
	af, je := dv.apiFail, dv.jsErr
	dv.apiFail, dv.jsErr = nil, nil
	return af, je
}

// waitForAPIIdle waits until no dashboard API call has been in flight for
// apiQuietPeriod (see the constants). It returns errPageSlow if a call has
// been pending since before maxPageWait - pollingPageWait when time runs out.
func (dv *DashboardVerifier) waitForAPIIdle() chromedp.ActionFunc {
	return func(ctx context.Context) error {
		start := time.Now()
		for {
			dv.mu.Lock()
			busy := len(dv.inflight) > 0
			var oldest time.Duration
			var oldestURL string
			for _, r := range dv.inflight {
				if age := time.Since(r.started); age > oldest {
					oldest, oldestURL = age, r.url
				}
			}
			quietFor := time.Since(dv.lastActivity)
			dv.mu.Unlock()
			elapsed := time.Since(start)
			if elapsed >= minPageWait && !busy && quietFor >= apiQuietPeriod {
				return nil
			}
			if elapsed >= pollingPageWait && !busy {
				return nil // page keeps polling, but nothing is outstanding
			}
			if elapsed >= maxPageWait {
				if oldest >= maxPageWait-pollingPageWait {
					log.Printf("  still waiting on %s after %.0fs", apiFeature(oldestURL), oldest.Seconds())
					return errPageSlow
				}
				return nil
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(150 * time.Millisecond):
			}
		}
	}
}

var errPageSlow = fmt.Errorf("page still loading after %s", maxPageWait)

// switchToSeller points the browser at the given seller, logging in if needed.
func (dv *DashboardVerifier) switchToSeller(accountId string) error {
	baseURL := os.Getenv("DASHBOARD_BASE_URL")
	email := os.Getenv("DASHBOARD_ADMIN_EMAIL")
	password := os.Getenv("DASHBOARD_ADMIN_PASSWORD")

	ctx, cancel := context.WithTimeout(dv.ctx, 45*time.Second)
	defer cancel()

	loginURL := fmt.Sprintf("%s/admin-login?user_id=%s", baseURL, accountId)
	var currentURL string

	dv.reset()
	return chromedp.Run(ctx,
		chromedp.Navigate(loginURL),
		chromedp.WaitReady("body"),
		chromedp.ActionFunc(func(ctx context.Context) error {
			// Let the app redirect if the admin session is still valid.
			if err := dv.waitForAPIIdle().Do(ctx); err != nil && err != errPageSlow {
				return err
			}
			if err := chromedp.Location(&currentURL).Do(ctx); err != nil {
				return err
			}
			if !strings.Contains(currentURL, "admin-login") {
				log.Printf("  switched to %s without login form (now at %s)", accountId, redactQuery(currentURL))
				return nil // already authenticated
			}
			return chromedp.Run(ctx,
				chromedp.WaitVisible(selEmail, chromedp.ByQuery),
				chromedp.Click(selEmail, chromedp.ByQuery),
				chromedp.SendKeys(selEmail, email, chromedp.ByQuery),
				chromedp.Click(selPassword, chromedp.ByQuery),
				chromedp.SendKeys(selPassword, password, chromedp.ByQuery),
				chromedp.WaitEnabled(selSubmit, chromedp.ByQuery),
				chromedp.Click(selSubmit, chromedp.ByQuery),
				chromedp.ActionFunc(func(ctx context.Context) error {
					deadline := time.Now().Add(20 * time.Second)
					for time.Now().Before(deadline) {
						if err := chromedp.Location(&currentURL).Do(ctx); err != nil {
							return err
						}
						if !strings.Contains(currentURL, "admin-login") {
							return nil
						}
						time.Sleep(300 * time.Millisecond)
					}
					return fmt.Errorf("still on login page after 20s")
				}),
			)
		}),
	)
}

// overviewMetrics are metric-card values read from the profit overview page.
type overviewMetrics struct {
	found      bool
	netProfit  string
	revenueStr string
}

// crawlPage navigates to one route, waits for its API calls to settle and
// reports its state plus any API failures.
func (dv *DashboardVerifier) crawlPage(name, path string, metrics *overviewMetrics) (pageResult, []apiFailure) {
	baseURL := os.Getenv("DASHBOARD_BASE_URL")
	dv.reset()

	ctx, cancel := context.WithTimeout(dv.ctx, pageTimeout)
	defer cancel()

	res := pageResult{name: name}
	err := chromedp.Run(ctx,
		chromedp.Navigate(baseURL+path),
		chromedp.WaitReady("body"),
	)
	if err == nil {
		if idleErr := dv.waitForAPIIdle().Do(ctx); idleErr == errPageSlow {
			res.slow = true
		} else {
			err = idleErr
		}
	}
	var landedURL string
	var check pageCheck
	if err == nil {
		err = chromedp.Run(ctx,
			chromedp.Sleep(renderSettle),
			chromedp.Location(&landedURL),
			chromedp.Evaluate(jsPageCheck, &check),
		)
	}
	if err != nil {
		res.timedOut = true
		af, _ := dv.drain()
		return res, af
	}

	// Skeleton placeholders: give the data a little longer to arrive.
	for deadline := time.Now().Add(skeletonGrace); check.Spinners > 0 && time.Now().Before(deadline); {
		if chromedp.Run(ctx, chromedp.Sleep(time.Second), chromedp.Evaluate(jsPageCheck, &check)) != nil {
			break
		}
	}

	// A login URL can be a transient step in the redirect chain; look again.
	if strings.Contains(landedURL, "login") {
		_ = chromedp.Run(ctx, chromedp.Sleep(2*time.Second), chromedp.Location(&landedURL))
	}

	apiFail, jsErr := dv.drain()

	if strings.Contains(landedURL, "login") {
		log.Printf("  %s: landed on %s", name, redactQuery(landedURL))
		res.loginRedirect = true
		return res, apiFail
	}
	// A route that bounces back to /seller/dashboard is unavailable for this seller.
	if path != "/seller/dashboard" && strings.Contains(landedURL, "/seller/dashboard") {
		res.unavailable = true
		return res, apiFail
	}

	res.noData = check.NoData > 0
	res.jsException = len(jsErr) > 0
	res.errorMessage = check.ErrorMsg > 0
	res.stuckLoading = check.Spinners > 0
	if res.stuckLoading {
		log.Printf("  %s: %d loading placeholders still visible after %s extra: %s",
			name, check.Spinners, skeletonGrace, check.SpinnerDesc)
	}
	res.blank = check.BodyLen < blankPageChars
	res.invalidValues = check.Invalid

	if metrics != nil {
		_ = chromedp.Run(ctx,
			chromedp.Evaluate(jsMetric("Net Profit"), &metrics.netProfit),
			chromedp.Evaluate(jsMetric("(Total )?(Sales|Revenue)"), &metrics.revenueStr),
		)
		metrics.found = true
	}
	return res, apiFail
}

// crawlOutcome is the result of checking one account's dashboard.
type crawlOutcome struct {
	findings []string // page and API findings
	metrics  overviewMetrics
}

// GetFindings returns a pipe-separated findings string for an account. The
// dashboard is crawled once per account per run; marketplaces of the same
// account reuse that result. If checkRevenue is set, the dashboard's revenue
// card is cross-checked against dbRevenue (the profile's revenue in Mongo).
func (dv *DashboardVerifier) GetFindings(accountId string, dbRevenue float64, checkRevenue bool) (string, error) {
	if accountId == "" {
		return "no_account_id", nil
	}
	out, ok := dv.crawled[accountId]
	if !ok {
		out = dv.crawlAccount(accountId)
		dv.crawled[accountId] = out
	} else {
		log.Printf("  reusing dashboard findings already collected for account %s", accountId)
	}
	findings := append([]string(nil), out.findings...)
	if checkRevenue {
		findings = append(findings, metricFindings(out.metrics, dbRevenue)...)
	} else if netProfit := metricFindings(overviewMetrics{found: out.metrics.found, netProfit: out.metrics.netProfit}, 0); len(netProfit) > 0 {
		findings = append(findings, netProfit...)
	}
	return strings.Join(findings, "|"), nil
}

// crawlAccount logs in as the account and crawls every dashboard page.
func (dv *DashboardVerifier) crawlAccount(accountId string) crawlOutcome {
	if err := dv.switchToSeller(accountId); err != nil {
		return crawlOutcome{findings: []string{"login_failed:" + sanitize(err.Error())}}
	}

	var results []pageResult
	var allAPIFail []apiFailure
	var metrics overviewMetrics
	for _, r := range crawlRoutes {
		var m *overviewMetrics
		if r.name == "overview" {
			m = &metrics
		}
		t0 := time.Now()
		res, af := dv.crawlPage(r.name, r.path, m)
		res.elapsed = time.Since(t0)
		results = append(results, res)
		allAPIFail = append(allAPIFail, af...)
		if res.loginRedirect {
			// The session is gone; the remaining pages would all say the same.
			break
		}
	}

	times := make([]string, len(results))
	for i, r := range results {
		times[i] = fmt.Sprintf("%s %.1fs", r.name, r.elapsed.Seconds())
	}
	log.Printf("  page times: %s", strings.Join(times, ", "))

	findings := buildPageFindings(results)
	// Deduped API problems: the same failing endpoint on many pages is one finding.
	findings = append(findings, dedupAPIFailures(allAPIFail)...)
	return crawlOutcome{findings: findings, metrics: metrics}
}

// buildPageFindings turns per-page results into findings, collapsing the case
// where every profit-dashboard tab is unavailable into a single finding.
func buildPageFindings(results []pageResult) []string {
	allProfitDown := allProfitTabsDown(results)

	var findings []string
	if allProfitDown {
		findings = append(findings, "profit_dashboard_unavailable")
	}
	for i, res := range results {
		findings = append(findings, pageFindings(res, crawlRoutes[i].isProfit, allProfitDown)...)
	}
	return findings
}

// allProfitTabsDown reports whether every profit-dashboard tab is unavailable.
func allProfitTabsDown(results []pageResult) bool {
	total, down := 0, 0
	for i, r := range crawlRoutes {
		if r.isProfit {
			total++
			if i < len(results) && results[i].unavailable {
				down++
			}
		}
	}
	return total > 0 && down == total
}

// pageFindings returns the findings for a single crawled page.
func pageFindings(res pageResult, isProfit, allProfitDown bool) []string {
	if res.timedOut {
		return []string{res.name + "_page_timeout"}
	}
	if res.loginRedirect {
		return []string{res.name + "_redirected_to_login"}
	}
	var f []string
	if res.unavailable && !(isProfit && allProfitDown) {
		f = append(f, res.name+"_section_unavailable")
	}
	if res.unavailable {
		return f
	}
	if res.slow {
		f = append(f, res.name+"_slow_load")
	}
	if res.blank {
		f = append(f, res.name+"_blank_page")
	}
	if res.noData {
		f = append(f, res.name+"_no_data")
	}
	if res.errorMessage {
		f = append(f, res.name+"_error_message")
	}
	if res.stuckLoading {
		f = append(f, res.name+"_stuck_loading")
	}
	if res.invalidValues {
		f = append(f, res.name+"_invalid_values")
	}
	if res.jsException {
		f = append(f, res.name+"_js_exception")
	}
	return f
}

// metricFindings checks the overview metric cards: negative net profit, and
// revenue that is zero on one side (dashboard vs Mongo) but not the other.
func metricFindings(m overviewMetrics, dbRevenue float64) []string {
	if !m.found {
		return nil
	}
	var findings []string
	if netProfit, err := parseRevenue(m.netProfit); err == nil && netProfit < 0 {
		findings = append(findings, "net_profit_negative")
	}
	if dashRevenue, err := parseRevenue(m.revenueStr); err == nil {
		switch {
		case dashRevenue == 0 && dbRevenue > 0:
			findings = append(findings, "dashboard_revenue_zero_db_has_sales")
		case dashRevenue > 0 && dbRevenue == 0:
			findings = append(findings, "dashboard_has_revenue_db_zero")
		}
	}
	return findings
}

// apiFeature reduces an API URL like /ams/amazon/in/profile/actions/history
// to a short "profile_actions" feature label.
func apiFeature(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "api"
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	for i, p := range parts {
		if p == "amazon" && i+2 < len(parts) {
			feat := parts[i+2:]
			if len(feat) > 2 {
				feat = feat[:2]
			}
			return strings.Join(feat, "_")
		}
	}
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return "api"
}

// dedupAPIFailures collapses repeated endpoint problems into one finding each.
func dedupAPIFailures(fails []apiFailure) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range fails {
		var finding string
		switch f.kind {
		case "failed":
			finding = f.feature + "_api_failed"
		case "slow":
			finding = f.feature + "_api_slow"
		default:
			finding = fmt.Sprintf("%s_api_error:%d", f.feature, f.status)
		}
		if !seen[finding] {
			seen[finding] = true
			out = append(out, finding)
		}
	}
	sort.Strings(out)
	return out
}

func parseRevenue(s string) (float64, error) {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer(",", "", "$", "", "₹", "", "£", "", "€", "").Replace(s)
	multiplier := 1.0
	lower := strings.ToLower(s)
	if strings.HasSuffix(lower, "m") {
		multiplier = 1_000_000
		s = s[:len(s)-1]
	} else if strings.HasSuffix(lower, "k") {
		multiplier = 1_000
		s = s[:len(s)-1]
	}
	val, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return val * multiplier, nil
}

// redactQuery drops the query string (it can carry tokens) for logging.
func redactQuery(raw string) string {
	if i := strings.IndexByte(raw, '?'); i >= 0 {
		return raw[:i] + "?…"
	}
	return raw
}

func sanitize(s string) string {
	return strings.ReplaceAll(strings.TrimSpace(s), "|", ";")
}
