package checks

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
)

const ConfigErrorTitle = "Action Required: Fix Renovate Configuration"

// ConfigError: Renovate opens this issue when it cannot parse the config, and
// does nothing else in the repository until it is fixed.
func ConfigError(s model.RepoSnapshot) []model.Finding {
	if s.OpenIssues == nil {
		return nil
	}
	for _, issue := range *s.OpenIssues {
		if issue.Title == ConfigErrorTitle && model.IsRenovateLogin(issue.Author) {
			return finding(s, "renovate.config_error", "high", "Renovate cannot read its configuration",
				fmt.Sprintf("#%d %s. Until the config is fixed Renovate opens and updates no PRs "+
					"here; the issue says what it could not parse.", issue.Number, pyfmt.Repr(issue.Title)),
				issue.URL, model.AgeDays(issue.CreatedAt))
		}
	}
	return nil
}

func dashboard(s model.RepoSnapshot) *model.Issue {
	if s.OpenIssues == nil {
		return nil
	}
	for _, issue := range *s.OpenIssues {
		if issue.Title == model.DashboardTitle && model.IsRenovateLogin(issue.Author) {
			return &issue
		}
	}
	return nil
}

var (
	htmlComment = regexp.MustCompile(`<!--.*?-->`)
	// Only an item tied to a branch is an update; "approve-all-pending-prs" and the like are buttons.
	branchItem = regexp.MustCompile(`<!--\s*[a-z-]+-branch=`)
)

// dashboardSection is the bullet items under one "## " heading, comments and
// checkboxes stripped. branchesOnly keeps only items that name a branch.
func dashboardSection(body, heading string, branchesOnly bool) []string {
	var items []string
	in := false
	for _, line := range pyfmt.SplitLines(body) {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") || trimmed == "---" {
			in = trimmed == "## "+heading
			continue
		}
		if !in || !strings.HasPrefix(trimmed, "- ") {
			continue
		}
		if branchesOnly && !branchItem.MatchString(trimmed) {
			continue
		}
		item := strings.TrimSpace(htmlComment.ReplaceAllString(strings.TrimPrefix(trimmed, "- "), ""))
		item = strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(item, "[ ]"), "[x]"))
		if item != "" {
			items = append(items, item)
		}
	}
	return items
}

func quoted(items []string) string {
	parts := make([]string, 0, min(maxNamed, len(items)))
	for _, item := range items[:min(maxNamed, len(items))] {
		parts = append(parts, pyfmt.Repr(item))
	}
	return strings.Join(parts, ", ")
}

// DashboardProblems: a repository problem stops or blinds every run, so it
// outranks an update that failed on its own.
func DashboardProblems(s model.RepoSnapshot) []model.Finding {
	issue := dashboard(s)
	if issue == nil {
		return nil
	}
	problems := dashboardSection(issue.Body, "Repository problems", false)
	errored := dashboardSection(issue.Body, "Errored", true)
	if len(problems) == 0 && len(errored) == 0 {
		return nil
	}
	var said []string
	if len(problems) > 0 {
		said = append(said, "Repository problems: "+quoted(problems)+".")
	}
	if len(errored) > 0 {
		said = append(said, fmt.Sprintf("%d update(s) errored: %s.", len(errored), quoted(errored)))
	}
	severity, title := "medium", "Renovate updates are erroring"
	if len(problems) > 0 {
		severity, title = "high", "Renovate reports repository problems"
	}
	return finding(s, "renovate.dashboard_problems", severity, title,
		strings.Join(said, " ")+" The Dependency Dashboard links Renovate's logs for the run.",
		issue.URL, nil)
}

// PendingApproval: updates Renovate holds until a person ticks them.
func PendingApproval(s model.RepoSnapshot) []model.Finding {
	issue := dashboard(s)
	if issue == nil {
		return nil
	}
	pending := dashboardSection(issue.Body, "Pending Approval", true)
	if len(pending) == 0 {
		return nil
	}
	return finding(s, "renovate.pending_approval", "low", fmt.Sprintf("%d update(s) waiting for approval on the Dependency Dashboard", len(pending)),
		quoted(pending)+". Renovate opens none of these until its box is ticked on the Dependency Dashboard.",
		issue.URL, nil)
}
