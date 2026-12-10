package checks

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jay-withers/repo-agent/internal/model"
)

func freeze(t *testing.T) time.Time {
	t.Helper()
	now := time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)
	restore := model.Now
	model.Now = func() time.Time { return now }
	t.Cleanup(func() { model.Now = restore })
	return now
}

func one(t *testing.T, findings []model.Finding) model.Finding {
	t.Helper()
	if len(findings) != 1 {
		t.Fatalf("want one finding, got %+v", findings)
	}
	return findings[0]
}

// absent fails where any of the words reached what the triage model or the state is given.
func absent(t *testing.T, f model.Finding, words ...string) {
	t.Helper()
	if f.PromptDetail == nil {
		t.Fatal("the prompt would be sent the whole detail")
	}
	for _, w := range words {
		if strings.Contains(f.Title, w) || strings.Contains(*f.PromptDetail, w) {
			t.Errorf("%q in title %q or prompt detail %q", w, f.Title, *f.PromptDetail)
		}
	}
}

func TestSecurityAlertChecksAreSilentWhenUnknownOrEmpty(t *testing.T) {
	unknown, empty := snap(), snap()
	empty.SecretAlerts = &[]model.SecretScanningAlert{}
	empty.DependabotAlerts = &[]model.DependabotAlert{}
	empty.ActionsSecrets = &[]model.ActionsSecret{}
	for name, s := range map[string]model.RepoSnapshot{"unknown": unknown, "empty": empty} {
		for _, check := range []Check{OpenSecretScanningAlerts, OpenDependabotAlerts, OldSecrets} {
			if got := check(s); len(got) != 0 {
				t.Errorf("%s: %+v", name, got)
			}
		}
	}
}

func TestOpenSecretScanningAlertsAreOneHighFindingNamingTypesOnlyInTheEmail(t *testing.T) {
	now := freeze(t)
	s := snap()
	s.SecretAlerts = &[]model.SecretScanningAlert{
		{Type: "Slack Token", CreatedAt: model.Ptr(now.Add(-24 * time.Hour))},
		{Type: "AWS Key", CreatedAt: model.Ptr(now.Add(-72 * time.Hour))},
		{Type: "AWS Key"},
	}
	f := one(t, OpenSecretScanningAlerts(s))
	if f.Check != "security.open_secret_scanning_alerts" || f.Severity != "high" ||
		f.Title != "3 open secret scanning alert(s)" || f.EvidenceURL != s.URL+"/security/secret-scanning" ||
		f.AgeDays == nil || *f.AgeDays != 3 {
		t.Errorf("got %+v", f)
	}
	if !strings.Contains(f.Detail, "`AWS Key` (2), `Slack Token`") {
		t.Errorf("detail %q", f.Detail)
	}
	absent(t, f, "AWS", "Slack")
}

func TestOpenDependabotAlertsAreGradedByTheWorstAndNamePackagesOnlyInTheEmail(t *testing.T) {
	now := freeze(t)
	s := snap()
	s.DependabotAlerts = &[]model.DependabotAlert{
		{Package: "lodash", GHSA: "GHSA-aaaa", Severity: "low", CreatedAt: model.Ptr(now.Add(-48 * time.Hour))},
		{Package: "axios", GHSA: "GHSA-bbbb", Severity: "critical"},
		{Package: "left-pad", GHSA: "GHSA-cccc"},
	}
	f := one(t, OpenDependabotAlerts(s))
	if f.Check != "security.open_dependabot_alerts" || f.Severity != "high" || f.Title != "3 open Dependabot alert(s)" ||
		f.EvidenceURL != s.URL+"/security/dependabot" || f.AgeDays == nil || *f.AgeDays != 2 {
		t.Errorf("got %+v", f)
	}
	if !strings.HasPrefix(f.Detail, "1 critical, 1 low, 1 unrated. ") ||
		!strings.Contains(f.Detail, "`axios` GHSA-bbbb, `lodash` GHSA-aaaa, `left-pad` GHSA-cccc") {
		t.Errorf("detail %q", f.Detail)
	}
	absent(t, f, "lodash", "axios", "left-pad", "GHSA")
	if !strings.HasPrefix(*f.PromptDetail, "1 critical, 1 low, 1 unrated.") {
		t.Errorf("prompt detail %q", *f.PromptDetail)
	}

	for severity, want := range map[string]string{"high": "high", "medium": "medium", "low": "low", "": "low"} {
		s.DependabotAlerts = &[]model.DependabotAlert{{Package: "p", Severity: severity}}
		if got := one(t, OpenDependabotAlerts(s)); got.Severity != want {
			t.Errorf("%q graded %s", severity, got.Severity)
		}
	}
}

