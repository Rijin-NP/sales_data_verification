package service

import (
	"reflect"
	"testing"
)

func TestPageFindings(t *testing.T) {
	cases := []struct {
		name string
		res  pageResult
		want []string
	}{
		{"clean", pageResult{name: "revenue"}, nil},
		{"timeout wins", pageResult{name: "ads", timedOut: true, noData: true}, []string{"ads_page_timeout"}},
		{"login", pageResult{name: "home", loginRedirect: true}, []string{"home_redirected_to_login"}},
		{"unavailable hides content checks", pageResult{name: "ads", unavailable: true, blank: true}, []string{"ads_section_unavailable"}},
		{"content problems", pageResult{name: "refunds", slow: true, blank: true, noData: true, errorMessage: true, stuckLoading: true, invalidValues: true, jsException: true},
			[]string{"refunds_slow_load", "refunds_blank_page", "refunds_no_data", "refunds_error_message", "refunds_stuck_loading", "refunds_invalid_values", "refunds_js_exception"}},
	}
	for _, c := range cases {
		if got := pageFindings(c.res, false, false); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestBuildPageFindingsCollapsesProfitTabsAndToleratesEarlyStop(t *testing.T) {
	results := make([]pageResult, len(crawlRoutes))
	for i, r := range crawlRoutes {
		results[i] = pageResult{name: r.name, unavailable: r.isProfit}
	}
	got := buildPageFindings(results)
	if len(got) != 1 || got[0] != "profit_dashboard_unavailable" {
		t.Fatalf("got %v", got)
	}
	// Crawl stopped after a login redirect on the first page.
	got = buildPageFindings([]pageResult{{name: "home", loginRedirect: true}})
	if !reflect.DeepEqual(got, []string{"home_redirected_to_login"}) {
		t.Fatalf("got %v", got)
	}
}

func TestMetricFindings(t *testing.T) {
	cases := []struct {
		m         overviewMetrics
		dbRevenue float64
		want      []string
	}{
		{overviewMetrics{}, 100, nil}, // overview not read
		{overviewMetrics{found: true, netProfit: "-$1.2K", revenueStr: "$5K"}, 10, []string{"net_profit_negative"}},
		{overviewMetrics{found: true, revenueStr: "$0"}, 250, []string{"dashboard_revenue_zero_db_has_sales"}},
		{overviewMetrics{found: true, revenueStr: "₹1,234"}, 0, []string{"dashboard_has_revenue_db_zero"}},
		{overviewMetrics{found: true, revenueStr: ""}, 250, nil}, // card not found: no guess
	}
	for i, c := range cases {
		if got := metricFindings(c.m, c.dbRevenue); !reflect.DeepEqual(got, c.want) {
			t.Errorf("case %d: got %v, want %v", i, got, c.want)
		}
	}
}

func TestDedupAPIFailures(t *testing.T) {
	got := dedupAPIFailures([]apiFailure{
		{"error", 500, "profile_actions"},
		{"error", 500, "profile_actions"},
		{"failed", 0, "inventory"},
		{"slow", 0, "traffic"},
	})
	want := []string{"inventory_api_failed", "profile_actions_api_error:500", "traffic_api_slow"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}
