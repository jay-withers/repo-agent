package checks

import (
	"strings"
	"testing"

	"github.com/jay-withers/repo-agent/internal/model"
)

const sha = "0123456789abcdef0123456789abcdef01234567"

func pinned(latest string, pins ...string) model.RepoSnapshot {
	s := snap()
	s.Workflows = nil
	for i, pin := range pins {
		s.Workflows = append(s.Workflows, model.Workflow{Name: []string{"ci.yml", "cd.yml", "tag.yml"}[i],
			Text: "jobs:\n  a:\n    uses: jay-withers/workflows/.github/workflows/go.yml@" + sha + " # " + pin + "\n"})
	}
	s.SharedWorkflows = &model.SharedWorkflows{Repo: "jay-withers/workflows", Latest: latest}
	return s
}

func TestOutdatedSharedWorkflowsReportsTheOldestPin(t *testing.T) {
	got := OutdatedSharedWorkflows(pinned("v1.35.0", "v1.35.0", "v1.32.4", "v1.34.0"))
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	f := got[0]
	if f.Check != "workflows.outdated_shared_workflows" || f.Severity != "low" ||
		!strings.Contains(f.Title, "v1.32.4") || !strings.Contains(f.Title, "v1.35.0") || !strings.Contains(f.Detail, "cd.yml") {
		t.Errorf("finding %+v", f)
	}
}

func TestOutdatedSharedWorkflowsGrading(t *testing.T) {
	cases := []struct {
		latest, pin, severity string
	}{
		{"v1.35.2", "v1.35.0", ""},
		{"v1.35.0", "v1.34.9", "low"},
		{"v2.0.0", "v1.35.0", "medium"},
		{"v1.35.0", "v1.36.0", ""},
		{"1.35.0", "v1.30.0", "low"},
	}
	for _, c := range cases {
		got := OutdatedSharedWorkflows(pinned(c.latest, c.pin))
		severity := ""
		if len(got) == 1 {
			severity = got[0].Severity
		}
		if severity != c.severity {
			t.Errorf("%s against latest %s: %q, want %q", c.pin, c.latest, severity, c.severity)
		}
	}
}

func TestOutdatedSharedWorkflowsIsSilentWhenItCannotTell(t *testing.T) {
	s := pinned("v1.35.0", "v1.0.0")
	s.SharedWorkflows = nil
	if got := OutdatedSharedWorkflows(s); len(got) != 0 {
		t.Errorf("latest unknown: %v", got)
	}
	if got := OutdatedSharedWorkflows(pinned("not-semver", "v1.0.0")); len(got) != 0 {
		t.Errorf("latest unparseable: %v", got)
	}
	if got := OutdatedSharedWorkflows(pinned("v1.35.0")); len(got) != 0 {
		t.Errorf("no pins: %v", got)
	}
	unversioned := pinned("v1.35.0", "v1")
	unversioned.Workflows = append(unversioned.Workflows, model.Workflow{Name: "x.yml",
		Text: "jobs:\n  a:\n    uses: jay-withers/workflows/.github/workflows/go.yml@v1.0.0\n"})
	if got := OutdatedSharedWorkflows(unversioned); len(got) != 0 {
		t.Errorf("no SHA pin with a version comment: %v", got)
	}
}

func TestOutdatedSharedWorkflowsSkipsTheSharedRepositoryItself(t *testing.T) {
	s := pinned("v1.35.0", "v1.0.0")
	s.FullName = "Jay-Withers/Workflows"
	if got := OutdatedSharedWorkflows(s); len(got) != 0 {
		t.Errorf("self: %v", got)
	}
}

func TestOutdatedSharedWorkflowsIgnoresOtherRepositoriesPins(t *testing.T) {
	s := pinned("v1.35.0")
	s.Workflows = []model.Workflow{{Name: "ci.yml",
		Text: "jobs:\n  a:\n    uses: someone/workflows/.github/workflows/go.yml@" + sha + " # v0.1.0\n" +
			"    steps:\n      - uses: jay-withers/workflows-extra/x@" + sha + " # v0.1.0\n"}}
	if got := OutdatedSharedWorkflows(s); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}