func TestAFullPageOfAlertsSaysAtLeastAndNamesTheWorstFive(t *testing.T) {
	s := snap()
	var deps []model.DependabotAlert
	var secrets []model.SecretScanningAlert
	for i := range 100 {
		deps = append(deps, model.DependabotAlert{Package: fmt.Sprintf("p%02d", i), GHSA: "G", Severity: "low"})
		secrets = append(secrets, model.SecretScanningAlert{Type: "T"})
	}
	deps[99].Severity = "critical"
	s.DependabotAlerts, s.SecretAlerts = &deps, &secrets
	if got := one(t, OpenDependabotAlerts(s)); got.Title != "100 open Dependabot alert(s)" {
		t.Errorf("everything was read: %q", got.Title)
	}
	if got := one(t, OpenSecretScanningAlerts(s)); got.Title != "100 open secret scanning alert(s)" {
		t.Errorf("everything was read: %q", got.Title)
	}
	s.DependabotAlertsMore, s.SecretAlertsMore = true, true
	f := one(t, OpenDependabotAlerts(s))
	if f.Title != "at least 100 open Dependabot alert(s)" || !strings.Contains(f.Detail, "`p99` G, `p00` G") ||
		!strings.Contains(f.Detail, "and 95 more") {
		t.Errorf("%q %q", f.Title, f.Detail)
	}
	if got := one(t, OpenSecretScanningAlerts(s)); got.Title != "at least 100 open secret scanning alert(s)" {
		t.Errorf("%q", got.Title)
	}
}

func TestSecretsNotUpdatedInTwelveMonthsAreReportedOnlyByCountToTheModel(t *testing.T) {
	now := freeze(t)
	at := func(years, days int) *time.Time { return model.Ptr(now.AddDate(years, 0, days)) }
	s := snap()
	s.ActionsSecrets = &[]model.ActionsSecret{
		{Name: "FRESH", UpdatedAt: at(-1, 1)},
		{Name: "YEAR_OLD", UpdatedAt: at(-1, 0)},
		{Name: "UNDATED"},
	}
	f := one(t, OldSecrets(s))
	if f.Check != "security.old_secrets" || f.Severity != "low" ||
		f.Title != "1 Actions secret(s) not updated in 12+ months" ||
		f.EvidenceURL != s.URL+"/settings/secrets/actions" || f.AgeDays == nil || *f.AgeDays != 365 {
		t.Errorf("got %+v", f)
	}
	if !strings.Contains(f.Detail, "`YEAR_OLD` (2025-11-29)") || strings.Contains(f.Detail, "FRESH") {
		t.Errorf("detail %q", f.Detail)
	}
	absent(t, f, "YEAR_OLD")

	*s.ActionsSecrets = append(*s.ActionsSecrets, model.ActionsSecret{Name: "ANCIENT", UpdatedAt: at(-2, 0)})
	f = one(t, OldSecrets(s))
	if f.Severity != "medium" || f.Title != "2 Actions secret(s) not updated in 12+ months" ||
		!strings.Contains(f.Detail, "`ANCIENT` (2024-11-29), `YEAR_OLD`") ||
		!strings.Contains(*f.PromptDetail, "1 of them in 24+ months") {
		t.Errorf("got %+v, prompt %q", f, *f.PromptDetail)
	}
	absent(t, f, "ANCIENT", "YEAR_OLD")

	s.ActionsSecrets = &[]model.ActionsSecret{{Name: "FRESH", UpdatedAt: at(0, -30)}}
	if got := OldSecrets(s); len(got) != 0 {
		t.Errorf("got %+v", got)
	}
}
