package checks

import (
	"strings"
	"testing"
	"time"

	"github.com/jay-withers/repo-agent/internal/model"
)

var testNow = time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)

func frozenClock(t *testing.T) {
	t.Helper()
	model.Now = func() time.Time { return testNow }
	t.Cleanup(func() { model.Now = func() time.Time { return time.Now().UTC() } })
}

func daysAgo(d int) *time.Time { return model.Ptr(testNow.Add(-time.Duration(d) * 24 * time.Hour)) }

// dashboardBody is Renovate's own Dependency Dashboard markdown, every section
// the checks read plus the ones they must not.
const dashboardBody = `This issue lists Renovate updates and detected dependencies. Read the [Dependency Dashboard](https://docs.renovatebot.com/key-concepts/dashboard/) docs to learn more.

## Repository problems

Renovate tried to run on this repository, but found these problems.

 - WARN: Cannot access vulnerability alerts. Please ensure permissions have been granted.

## Errored

These updates encountered an error and will be retried. Click a checkbox below to force a retry now.

 - [ ] <!-- retry-branch=renovate/foo-2.x -->Update dependency foo to v2

## Pending Approval

The following branches are pending approval. To create them, click on a checkbox below.

 - [ ] <!-- approve-branch=renovate/bar-3.x -->Update dependency bar to v3
 - [ ] <!-- approve-branch=renovate/baz-4.x -->Update dependency baz to v4
 - [ ] <!-- approve-all-pending-prs -->🔐 **Create all pending approval PRs at once** 🔐

## Awaiting Schedule

The following updates are awaiting their schedule. To get an update now, click on a checkbox below.

 - [ ] <!-- unschedule-branch=renovate/qux-1.x -->Update dependency qux to v1.2.3

## Detected dependencies

<details><summary>gomod</summary>
<blockquote>

<details><summary>go.mod</summary>

 - ` + "`golang.org/x/net v0.1.0`" + `

</details>

</blockquote>
</details>

---

- [ ] <!-- manual job -->Check this box to trigger a request for Renovate to run again on this repository
`

func withDashboard(body string) model.RepoSnapshot {
	s := snap()
	s.OpenIssues = &[]model.Issue{
		{Number: 3, Title: "Dependency Dashboard", Author: "renovate[bot]", Body: body, URL: "https://github.com/o/a/issues/3"},
	}
	return s
}

// section keeps only the named Dashboard sections, in Renovate's order.
func section(names ...string) string {
	var keep []string
	for _, part := range strings.Split(dashboardBody, "\n## ") {
		for _, n := range names {
			if strings.HasPrefix(part, n+"\n") {
				keep = append(keep, "## "+part)
			}
		}
	}
	return "Intro.\n\n" + strings.Join(keep, "\n")
}

func TestConfigErrorReportsRenovatesActionRequiredIssue(t *testing.T) {
	s := snap()
	if got := ConfigError(s); len(got) != 0 {
		t.Errorf("issues unknown must stay silent: %v", got)
	}
	s.OpenIssues = &[]model.Issue{{Number: 1, Title: "Dependency Dashboard"}}
	if got := ConfigError(s); len(got) != 0 {
		t.Errorf("no config error issue: %v", got)
	}
	s.OpenIssues = &[]model.Issue{{Number: 9, Title: "Action Required: Fix Renovate Configuration", Author: "jay"}}
	if got := ConfigError(s); len(got) != 0 {
		t.Errorf("only Renovate's own issue counts: %v", got)
	}
	s.OpenIssues = &[]model.Issue{{Number: 9, Title: "Action Required: Fix Renovate Configuration", Author: "renovate[bot]", URL: "https://github.com/o/a/issues/9"}}
	got := ConfigError(s)
	if len(got) != 1 || got[0].Check != "renovate.config_error" || got[0].Severity != "high" ||
		got[0].EvidenceURL != "https://github.com/o/a/issues/9" || !strings.Contains(got[0].Detail, "#9") {
		t.Errorf("got %+v", got)
	}
}

func TestDashboardProblemsAreHighAndNamed(t *testing.T) {
	got := DashboardProblems(withDashboard(dashboardBody))
	if len(got) != 1 || got[0].Check != "renovate.dashboard_problems" || got[0].Severity != "high" ||
		!strings.Contains(got[0].Detail, "WARN: Cannot access vulnerability alerts. Please ensure permissions have been granted.") ||
		got[0].EvidenceURL != "https://github.com/o/a/issues/3" {
		t.Errorf("got %+v", got)
	}
}

