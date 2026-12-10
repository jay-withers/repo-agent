package github

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jay-withers/repo-agent/internal/checks"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
)

func TestRepoSnapshotFromREST(t *testing.T) {
	s := RepoSnapshot(map[string]any{
		"name": "a", "full_name": "o/a", "description": nil, "archived": true,
		"pushed_at": "2026-01-01T00:00:00Z", "created_at": "not a date", "topics": []any{"x", 1},
		"license": nil, "html_url": "u", "private": true,
	})
	if s.Description != nil || !s.Archived || s.PushedAt == nil || s.CreatedAt != nil || len(s.Topics) != 1 ||
		s.HasLicense || !s.Private || s.DefaultBranch != "main" {
		t.Errorf("got %+v", s)
	}
	if !RepoSnapshot(map[string]any{"license": map[string]any{}}).HasLicense {
		t.Error("a licence object is a licence")
	}
}

func TestTimestampForms(t *testing.T) {
	for _, s := range []string{"2026-01-02T03:04:05Z", "2026-01-02T03:04:05.123+01:00", "2026-01-02T03:04:05", "2026-01-02"} {
		if Timestamp(s) == nil {
			t.Errorf("%s did not parse", s)
		}
	}
	if Timestamp(5) != nil || Timestamp("x") != nil {
		t.Error("junk is nil")
	}
}

func TestPullRequestWithADeletedAuthor(t *testing.T) {
	pr := PullRequest(map[string]any{"number": 3, "author": nil, "isDraft": true, "mergeStateStatus": nil})
	if pr.Author != "unknown" || !pr.Draft || pr.MergeState != "" || pr.Number != 3 {
		t.Errorf("got %+v", pr)
	}
}

func TestParseAlertsAndIssuesKeepNilAsNil(t *testing.T) {
	if ParseAlerts(nil) != nil || ParseIssues(nil) != nil {
		t.Error("nil is could-not-tell")
	}
	alerts := ParseAlerts([]any{"junk", map[string]any{"rule": map[string]any{"name": "n", "severity": "Warning"}}, map[string]any{}})
	if len(*alerts) != 2 || (*alerts)[0].Rule != "n" || (*alerts)[0].Severity != "warning" || (*alerts)[1].Rule != "unknown" {
		t.Errorf("got %+v", *alerts)
	}
	issues := ParseIssues([]any{"junk", map[string]any{"pull_request": map[string]any{}}, map[string]any{
		"number": 1, "labels": []any{map[string]any{"name": "x"}, map[string]any{"name": ""}, "y"},
	}})
	if len(*issues) != 1 || len((*issues)[0].Labels) != 1 {
		t.Errorf("got %+v", *issues)
	}
}

func TestMergeDetailWithNothingLeavesTheSnapshot(t *testing.T) {
	s := RepoSnapshot(map[string]any{"name": "a"})
	if got := MergeDetail(s, nil); got.Branches != nil || got.RenovatePREver != nil {
		t.Errorf("got %+v", got)
	}
}

func TestMergeDetail(t *testing.T) {
	long := strings.Repeat("é", MaxFileChars+5)
	detail := map[string]any{
		"renovate1":   map[string]any{"text": "{}"},
		"renovate3":   map[string]any{"text": "second"},
		"readme":      map[string]any{"text": long},
		"tflock":      map[string]any{"text": ""},
		"tflock_root": map[string]any{"text": long},
		"workflows": map[string]any{"entries": []any{
			map[string]any{"name": "a.yml", "object": map[string]any{"text": long}},
			map[string]any{"name": "b.yaml", "object": nil},
			map[string]any{"name": "dir"},
		}},
		"pullRequests":       map[string]any{"totalCount": 31, "nodes": []any{map[string]any{"author": map[string]any{"login": "someone"}}}},
		"closedPullRequests": map[string]any{"totalCount": 31, "nodes": []any{map[string]any{"author": map[string]any{"login": "someone"}}}},
		"branches":           map[string]any{"nodes": []any{map[string]any{"name": "b", "associatedPullRequests": map[string]any{"totalCount": 2}}}},
		"releases":           map[string]any{"nodes": []any{map[string]any{"tagName": "v1", "publishedAt": "2026-01-01T00:00:00Z"}}},
	}
	s := MergeDetail(RepoSnapshot(map[string]any{"name": "a"}), detail)
	if *s.RenovateConfigPath != "renovate.json5" || *s.RenovateConfig != "{}" {
		t.Errorf("first config in Renovate's order: %v", *s.RenovateConfigPath)
	}
	if !s.HasReadme || !strings.HasSuffix(*s.Readme, "\n… [truncated]") || len([]rune(*s.Readme)) != MaxFileChars+len([]rune("\n… [truncated]")) {
		t.Error("the README is capped by characters")
	}
	if len(s.Workflows) != 2 || s.Workflows[0].Text != long || s.Workflows[1].Text != "" {
		t.Error("workflows are read whole, non-workflow entries dropped")
	}
	if *s.TerraformLock != long {
		t.Error("an empty terraform/ lock falls back to the root, uncapped")
	}
	if *s.OpenPRTotal != 31 || s.RenovatePREver != nil {
		t.Error("a full history page with no Renovate PR cannot answer")
	}
	if len(*s.Branches) != 1 || !(*s.Branches)[0].HasOpenPR || s.BranchTotal != nil {
		t.Errorf("branches %+v", *s.Branches)
	}
	if *s.LastRelease != "v1" || s.LastReleaseAt == nil {
		t.Error("release")
	}
}

