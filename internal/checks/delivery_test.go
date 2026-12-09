package checks

import (
	"strings"
	"testing"

	"github.com/jay-withers/repo-agent/internal/model"
)

func run(workflow, conclusion string, age int) model.WorkflowRun {
	return model.WorkflowRun{Workflow: workflow, Path: ".github/workflows/" + workflow + ".yml", Event: "push", HeadRepo: "o/a",
		Conclusion: conclusion, CreatedAt: daysAgo(age), URL: "https://github.com/o/a/actions/runs/" + workflow + conclusion}
}

// withRuns gives the snapshot a workflow file for every run, so none reads as deleted.
func withRuns(runs ...model.WorkflowRun) model.RepoSnapshot {
	s := snap()
	s.Workflows = nil
	seen := map[string]bool{}
	for _, r := range runs {
		name := strings.TrimPrefix(r.Path, ".github/workflows/")
		if !seen[name] && name != r.Path {
			seen[name] = true
			s.Workflows = append(s.Workflows, model.Workflow{Name: name, Text: "on: push\n"})
		}
	}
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
	if !strings.Contains(f.Detail, "ci-go.yml (3d)") || !strings.Contains(f.Detail, "ci-pre-commit.yml (4d)") || strings.Contains(f.Detail, "cd-tag") {
		t.Errorf("detail %q", f.Detail)
	}
	if f.AgeDays == nil || *f.AgeDays != 4 || f.EvidenceURL != "https://github.com/o/a/actions?query=branch%3Amain" {
		t.Errorf("age %v url %s", f.AgeDays, f.EvidenceURL)
	}
}

func TestFailingOnMainLinksTheRunWhenOneWorkflowFails(t *testing.T) {
	frozenClock(t)
	got := FailingOnMain(withRuns(run("ci-go", "failure", 2)))
	if len(got) != 1 || got[0].EvidenceURL != "https://github.com/o/a/actions/runs/ci-gofailure" || !strings.Contains(got[0].Title, "ci-go.yml") {
		t.Errorf("got %v", got)
	}
}

func TestFailingOnMainEscapesTheBranchInTheActionsLink(t *testing.T) {
	frozenClock(t)
	s := withRuns(run("a", "failure", 1), run("b", "failure", 1))
	s.DefaultBranch = "release/1.x&y"
	if got := FailingOnMain(s); len(got) != 1 || got[0].EvidenceURL != "https://github.com/o/a/actions?query=branch%3Arelease%2F1.x%26y" {
		t.Errorf("got %v", got)
	}
}

func TestFailingOnMainCountsTimeoutsAndStartupFailuresAsRed(t *testing.T) {
	frozenClock(t)
	got := FailingOnMain(withRuns(run("a", "timed_out", 1), run("b", "startup_failure", 1), run("c", "failure", 1)))
	if len(got) != 1 || !strings.Contains(got[0].Title, "3 workflow(s)") {
		t.Errorf("got %v", got)
	}
}

func TestFailingOnMainLooksPastRunsThatDidNotFinish(t *testing.T) {
	frozenClock(t)
	var runs []model.WorkflowRun
	for _, c := range []string{"cancelled", "", "skipped", "neutral", "action_required", "stale"} {
		runs = append(runs, run("ci-go", c, 0))
	}
	if got := FailingOnMain(withRuns(append(runs, run("ci-go", "failure", 1))...)); len(got) != 1 {
		t.Errorf("a failure behind unfinished runs is still the latest result: %v", got)
	}
	if got := FailingOnMain(withRuns(append(runs, run("ci-go", "success", 1), run("ci-go", "failure", 2))...)); len(got) != 0 {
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

func TestFailingOnMainKeysWorkflowsByPath(t *testing.T) {
	frozenClock(t)
	a, b := run("x", "failure", 1), run("y", "success", 0)
	a.Workflow, b.Workflow = "CI", "CI"
	if got := FailingOnMain(withRuns(a, b)); len(got) != 1 || !strings.Contains(got[0].Title, "x.yml") {
		t.Errorf("two files sharing a display name are two workflows: %v", got)
	}
}

func TestFailingOnMainIgnoresDeletedWorkflowsButKeepsDynamicOnes(t *testing.T) {
	frozenClock(t)
	s := withRuns(run("ci-go", "success", 0))
	gone := run("old", "failure", 1)
	codeql := model.WorkflowRun{Workflow: "CodeQL", Path: "dynamic/github-code-scanning/codeql", Event: "dynamic",
		HeadRepo: "o/a", Conclusion: "failure", CreatedAt: daysAgo(1), URL: "u"}
	*s.RunsOnMain = append(*s.RunsOnMain, gone, codeql)
	got := FailingOnMain(s)
	if len(got) != 1 || !strings.Contains(got[0].Title, "CodeQL") || strings.Contains(got[0].Detail, "old") {
		t.Errorf("got %v", got)
	}
}

func TestFailingOnMainIgnoresForkAndPullRequestRuns(t *testing.T) {
	frozenClock(t)
	fork := run("ci-go", "failure", 1)
	fork.HeadRepo = "stranger/a"
	pr := run("ci-go", "failure", 1)
	pr.Event = "pull_request"
	target := run("ci-go", "failure", 1)
	target.Event = "pull_request_target"
	upper := run("ci-go", "success", 2)
	upper.HeadRepo = "O/A"
	if got := FailingOnMain(withRuns(fork, pr, target, upper)); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestFailingOnMainDefersToTheWorkflowsThatOpenedAnIssue(t *testing.T) {
	frozenClock(t)
	s := withRuns(run("cd-publish", "failure", 1), run("cd-terraform", "failure", 1),
		run("ci-container-build", "failure", 1), run("ci-go", "failure", 1))
	for i, w := range s.Workflows {
		switch w.Name {
		case "cd-publish.yml":
			s.Workflows[i].Text = "jobs:\n  deploy:\n    uses: jay-withers/workflows/.github/workflows/container-apps-deploy.yml@" + sha + " # v1.0.0\n"
		case "cd-terraform.yml":
			s.Workflows[i].Text = "jobs:\n  terraform:\n    uses: jay-withers/workflows/.github/workflows/terraform-deploy.yml@" + sha + " # v1.0.0\n"
		case "ci-container-build.yml":
			s.Workflows[i].Text = "jobs:\n  build:\n    uses: jay-withers/workflows/.github/workflows/docker.yml@" + sha + " # v1.0.0\n" +
				"    with:\n      failure-issue: ${{ github.event_name != 'pull_request' }}\n"
		}
	}
	issue := func(label string) *[]model.Issue {
		return &[]model.Issue{{Number: 3, Title: "x", Labels: []string{label}}}
	}

	s.OpenIssues = issue(DeployFailedLabel)
	got := FailingOnMain(s)
	if len(got) != 1 || !strings.Contains(got[0].Title, "2 workflow(s)") || strings.Contains(got[0].Detail, "cd-") ||
		!strings.Contains(got[0].Detail, "ci-container-build.yml") {
		t.Errorf("deploy-failed hides only the deploying workflows: %v", got)
	}

	s.OpenIssues = issue(BuildFailedLabel)
	got = FailingOnMain(s)
	if len(got) != 1 || !strings.Contains(got[0].Title, "3 workflow(s)") || strings.Contains(got[0].Detail, "ci-container-build") {
		t.Errorf("build-failed hides only the image build: %v", got)
	}

	s.OpenIssues = issue(TerraformPendingLabel)
	if got := FailingOnMain(s); len(got) != 1 || !strings.Contains(got[0].Title, "4 workflow(s)") {
		t.Errorf("an unrelated issue hides nothing: %v", got)
	}
}
