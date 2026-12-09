package checks

import (
	"strings"
	"testing"

	"github.com/jay-withers/repo-agent/internal/model"
)

func run(workflow, conclusion string, age int) model.WorkflowRun {
	return model.WorkflowRun{Workflow: workflow, Conclusion: conclusion, CreatedAt: daysAgo(age),
		URL: "https://github.com/o/a/actions/runs/" + workflow + conclusion}
}

func withRuns(runs ...model.WorkflowRun) model.RepoSnapshot {
	s := snap()
	s.RunsOnMain = &runs
	return s
}

func TestFailingOnMainNamesEachWorkflowWhoseLatestRunFailed(t *testing.T) {
	frozenClock(t)
	s := withRuns(
		run("ci-go", "failure", 1),
		run("cd-tag", "success", 1),
		run("ci-go", "failure", 3),
		run("ci-go", "success", 6),
		run("cd-tag", "failure", 2),
		run("ci-pre-commit", "failure", 4),
	)
	got := FailingOnMain(s)
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	f := got[0]
	if f.Check != "delivery.failing_on_main" || f.Severity != "medium" || !strings.Contains(f.Title, "2 workflow(s)") {
		t.Errorf("finding %+v", f)
	}
	if !strings.Contains(f.Detail, "ci-go (3d)") || !strings.Contains(f.Detail, "ci-pre-commit (4d)") || strings.Contains(f.Detail, "cd-tag") {
		t.Errorf("detail %q", f.Detail)
	}
	if f.AgeDays == nil || *f.AgeDays != 4 || f.EvidenceURL != "https://github.com/o/a/actions?query=branch%3Amain" {
		t.Errorf("age %v url %s", f.AgeDays, f.EvidenceURL)
	}
}

func TestFailingOnMainLinksTheRunWhenOneWorkflowFails(t *testing.T) {
	frozenClock(t)
	got := FailingOnMain(withRuns(run("ci-go", "failure", 2)))
	if len(got) != 1 || got[0].EvidenceURL != "https://github.com/o/a/actions/runs/ci-gofailure" || !strings.Contains(got[0].Title, "ci-go") {
		t.Errorf("got %v", got)
	}
}

func TestFailingOnMainLooksPastCancelledSkippedAndRunningRuns(t *testing.T) {
	frozenClock(t)
	s := withRuns(run("ci-go", "cancelled", 0), run("ci-go", "", 0), run("ci-go", "skipped", 0), run("ci-go", "failure", 1))
	if got := FailingOnMain(s); len(got) != 1 {
		t.Errorf("a failure behind cancelled runs is still the latest result: %v", got)
	}
	s = withRuns(run("ci-go", "cancelled", 0), run("ci-go", "success", 1), run("ci-go", "failure", 2))
	if got := FailingOnMain(s); len(got) != 0 {
		t.Errorf("fixed since: %v", got)
	}
}

func TestFailingOnMainIsSilentWhenItCannotTellOrNothingFails(t *testing.T) {
	frozenClock(t)
	if got := FailingOnMain(snap()); len(got) != 0 {
		t.Errorf("nil runs: %v", got)
	}
	if got := FailingOnMain(withRuns()); len(got) != 0 {
		t.Errorf("no runs: %v", got)
	}
	if got := FailingOnMain(withRuns(run("ci-go", "success", 0))); len(got) != 0 {
		t.Errorf("green: %v", got)
	}
}

func TestFailingOnMainDefersToAnOpenDeployOrBuildFailedIssue(t *testing.T) {
	frozenClock(t)
	for _, label := range []string{DeployFailedLabel, BuildFailedLabel} {
		s := withRuns(run("cd-publish", "failure", 1))
		s.OpenIssues = &[]model.Issue{{Number: 3, Title: "x", Labels: []string{label}}}
		if got := FailingOnMain(s); len(got) != 0 {
			t.Errorf("%s already reports it: %v", label, got)
		}
	}
	s := withRuns(run("ci-go", "failure", 1))
	s.OpenIssues = &[]model.Issue{{Number: 3, Title: "x", Labels: []string{TerraformPendingLabel}}}
	if got := FailingOnMain(s); len(got) != 1 {
		t.Errorf("an unrelated issue suppresses nothing: %v", got)
	}
}