func TestRenovatePREver(t *testing.T) {
	closed := func(total int, logins ...string) map[string]any {
		var nodes []any
		for _, l := range logins {
			nodes = append(nodes, map[string]any{"author": map[string]any{"login": l}})
		}
		return map[string]any{"closedPullRequests": map[string]any{"totalCount": total, "nodes": nodes}}
	}
	if v := renovatePREver(closed(2, "someone", "renovate[bot]"), nil); v == nil || !*v {
		t.Error("a closed Renovate PR is proof")
	}
	if v := renovatePREver(closed(1, "someone"), nil); v == nil || *v {
		t.Error("a complete page with none is False")
	}
	if v := renovatePREver(map[string]any{}, nil); v != nil {
		t.Error("no history is unknown")
	}
}

func TestParseIssuesKeepsTheBodyOnlyForRenovatesDashboard(t *testing.T) {
	issues := *ParseIssues([]any{
		map[string]any{"number": 1, "title": "Dependency Dashboard", "body": "## Errored", "user": map[string]any{"login": "renovate[bot]"}},
		map[string]any{"number": 2, "title": "Dependency Dashboard", "body": "copied", "user": map[string]any{"login": "jay"}},
		map[string]any{"number": 3, "title": "Action Required: Fix Renovate Configuration", "body": "secret-ish", "user": map[string]any{"login": "renovate[bot]"}},
		map[string]any{"number": 4, "title": "bug", "body": "text", "user": nil},
	})
	if issues[0].Body != "## Errored" || issues[0].Author != "renovate[bot]" {
		t.Errorf("the dashboard keeps its body: %+v", issues[0])
	}
	for _, i := range issues[1:] {
		if i.Body != "" {
			t.Errorf("#%d kept its body", i.Number)
		}
	}
	if issues[1].Author != "jay" || issues[3].Author != "" {
		t.Errorf("authors: %+v", issues)
	}
}

func TestMergeDetailReadsMergedPullRequests(t *testing.T) {
	s := RepoSnapshot(map[string]any{"name": "a"})
	if got := MergeDetail(s, map[string]any{"nameWithOwner": "o/a"}); got.MergedPRs != nil {
		t.Error("absent is could-not-tell")
	}
	got := MergeDetail(s, map[string]any{"mergedPullRequests": map[string]any{"nodes": []any{
		map[string]any{"author": map[string]any{"login": "renovate"}, "mergedAt": "2026-11-01T00:00:00Z"},
		map[string]any{"author": nil, "mergedAt": nil},
	}}})
	if got.MergedPRs == nil || len(*got.MergedPRs) != 2 || !(*got.MergedPRs)[0].IsRenovate() ||
		(*got.MergedPRs)[0].MergedAt == nil || (*got.MergedPRs)[1].MergedAt != nil {
		t.Errorf("got %+v", got.MergedPRs)
	}
	empty := MergeDetail(s, map[string]any{"mergedPullRequests": map[string]any{"nodes": []any{}}})
	if empty.MergedPRs == nil || len(*empty.MergedPRs) != 0 {
		t.Error("an empty page is a claim")
	}
}

func TestDetailQueryAsksForRecentMergedPullRequests(t *testing.T) {
	query, _ := DetailQuery([]string{"o/a"})
	if !strings.Contains(query, "mergedPullRequests: pullRequests(") || !strings.Contains(query, "mergedAt") ||
		!strings.Contains(query, fmt.Sprintf("states: MERGED, first: %d,", checks.MergedPRPage)) {
		t.Error(query)
	}
}

