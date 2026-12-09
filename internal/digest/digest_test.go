package digest

import (
	"strings"
	"testing"
	"time"

	"github.com/jay-withers/repo-agent/internal/model"
)

func withBalance(low bool) model.ScanResult {
	return model.ScanResult{ImageTag: "v1", Usage: &model.TriageUsage{Model: "deepseek-flash",
		BalanceUSD: model.Ptr("0.42"), LowBalance: low}}
}

const banner = "DeepSeek balance is $0.42: triage stops when it runs out. Top it up."

func TestALowBalanceLeadsTheDigest(t *testing.T) {
	r := withBalance(true)
	if text := Text(r); !strings.HasPrefix(text, banner+"\n\nScanned 0 repositories.") {
		t.Errorf("text starts %q", text[:min(120, len(text))])
	}
	html := HTML(r)
	if i, j := strings.Index(html, banner), strings.Index(html, "Scanned <strong>"); i < 0 || i > j {
		t.Errorf("html %s", html)
	}
	if strings.Contains(Subject(r), "balance") {
		t.Error("the subject is unchanged")
	}
}

func TestABalanceThatIsNotLowHasNoBanner(t *testing.T) {
	for name, r := range map[string]model.ScanResult{"healthy": withBalance(false), "no triage": {ImageTag: "v1"}} {
		if strings.Contains(Text(r), "triage stops") || strings.Contains(HTML(r), "triage stops") {
			t.Errorf("%s: banner shown", name)
		}
	}
}

func shipped() model.ScanResult {
	at := model.Ptr(time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC))
	return model.ScanResult{
		ImageTag: "v1",
		Findings: []model.Finding{{Repo: "o/a", Check: "c", Severity: "low", Title: "t", Detail: "d"}},
		Resolved: []model.Resolved{{Repo: "o/a", Title: "gone"}},
		Shipped: []model.Shipped{
			{Repo: "o/a", Releases: []model.Release{{Tag: "v2.0.0", PublishedAt: at, URL: "https://github.com/o/a/releases/tag/v2.0.0"}, {Tag: "v1.9.0", PublishedAt: at}}},
			{Repo: "o/<b>", Releases: []model.Release{{Tag: "v0.1.0", PublishedAt: at, URL: "https://github.com/o/b/releases/tag/v0.1.0"}}},
		},
	}
}

func TestShippedThisWeekSitsUnderTheFindings(t *testing.T) {
	text := Text(shipped())
	section := "Shipped this week:\n  o/a: v2.0.0, v1.9.0\n  o/<b>: v0.1.0\n"
	i, j, k := strings.Index(text, "      d\n"), strings.Index(text, section), strings.Index(text, "Resolved since last run")
	if j < 0 || i > j || j > k {
		t.Errorf("text:\n%s", text)
	}
	html := HTML(shipped())
	want := "<h2 style='font-size:16px'>Shipped this week</h2><ul>" +
		"<li>o/a: <a href='https://github.com/o/a/releases/tag/v2.0.0'>v2.0.0</a>, v1.9.0</li>" +
		"<li>o/&lt;b&gt;: <a href='https://github.com/o/b/releases/tag/v0.1.0'>v0.1.0</a></li></ul>"
	i, j, k = strings.Index(html, ">Findings<"), strings.Index(html, want), strings.Index(html, ">Resolved since last run<")
	if j < 0 || i > j || j > k {
		t.Errorf("html %s", html)
	}
}

func TestNothingShippedLeavesTheSectionOut(t *testing.T) {
	r := shipped()
	r.Shipped = nil
	if strings.Contains(Text(r), "Shipped") || strings.Contains(HTML(r), "Shipped") {
		t.Error("an empty section was rendered")
	}
}

func TestTheFooterOfARunWithNoTriageCallGivesOnlyTheBalance(t *testing.T) {
	if got := TriageFooter(model.TriageUsage{BalanceUSD: model.Ptr("0.00"), LowBalance: true}); got != "DeepSeek $0.00 left" {
		t.Errorf("got %q", got)
	}
}

func TestAFullPageOfShippedReleasesSaysThereMayBeMore(t *testing.T) {
	r := shipped()
	r.Shipped[0].More = true
	if !strings.Contains(Text(r), "  o/a: v2.0.0, v1.9.0 … and more\n") ||
		!strings.Contains(HTML(r), ">v2.0.0</a>, v1.9.0 … and more</li>") {
		t.Errorf("text:\n%s\nhtml %s", Text(r), HTML(r))
	}
}