func TestDashboardErroredUpdatesAreMediumAndNamedWithoutMarkup(t *testing.T) {
	got := DashboardProblems(withDashboard(section("Errored")))
	if len(got) != 1 || got[0].Severity != "medium" || !strings.Contains(got[0].Detail, "Update dependency foo to v2") {
		t.Fatalf("got %+v", got)
	}
	for _, leak := range []string{"<!--", "retry-branch", "[ ]"} {
		if strings.Contains(got[0].Detail, leak) {
			t.Errorf("%q leaked: %s", leak, got[0].Detail)
		}
	}
}

func TestDashboardTextBeyondTheNamedLinesNeverLeaks(t *testing.T) {
	s := withDashboard(dashboardBody)
	var all []model.Finding
	for _, check := range []Check{DashboardProblems, PendingApproval} {
		all = append(all, check(s)...)
	}
	for _, f := range all {
		for _, leak := range []string{"qux", "golang.org", "Check this box", "Create all pending", "docs.renovatebot.com", "Renovate tried to run", "<!--"} {
			if strings.Contains(f.Title+f.Detail, leak) {
				t.Errorf("%s leaked %q: %s", f.Check, leak, f.Detail)
			}
		}
	}
}

func TestDashboardChecksAreSilentWithoutTheirSections(t *testing.T) {
	quiet := map[string]model.RepoSnapshot{
		"issues unknown":  snap(),
		"no dashboard":    func() model.RepoSnapshot { s := snap(); s.OpenIssues = &[]model.Issue{}; return s }(),
		"neither section": withDashboard(section("Awaiting Schedule", "Detected dependencies")),
		"empty sections":  withDashboard("## Repository problems\n\n## Errored\n\n## Pending Approval\n\nNothing here.\n"),
		"not Renovate's issue": func() model.RepoSnapshot {
			s := withDashboard(dashboardBody)
			(*s.OpenIssues)[0].Author = "someone"
			return s
		}(),
		"not called a Dashboard": func() model.RepoSnapshot {
			s := withDashboard(dashboardBody)
			(*s.OpenIssues)[0].Title = "Notes"
			return s
		}(),
	}
	for name, s := range quiet {
		for check, fn := range map[string]Check{"problems": DashboardProblems, "approval": PendingApproval} {
			if got := fn(s); len(got) != 0 {
				t.Errorf("%s, %s: %+v", name, check, got)
			}
		}
	}
}

func TestPendingApprovalNamesEachUpdate(t *testing.T) {
	got := PendingApproval(withDashboard(dashboardBody))
	if len(got) != 1 || got[0].Check != "renovate.pending_approval" || got[0].Severity != "low" ||
		!strings.Contains(got[0].Detail, "Update dependency bar to v3") || !strings.Contains(got[0].Detail, "Update dependency baz to v4") ||
		got[0].Title != "2 update(s) waiting for approval on the Dependency Dashboard" || strings.Contains(got[0].Detail, "major") {
		t.Errorf("got %+v", got)
	}
}

func onboarded() model.RepoSnapshot {
	s := snap()
	s.RenovateConfig = model.Ptr("{}")
	s.RenovateConfigPath = model.Ptr("renovate.json")
	s.CreatedAt = daysAgo(400)
	s.RenovatePREver = model.Ptr(true)
	return s
}

func merged(author string, days int) model.PullRequest {
	return model.PullRequest{Author: author, MergedAt: daysAgo(days)}
}

func TestGoneQuietWhenRenovateHasMergedNothingFor28Days(t *testing.T) {
	frozenClock(t)
	s := onboarded()
	s.MergedPRs = &[]model.PullRequest{merged("jay", 1), merged("renovate[bot]", 40), merged("renovate", 30)}
	got := GoneQuiet(s)
	if len(got) != 1 || got[0].Check != "renovate.gone_quiet" || got[0].Severity != "low" || got[0].AgeDays == nil || *got[0].AgeDays != 30 {
		t.Fatalf("got %+v", got)
	}

	s.MergedPRs = &[]model.PullRequest{merged("jay", 1)}
	got = GoneQuiet(s)
	if len(got) != 1 || got[0].AgeDays != nil || !strings.Contains(got[0].Detail, "None of the 1 merged PR(s)") {
		t.Errorf("none among a page that holds every merge: %+v", got)
	}

	s.MergedPRs = &[]model.PullRequest{}
	got = GoneQuiet(s)
	if len(got) != 1 || !strings.Contains(got[0].Detail, "No pull request has ever been merged") {
		t.Errorf("nothing ever merged, though Renovate has opened PRs: %+v", got)
	}
}

