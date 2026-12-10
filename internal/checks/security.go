package checks

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jay-withers/repo-agent/internal/model"
)

// severityRank ranks security severity and plain severity together.
// Anything unrecognised ranks last (9) rather than being dropped.
var severityRank = map[string]int{
	"critical": 0, "high": 1, "error": 1, "medium": 2, "warning": 2, "low": 3, "note": 3,
}

func rankOf(s string) int {
	if r, ok := severityRank[s]; ok {
		return r
	}
	return 9
}

const (
	rulesNamed = 5
	alertPage  = 100
)

// counter is Python's Counter: counts that keep first-seen order.
type counter struct {
	order  []string
	counts map[string]int
}

func newCounter() *counter { return &counter{counts: map[string]int{}} }

func (c *counter) add(k string) {
	if _, ok := c.counts[k]; !ok {
		c.order = append(c.order, k)
	}
	c.counts[k]++
}

// graded is the finding's severity from the worst alert, and the counts by severity, worst first.
func graded(severities []string) (severity, breakdown string) {
	bySeverity := newCounter()
	worst := 9
	for _, name := range severities {
		worst = min(worst, rankOf(name))
		if name == "" {
			name = "unrated"
		}
		bySeverity.add(name)
	}
	severity = "low"
	switch {
	case worst <= 1:
		severity = "high"
	case worst == 2:
		severity = "medium"
	}
	order := append([]string(nil), bySeverity.order...)
	sort.SliceStable(order, func(i, j int) bool { return rankOf(order[i]) < rankOf(order[j]) })
	parts := make([]string, len(order))
	for i, name := range order {
		parts[i] = fmt.Sprintf("%d %s", bySeverity.counts[name], name)
	}
	return severity, strings.Join(parts, ", ")
}

// mostFirst is the counted keys, most frequent first.
func (c *counter) mostFirst() []string {
	keys := append([]string(nil), c.order...)
	sort.SliceStable(keys, func(i, j int) bool {
		ci, cj := c.counts[keys[i]], c.counts[keys[j]]
		if ci != cj {
			return ci > cj
		}
		return keys[i] < keys[j]
	})
	return keys
}

// quoted is each key in backticks, with its count where it appeared more than once.
func (c *counter) quoted(keys []string) []string {
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = "`" + k + "`"
		if n := c.counts[k]; n > 1 {
			parts[i] += fmt.Sprintf(" (%d)", n)
		}
	}
	return parts
}

// firstFew joins the first rulesNamed of parts and counts the rest.
func firstFew(parts []string, noun string) string {
	named := strings.Join(parts[:min(rulesNamed, len(parts))], ", ")
	if len(parts) > rulesNamed {
		named += fmt.Sprintf(" and %d more %s", len(parts)-rulesNamed, noun)
	}
	return named
}

// atLeast is a count of n, qualified where more were left unread.
func atLeast(n int, more bool) string {
	if more {
		return fmt.Sprintf("at least %d", n)
	}
	return fmt.Sprint(n)
}

func earliest(times []*time.Time) *time.Time {
	var oldest *time.Time
	for _, t := range times {
		if t != nil && (oldest == nil || t.Before(*oldest)) {
			oldest = t
		}
	}
	return oldest
}

// OpenCodeScanningAlerts rolls every open alert (CodeQL, Trivy) into one
// finding per repository. It names rule ids and counts and **no file
// paths**: findings go to the triage model, and the location of an unfixed
// vulnerability is the part worth keeping out of it.
func OpenCodeScanningAlerts(s model.RepoSnapshot) []model.Finding {
	if s.CodeScanningAlerts == nil || len(*s.CodeScanningAlerts) == 0 {
		return nil
	}
	alerts := *s.CodeScanningAlerts

	byRule := newCounter()
	tools := map[string]bool{}
	var severities []string
	var created []*time.Time
	for _, a := range alerts {
		severities = append(severities, a.Severity)
		byRule.add(a.Rule)
		tool := a.Tool
		if tool == "" {
			tool = "unknown tool"
		}
		tools[tool] = true
		created = append(created, a.CreatedAt)
	}
	severity, breakdown := graded(severities)
	named := firstFew(byRule.quoted(byRule.mostFirst()), "rule(s)")

	toolNames := make([]string, 0, len(tools))
	for t := range tools {
		toolNames = append(toolNames, t)
	}
	sort.Strings(toolNames)

	var age *int
	if oldest := earliest(created); oldest != nil {
		age = model.Ptr(model.FloorDays(model.Now().Sub(*oldest)))
	}
	return finding(s, "security.open_code_scanning_alerts", severity,
		fmt.Sprintf("%s open %s alert(s)", atLeast(len(alerts), len(alerts) >= alertPage), strings.Join(toolNames, " and ")),
		breakdown+". Rules: "+named+". Code scanning reports without failing the "+
			"build, so these sit in the Security tab until someone fixes or dismisses them.",
		s.URL+"/security/code-scanning", age)
}

