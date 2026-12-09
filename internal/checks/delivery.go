package checks

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
)

// The labels jay-withers/workflows puts on its issues: rename one there and these checks go silent.
const (
	TerraformPendingLabel = "terraform-pending"
	DeployPendingLabel    = "deploy-pending"
	DeployFailedLabel     = "deploy-failed"
	BuildFailedLabel      = "build-failed"
)

func labelled(s model.RepoSnapshot, label string) []model.Issue {
	if s.OpenIssues == nil {
		return nil
	}
	var out []model.Issue
	for _, issue := range *s.OpenIssues {
		if slices.Contains(issue.Labels, label) {
			out = append(out, issue)
		}
	}
	return out
}

func namedIssues(issues []model.Issue) string {
	parts := make([]string, len(issues))
	for i, issue := range issues {
		parts[i] = fmt.Sprintf("#%d %s", issue.Number, pyfmt.Repr(issue.Title))
	}
	return strings.Join(parts, ", ")
}

func labelURL(s model.RepoSnapshot, label string) string {
	return s.URL + "/issues?q=is%3Aissue+is%3Aopen+label%3A" + label
}

func oldestIssue(issues []model.Issue) *int {
	var oldest *int
	for _, i := range issues {
		if age := model.AgeDays(i.CreatedAt); age != nil && (oldest == nil || *age > *oldest) {
			oldest = age
		}
	}
	return oldest
}

// DeployFailed: deploys or applies on main that failed and have not
// succeeded since.
func DeployFailed(s model.RepoSnapshot) []model.Finding {
	issues := labelled(s, DeployFailedLabel)
	if len(issues) == 0 {
		return nil
	}
	return finding(s, "delivery.deploy_failed", "high", fmt.Sprintf("%d failed deploy(s) not yet fixed", len(issues)),
		namedIssues(issues)+". Each issue links the failed run. Fix the cause and re-run "+
			"it; the next successful run closes the issue.",
		labelURL(s, DeployFailedLabel), oldestIssue(issues))
}

// BuildFailed: scheduled builds of main that failed. Until main builds,
// every Renovate PR's container-build fails the same way.
func BuildFailed(s model.RepoSnapshot) []model.Finding {
	issues := labelled(s, BuildFailedLabel)
	if len(issues) == 0 {
		return nil
	}
	return finding(s, "delivery.build_failed", "high", "Image build on main is failing",
		namedIssues(issues)+". The issue links the failed run: the image no longer builds, "+
			"or Trivy found a fixable CRITICAL/HIGH vulnerability. Fix it on main; every "+
			"Renovate PR fails container-build until then. The next green build closes it.",
		labelURL(s, BuildFailedLabel), oldestIssue(issues))
}

// TerraformPending: Terraform merged to main and waiting to be applied.
func TerraformPending(s model.RepoSnapshot) []model.Finding {
	issues := labelled(s, TerraformPendingLabel)
	if len(issues) == 0 {
		return nil
	}
	return finding(s, "delivery.terraform_pending", "medium", "Terraform changes waiting to be applied",
		namedIssues(issues)+". Review the plan the issue links, then run cd-terraform from "+
			"the Actions tab to apply; the issue closes itself once nothing is left to apply.",
		labelURL(s, TerraformPendingLabel), oldestIssue(issues))
}

// DeployPending: releases held from deploying until someone runs cd-publish.
func DeployPending(s model.RepoSnapshot) []model.Finding {
	issues := labelled(s, DeployPendingLabel)
	if len(issues) == 0 {
		return nil
	}
	return finding(s, "delivery.deploy_pending", "medium", "Releases waiting to be deployed",
		namedIssues(issues)+". Each issue names the tag and why it was held. Run cd-publish "+
			"from the Actions tab with that tag; the issue closes itself once it deploys.",
		labelURL(s, DeployPendingLabel), oldestIssue(issues))
}