func TestParseFreezeRulesKeepsOnlyDisabledFreezeRules(t *testing.T) {
	text := `{
  "packageRules": [
    {"description": "Freeze for the breach: hashicorp", "matchPackageNames": ["hashicorp/**", "registry.terraform.io/hashicorp/**"], "enabled": false},
    {"description": "Freeze for the breach: mise", "matchManagers": ["mise"], "matchDepNames": ["terraform"], "enabled": false},
    {"description": "Freeze lock files", "matchManagers": ["terraform"], "matchUpdateTypes": ["lockFileMaintenance"], "enabled": false},
    {"description": "SHA pins belong to the regex manager", "matchManagers": ["terraform"], "enabled": false},
    {"description": "Freeze but still enabled", "matchPackageNames": ["x"], "automerge": false},
    {"matchPackageNames": ["y"], "enabled": false},
    {"description": "Freeze the providers", "matchDatasources": ["terraform-provider"], "enabled": false},
    {"description": "Freeze everything", "enabled": false}
  ]
}`
	got := ParseFreezeRules(text)
	var what []string
	for _, r := range got {
		what = append(what, r.What)
	}
	want := []string{"hashicorp/**, registry.terraform.io/hashicorp/**", "terraform (mise)", "lockFileMaintenance (terraform)", "terraform-provider", "every package"}
	if strings.Join(what, "|") != strings.Join(want, "|") || got[0].Why != "Freeze for the breach: hashicorp" {
		t.Errorf("got %+v", got)
	}
	long := strings.Repeat("word ", 60)
	cut := ParseFreezeRules(`{"packageRules": [
	  {"description": "Freeze for the breach. Lift once rotated.", "enabled": false},
	  {"description": "Freeze ` + long + `", "enabled": false}]}`)
	if cut[0].Why != "Freeze for the breach." || pyfmt.Len(cut[1].Why) > FreezeWhyChars+1 || !strings.HasSuffix(cut[1].Why, "…") {
		t.Errorf("first sentence only, truncated: %+v", cut)
	}
	if ParseFreezeRules("not json") != nil || ParseFreezeRules(`{"packageRules": "x"}`) != nil {
		t.Error("junk is nothing")
	}
}

func TestParseRunsReadsTheFieldsTheCheckNeedsAndKeepsNilAsNil(t *testing.T) {
	if ParseRuns(nil) != nil {
		t.Error("unread is could-not-tell")
	}
	var page []any
	if err := json.Unmarshal([]byte(`[
		{"id": 1, "name": "ci-go", "head_branch": "main", "status": "completed", "conclusion": "failure",
		 "path": ".github/workflows/ci-go.yml", "event": "push", "head_repository": {"full_name": "o/a"},
		 "created_at": "2026-12-01T10:00:00Z", "html_url": "https://github.com/o/a/actions/runs/1"},
		{"id": 2, "name": "cd-tag", "status": "in_progress", "conclusion": null,
		 "created_at": "2026-11-30T10:00:00Z", "html_url": "https://github.com/o/a/actions/runs/2"},
		"not a run"
	]`), &page); err != nil {
		t.Fatal(err)
	}
	runs := ParseRuns(page)
	if runs == nil || len(*runs) != 2 {
		t.Fatalf("got %+v", runs)
	}
	first, second := (*runs)[0], (*runs)[1]
	if first.Workflow != "ci-go" || first.Path != ".github/workflows/ci-go.yml" || first.Event != "push" || first.HeadRepo != "o/a" ||
		second.Path != "" || second.HeadRepo != "" ||
		first.Conclusion != "failure" || first.CreatedAt == nil ||
		first.URL != "https://github.com/o/a/actions/runs/1" || second.Conclusion != "" {
		t.Errorf("got %+v", *runs)
	}
	if empty := ParseRuns([]any{}); empty == nil || len(*empty) != 0 {
		t.Error("an empty page is a claim")
	}
}

func TestMergeDetailKeepsTheNewestReleasesInOrder(t *testing.T) {
	s := MergeDetail(RepoSnapshot(map[string]any{"name": "a"}), map[string]any{
		"releases": map[string]any{"nodes": []any{
			map[string]any{"tagName": "v2", "publishedAt": "2026-12-02T00:00:00Z", "url": "https://github.com/o/a/releases/tag/v2"},
			map[string]any{"tagName": "v1", "publishedAt": nil, "url": "https://github.com/o/a/releases/tag/v1", "isDraft": true, "isPrerelease": true},
		}},
	})
	if len(s.Releases) != 2 || s.Releases[0].Tag != "v2" || s.Releases[0].PublishedAt == nil ||
		s.Releases[0].URL != "https://github.com/o/a/releases/tag/v2" || s.Releases[1].PublishedAt != nil ||
		s.Releases[0].Draft || s.Releases[0].Prerelease || !s.Releases[1].Draft || !s.Releases[1].Prerelease {
		t.Errorf("got %+v", s.Releases)
	}
	if *s.LastRelease != "v2" {
		t.Error("the newest is still the last release")
	}
}