// promptFinding is a finding whose detail names things the triage model is not
// sent: it gets promptDetail, and a title holding only counts.
func promptFinding(s model.RepoSnapshot, check, severity, title, detail, promptDetail, url string, age *int) []model.Finding {
	f := finding(s, check, severity, title, detail, url, age)
	f[0].PromptDetail = &promptDetail
	return f
}

// OpenSecretScanningAlerts rolls a repository's open secret scanning alerts into one finding.
func OpenSecretScanningAlerts(s model.RepoSnapshot) []model.Finding {
	if s.SecretAlerts == nil || len(*s.SecretAlerts) == 0 {
		return nil
	}
	byType := newCounter()
	var created []*time.Time
	for _, a := range *s.SecretAlerts {
		byType.add(a.Type)
		created = append(created, a.CreatedAt)
	}
	count := atLeast(len(*s.SecretAlerts), s.SecretAlertsMore)
	advice := "Revoke or rotate each one, then close its alert: removing it from the code leaves it in git history."
	return promptFinding(s, "security.open_secret_scanning_alerts", "high",
		count+" open secret scanning alert(s)",
		"Types: "+firstFew(byType.quoted(byType.mostFirst()), "type(s)")+". "+advice,
		count+" open. "+advice,
		s.URL+"/security/secret-scanning", model.AgeDays(earliest(created)))
}

// OpenDependabotAlerts rolls a repository's open Dependabot alerts into one finding.
// Which packages are vulnerable to what stays out of the triage prompt.
func OpenDependabotAlerts(s model.RepoSnapshot) []model.Finding {
	if s.DependabotAlerts == nil || len(*s.DependabotAlerts) == 0 {
		return nil
	}
	alerts := slices.Clone(*s.DependabotAlerts)
	slices.SortStableFunc(alerts, func(a, b model.DependabotAlert) int { return rankOf(a.Severity) - rankOf(b.Severity) })
	var severities []string
	var created []*time.Time
	named := newCounter()
	for _, a := range alerts {
		severities = append(severities, a.Severity)
		created = append(created, a.CreatedAt)
		named.add("`" + a.Package + "` " + a.GHSA)
	}
	severity, breakdown := graded(severities)
	advice := "Merge the update that fixes each one, or dismiss it with a reason."
	return promptFinding(s, "security.open_dependabot_alerts", severity,
		atLeast(len(alerts), s.DependabotAlertsMore)+" open Dependabot alert(s)",
		breakdown+". Worst first: "+firstFew(named.order, "advisory(ies)")+". "+advice,
		breakdown+". "+advice,
		s.URL+"/security/dependabot", model.AgeDays(earliest(created)))
}

// OldSecrets reports Actions secrets not updated in 12 months, medium once any is 24.
func OldSecrets(s model.RepoSnapshot) []model.Finding {
	if s.ActionsSecrets == nil {
		return nil
	}
	yearAgo, twoYearsAgo := model.Now().AddDate(-1, 0, 0), model.Now().AddDate(-2, 0, 0)
	var old []model.ActionsSecret
	ancient := 0
	for _, secret := range *s.ActionsSecrets {
		if secret.UpdatedAt == nil || secret.UpdatedAt.After(yearAgo) {
			continue
		}
		old = append(old, secret)
		if !secret.UpdatedAt.After(twoYearsAgo) {
			ancient++
		}
	}
	if len(old) == 0 {
		return nil
	}
	slices.SortStableFunc(old, func(a, b model.ActionsSecret) int { return a.UpdatedAt.Compare(*b.UpdatedAt) })
	named := make([]string, len(old))
	for i, secret := range old {
		named[i] = fmt.Sprintf("`%s` (%s)", secret.Name, secret.UpdatedAt.Format(time.DateOnly))
	}
	severity, older := "low", ""
	if ancient > 0 {
		severity, older = "medium", fmt.Sprintf(", %d of them in 24+ months", ancient)
	}
	advice := "Rotate each and update it here, or delete any no workflow uses."
	return promptFinding(s, "security.old_secrets", severity,
		fmt.Sprintf("%d Actions secret(s) not updated in 12+ months", len(old)),
		"Last updated: "+firstFew(named, "secret(s)")+". "+advice,
		fmt.Sprintf("%d not updated in 12+ months%s. %s", len(old), older, advice),
		s.URL+"/settings/secrets/actions", model.AgeDays(old[0].UpdatedAt))
}