// redConclusions are the run conclusions that mean the workflow is broken. The
// others (cancelled, skipped, neutral, action_required, stale, unfinished) say nothing.
var redConclusions = map[string]bool{"failure": true, "timed_out": true, "startup_failure": true}

// issueOpeners are the jay-withers/workflows reusable workflows that open each
// label's issue: a caller of one is already reported while that issue is open.
var issueOpeners = map[string]*regexp.Regexp{
	DeployFailedLabel: regexp.MustCompile(`/\.github/workflows/(terraform-deploy|container-apps-deploy|container-apps-deploy-stages)\.ya?ml@`),
	BuildFailedLabel:  regexp.MustCompile(`/\.github/workflows/docker\.ya?ml@`),
}

func opensIssue(text, label string) bool {
	if !issueOpeners[label].MatchString(text) {
		return false
	}
	// docker.yml opens build-failed only when its caller asks it to.
	return label != BuildFailedLabel || strings.Contains(text, "failure-issue:")
}

// FailingOnMain: workflows whose latest finished run on the default branch
// failed, less those an open deploy-failed or build-failed issue already reports.
func FailingOnMain(s model.RepoSnapshot) []model.Finding {
	if s.RunsOnMain == nil {
		return nil
	}
	files := map[string]string{}
	for _, w := range s.Workflows {
		files[w.Name] = w.Text
	}
	var openLabels []string
	for _, label := range []string{DeployFailedLabel, BuildFailedLabel} {
		if len(labelled(s, label)) > 0 {
			openLabels = append(openLabels, label)
		}
	}
	// Runs are newest first: a workflow's first finished run is its latest result,
	// and its failures up to the next success are how long it has been red.
	type red struct {
		name   string
		since  *time.Time
		latest model.WorkflowRun
	}
	settled := map[string]bool{}
	failing := map[string]*red{}
	for _, run := range *s.RunsOnMain {
		if !strings.EqualFold(run.HeadRepo, s.FullName) || run.Event == "pull_request" || run.Event == "pull_request_target" {
			continue
		}
		path, _, _ := strings.Cut(run.Path, "@")
		name := run.Workflow
		if file, isFile := strings.CutPrefix(path, ".github/workflows/"); isFile {
			text, exists := files[file]
			if !exists || slices.ContainsFunc(openLabels, func(l string) bool { return opensIssue(text, l) }) {
				continue
			}
			name = file
		}
		if name == "" {
			name = path
		}
		finished := run.Conclusion == "success" || redConclusions[run.Conclusion]
		if settled[path] || !finished {
			continue
		}
		if run.Conclusion == "success" {
			settled[path] = true
			continue
		}
		if r := failing[path]; r != nil {
			r.since = run.CreatedAt
		} else {
			failing[path] = &red{name: name, since: run.CreatedAt, latest: run}
		}
	}
	if len(failing) == 0 {
		return nil
	}
	reds := slices.SortedFunc(maps.Values(failing), func(a, b *red) int { return strings.Compare(a.name, b.name) })
	parts := make([]string, len(reds))
	var oldest *int
	for i, r := range reds {
		parts[i] = r.name
		if age := model.AgeDays(r.since); age != nil {
			parts[i] += fmt.Sprintf(" (%dd)", *age)
			if oldest == nil || *age > *oldest {
				oldest = age
			}
		}
	}
	title := fmt.Sprintf("%d workflow(s) failing on %s", len(reds), s.DefaultBranch)
	link := s.URL + "/actions?query=" + url.QueryEscape("branch:"+s.DefaultBranch)
	if len(reds) == 1 {
		title = fmt.Sprintf("%s failing on %s", reds[0].name, s.DefaultBranch)
		link = reds[0].latest.URL
	}
	return finding(s, "delivery.failing_on_main", "medium", title,
		strings.Join(parts, ", ")+". The latest finished run on "+s.DefaultBranch+
			" failed, red for the days shown. No issue tracks these, so this digest is "+
			"the reminder: fix the cause on "+s.DefaultBranch+" and re-run.", link, oldest)
}