func TestDetailQueryAsksForTheNewestReleasesWithTheirURLAndKind(t *testing.T) {
	query, _ := DetailQuery([]string{"o/a"})
	if !strings.Contains(query, fmt.Sprintf("releases(first: %d, orderBy: {field: CREATED_AT, direction: DESC})", ReleasePage)) ||
		ReleasePage != 10 || !strings.Contains(query, "nodes { tagName publishedAt url isDraft isPrerelease }") {
		t.Error(query)
	}
}

func TestMergeDetailReadsTheStandardFilesWhole(t *testing.T) {
	long := strings.Repeat("x", MaxFileChars+5)
	blob := func(text string) map[string]any { return map[string]any{"text": text} }
	detail := map[string]any{
		"makefile":   blob(long),
		"precommit":  blob("repos: []\n"),
		"commitlint": nil,
		"terraform": map[string]any{"entries": []any{
			map[string]any{"name": "main.tf", "object": blob(long)},
			map[string]any{"name": "logo.png", "object": map[string]any{}},
			map[string]any{"name": "landingzones", "object": map[string]any{"entries": []any{
				map[string]any{"name": "main.tf", "object": blob("module {}")},
				map[string]any{"name": "modules", "object": map[string]any{"entries": []any{}}},
			}}},
		}},
	}
	s := MergeDetail(RepoSnapshot(map[string]any{"name": "a"}), detail)
	if *s.Makefile != long || *s.PreCommitConfig != "repos: []\n" || s.CommitlintConfig != nil {
		t.Error("standard files are read whole, and a missing one is nil")
	}
	want := []model.File{{Path: "terraform/main.tf", Text: long}, {Path: "terraform/landingzones/main.tf", Text: "module {}"}}
	if !slices.Equal(s.TerraformFiles, want) {
		t.Errorf("terraform files %v", s.TerraformFiles)
	}
	if got := MergeDetail(RepoSnapshot(map[string]any{"name": "a"}), map[string]any{"terraform": nil}); got.TerraformFiles != nil {
		t.Error("no terraform/ is no files")
	}
}

func TestDetailQueryReadsTheStandardFilesAndTerraformTwoLevelsDeep(t *testing.T) {
	query, _ := DetailQuery([]string{"o/a"})
	for _, want := range []string{
		`makefile: object(expression: "HEAD:Makefile")`,
		`precommit: object(expression: "HEAD:.pre-commit-config.yaml")`,
		`commitlint: object(expression: "HEAD:commitlint.config.js")`,
		`terraform: object(expression: "HEAD:terraform")`,
	} {
		if !strings.Contains(query, want) {
			t.Errorf("no %s", want)
		}
	}
	if strings.Count(query, "... on Tree") != 3 {
		t.Error("terraform/ and one level of subfolders, beside .github/workflows")
	}
}

func TestMergeDetailReadsRenovateJSONWhole(t *testing.T) {
	long := strings.Repeat("x", MaxFileChars+5)
	s := MergeDetail(RepoSnapshot(map[string]any{"name": "a"}), map[string]any{"renovate0": map[string]any{"text": long}})
	if s.RenovateJSON == nil || *s.RenovateJSON != long {
		t.Error("renovate.json is read whole for standard.drift")
	}
}

func TestMergeDetailSkipsTerraformFilesThatArentOurs(t *testing.T) {
	tree := func(entries ...any) map[string]any { return map[string]any{"entries": entries} }
	entry := func(name string, object any) map[string]any { return map[string]any{"name": name, "object": object} }
	blob := map[string]any{"text": "x"}
	s := MergeDetail(RepoSnapshot(map[string]any{"name": "a"}), map[string]any{"terraform": tree(
		entry(".terraform", tree(entry("main.tf", blob))),
		entry("node_modules", tree(entry("main.tf", blob))),
		entry(".venv", tree(entry("main.tf", blob))),
		entry(".git", tree(entry("main.tf", blob))),
		entry("main.tf", blob),
	)})
	if want := []model.File{{Path: "terraform/main.tf", Text: "x"}}; !slices.Equal(s.TerraformFiles, want) {
		t.Errorf("files %v", s.TerraformFiles)
	}
}