func TestGoneQuietCannotTellFromAFullPageOrAnUnknownHistory(t *testing.T) {
	frozenClock(t)
	s := onboarded()
	full := make([]model.PullRequest, MergedPRPage)
	for i := range full {
		full[i] = merged("jay", 1)
	}
	s.MergedPRs = &full
	if got := GoneQuiet(s); len(got) != 0 {
		t.Errorf("a recent Renovate merge may be off a full page: %+v", got)
	}
	for _, page := range [][]model.PullRequest{{}, {merged("jay", 1)}} {
		s.MergedPRs = &page
		s.RenovatePREver = nil
		if got := GoneQuiet(s); len(got) != 0 {
			t.Errorf("Renovate not known to have opened a PR, %d merged: %+v", len(page), got)
		}
	}
}

func TestGoneQuietIsSilent(t *testing.T) {
	frozenClock(t)
	cases := map[string]func(*model.RepoSnapshot){
		"merged within 28 days": func(s *model.RepoSnapshot) {
			s.MergedPRs = &[]model.PullRequest{merged("renovate[bot]", 27)}
		},
		"merged PRs unknown": func(s *model.RepoSnapshot) { s.MergedPRs = nil },
		"no Renovate config": func(s *model.RepoSnapshot) { s.RenovateConfig = nil },
		"onboarding unmerged": func(s *model.RepoSnapshot) {
			s.OpenPRs = []model.PullRequest{{Number: 1, Title: "Configure Renovate", Author: "renovate[bot]", CreatedAt: daysAgo(50)}}
		},
		"never opened a PR": func(s *model.RepoSnapshot) { s.RenovatePREver = model.Ptr(false) },
		"repository younger than 28 days": func(s *model.RepoSnapshot) {
			s.CreatedAt = daysAgo(10)
		},
	}
	for name, mutate := range cases {
		s := onboarded()
		s.MergedPRs = &[]model.PullRequest{merged("jay", 1)}
		mutate(&s)
		if got := GoneQuiet(s); len(got) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestSecurityPROpenTwoDaysIsHigh(t *testing.T) {
	frozenClock(t)
	s := snap()
	s.OpenPRs = []model.PullRequest{
		{Number: 4, Title: "Update dependency x to v1.2.4 [SECURITY]", Author: "renovate[bot]", CreatedAt: daysAgo(3), URL: "u4"},
		{Number: 5, Title: "Update dependency y to v2.0.1 [SECURITY]", Author: "renovate[bot]", CreatedAt: daysAgo(1)},
		{Number: 6, Title: "Bump z [SECURITY]", Author: "jay", CreatedAt: daysAgo(9)},
		{Number: 7, Title: "Update dependency w to v3", Author: "renovate[bot]", CreatedAt: daysAgo(9)},
	}
	got := SecurityPROpen(s)
	if len(got) != 1 || got[0].Check != "renovate.security_pr_open" || got[0].Severity != "high" ||
		!strings.Contains(got[0].Detail, "#4") || strings.Contains(got[0].Detail, "#5") ||
		strings.Contains(got[0].Detail, "#6") || strings.Contains(got[0].Detail, "#7") || *got[0].AgeDays != 3 {
		t.Errorf("got %+v", got)
	}
	s.OpenPRs = s.OpenPRs[1:]
	if got := SecurityPROpen(s); len(got) != 0 {
		t.Errorf("under two days, a person's PR, or no [SECURITY]: %+v", got)
	}
}

func TestFreezeInPlaceNamesThePackagesAndWhatLiftsThem(t *testing.T) {
	s := snap()
	if got := FreezeInPlace(s); len(got) != 0 {
		t.Errorf("unread: %+v", got)
	}
	s.RenovateFreeze = &model.Freeze{Path: "terraform.json"}
	if got := FreezeInPlace(s); len(got) != 0 {
		t.Errorf("no freeze rules: %+v", got)
	}
	why := "Freeze for the vendor breach of 5 December 2026"
	s.RenovateFreeze.Rules = []model.FreezeRule{
		{What: "hashicorp/**, registry.terraform.io/hashicorp/**", Why: why},
		{What: "terraform (mise)", Why: why},
	}
	got := FreezeInPlace(s)
	if len(got) != 1 || got[0].Check != "renovate.freeze_in_place" || got[0].Severity != "low" ||
		!strings.Contains(got[0].Detail, "hashicorp/**, registry.terraform.io/hashicorp/**; terraform (mise)") ||
		strings.Count(got[0].Detail, why) != 1 || strings.Contains(got[0].Detail, "HCSEC") ||
		got[0].EvidenceURL != "https://github.com/o/a/blob/main/terraform.json" {
		t.Errorf("got %+v", got)
	}
}
