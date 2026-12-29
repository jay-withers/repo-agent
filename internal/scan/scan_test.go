package scan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jay-withers/repo-agent/internal/digest"
	"github.com/jay-withers/repo-agent/internal/github"
	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
	"github.com/jay-withers/repo-agent/internal/state"
)

// TestASecretFailureFailsTheRunAndSavesNothing: when the recipient cannot be
// read, no email was attempted, so the findings must not be recorded as
// seen, and the job must fail rather than exit 0.
func TestASecretFailureFailsTheRunAndSavesNothing(t *testing.T) {
	fx := loadFixture(t, "full")
	store := setupScenario(t, fx)
	t.Setenv("SSM_PARAMETER_PREFIX", "/repo-agent/test")
	t.Setenv("DIGEST_EMAIL_TO", "")
	settings.Reset()
	restore := settings.ParameterGetter
	t.Cleanup(func() { settings.ParameterGetter = restore })
	settings.ParameterGetter = func(_ context.Context, path string) (string, bool, error) {
		return "", false, errors.New("403 reading " + path)
	}
	_, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, true)
	if err == nil {
		t.Error("the run must fail")
	}
	if store.saved != nil {
		t.Error("state was saved for a digest nobody was sent")
	}
}

func TestASaveThatFailsAfterTheEmailFailsTheRun(t *testing.T) {
	fx := loadFixture(t, "full")
	store := setupScenario(t, fx)
	store.writeErr = errors.New("AccessDeniedException")
	got := &captured{}
	_, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true)
	if err == nil || !strings.Contains(err.Error(), "AccessDeniedException") {
		t.Errorf("got %v", err)
	}
	if got.email == nil {
		t.Error("the email goes out before the state is saved")
	}
}

func TestAScanWithNoStoreConfiguredSucceeds(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	state.DefaultStore = func() (state.Store, error) { return nil, nil }
	got := &captured{}
	if _, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true); err != nil || got.email == nil {
		t.Errorf("got %v, email %v", err, got.email != nil)
	}
}

func TestAnEmailTheProviderRefusesFailsTheRunAndSavesNothing(t *testing.T) {
	fx := loadFixture(t, "full")
	store := setupScenario(t, fx)
	got := &captured{emailStatus: 422}
	if _, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true); err == nil || !strings.Contains(err.Error(), "422") {
		t.Errorf("got %v", err)
	}
	if got.email == nil || store.saved != nil {
		t.Error("findings were recorded as seen in a digest nobody received")
	}
}

func TestAScanWithNoRecipientConfiguredSucceedsAndSavesNothing(t *testing.T) {
	fx := loadFixture(t, "full")
	fx.EmailTo = nil
	store := setupScenario(t, fx)
	got := &captured{}
	if _, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true); err != nil || got.email != nil || store.saved != nil {
		t.Errorf("got %v, email %v, state %s", err, got.email, store.saved)
	}
}

func TestStateThatCannotBeReadStopsTheScanBeforeTheEmail(t *testing.T) {
	for name, breakIt := range map[string]func(*memStore){
		"read error": func(m *memStore) { m.readErr = errors.New("AccessDeniedException") },
		"unreadable": func(m *memStore) { m.prior = []byte("{") },
	} {
		t.Run(name, func(t *testing.T) {
			fx := loadFixture(t, "full")
			store := setupScenario(t, fx)
			breakIt(store)
			got := &captured{}
			client := &http.Client{Transport: transport{t: t, fx: fx, got: got}}
			if _, err := Run(client, true); err == nil || got.email != nil || store.saved != nil {
				t.Errorf("scan: %v, email sent %v, state %s", err, got.email != nil, store.saved)
			}
			result, err := Run(client, false)
			if err != nil || len(result.Findings) == 0 {
				t.Fatalf("render: %v, %d findings", err, len(result.Findings))
			}
			for _, f := range result.Findings {
				if !f.IsNew {
					t.Errorf("render: %s is not new", f.Title)
				}
			}
		})
	}
}

const presetRepo = `{"name": "renovate", "full_name": "jay-withers/renovate", "default_branch": "main",
	"archived": false, "created_at": "2025-10-25T18:00:00Z", "topics": [],
	"html_url": "https://github.com/jay-withers/renovate"}`

func freezeFindings(result model.ScanResult) []model.Finding {
	var out []model.Finding
	for _, f := range result.Findings {
		if f.Check == "renovate.freeze_in_place" {
			out = append(out, f)
		}
	}
	return out
}

func TestTheFreezeIsReportedOnceOnThePresetRepository(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Repos = append(fx.Repos, json.RawMessage(presetRepo))
	fx.Freeze = model.Ptr(`{"packageRules": [{"description": "Freeze for the breach", "matchPackageNames": ["hashicorp/**"], "enabled": false}]}`)
	got := &captured{}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, false)
	if err != nil {
		t.Fatal(err)
	}
	found := freezeFindings(result)
	if len(found) != 1 || found[0].Repo != "jay-withers/renovate" || !strings.Contains(found[0].Detail, "hashicorp/**") || got.freezeReads != 1 {
		t.Errorf("got %+v after %d read(s)", found, got.freezeReads)
	}
}

func TestAnUnreadableFreezeIsSilentAndTheScanGoesOn(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Repos = append(fx.Repos, json.RawMessage(presetRepo))
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, false)
	if err != nil || len(freezeFindings(result)) != 0 || len(result.Findings) == 0 {
		t.Errorf("err %v, findings %d", err, len(result.Findings))
	}
}

func TestTheFreezeIsNotReadWhenThePresetIsNotScanned(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Freeze = model.Ptr(`{"packageRules": [{"description": "Freeze", "enabled": false}]}`)
	got := &captured{}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, false)
	if err != nil || len(freezeFindings(result)) != 0 || got.freezeReads != 0 {
		t.Errorf("err %v, %d read(s)", err, got.freezeReads)
	}
}

const workflowsRepo = `{"name": "workflows", "full_name": "jay-withers/workflows", "default_branch": "main",
	"archived": false, "created_at": "2025-10-25T18:00:00Z", "topics": [], "description": "w",
	"html_url": "https://github.com/jay-withers/workflows"}`

// editDetail rewrites one repository's canned detail reply.
func editDetail(t *testing.T, fx *fixture, name string, edit func(map[string]any)) {
	t.Helper()
	detail := map[string]any{}
	if raw, ok := fx.Details[name]; ok {
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
	}
	edit(detail)
	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatal(err)
	}
	fx.Details[name] = raw
}

func findingsOf(result model.ScanResult, check string) []model.Finding {
	var out []model.Finding
	for _, f := range result.Findings {
		if f.Check == check {
			out = append(out, f)
		}
	}
	return out
}

func TestTheSharedWorkflowsLatestReleaseReachesEveryRepository(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Repos = append(fx.Repos, json.RawMessage(workflowsRepo))
	editDetail(t, &fx, "jay-withers/workflows", func(d map[string]any) {
		d["nameWithOwner"] = "jay-withers/workflows"
		d["releases"] = map[string]any{"nodes": []any{map[string]any{"tagName": "v1.35.0", "publishedAt": "2026-11-01T00:00:00Z"}}}
	})
	editDetail(t, &fx, "jay-withers/delta", func(d map[string]any) {
		d["workflows"] = map[string]any{"entries": []any{map[string]any{"name": "ci.yml", "object": map[string]any{"text": "on: push\npermissions: {}\njobs:\n  test:\n" +
			"    uses: jay-withers/workflows/.github/workflows/go.yml@0123456789abcdef0123456789abcdef01234567 # v1.30.0\n"}}}}
	})
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range result.Repos {
		if r.SharedWorkflows == nil || r.SharedWorkflows.Latest != "v1.35.0" || r.SharedWorkflows.Repo != "jay-withers/workflows" {
			t.Errorf("%s: %+v", r.FullName, r.SharedWorkflows)
		}
	}
	found := findingsOf(result, "workflows.outdated_shared_workflows")
	if len(found) != 1 || found[0].Repo != "jay-withers/delta" {
		t.Errorf("got %+v", found)
	}
}

func TestWithoutTheSharedWorkflowsRepositoryNothingIsAttached(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range result.Repos {
		if r.SharedWorkflows != nil {
			t.Errorf("%s: %+v", r.FullName, r.SharedWorkflows)
		}
	}
}

func TestRunsOnTheDefaultBranchReachTheChecks(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Permissions["actions"] = "read"
	fx.Runs = map[string]json.RawMessage{"jay-withers/delta": json.RawMessage(`{"total_count": 1, "workflow_runs": [
		{"name": "ci", "path": ".github/workflows/ci.yml", "event": "push", "head_repository": {"full_name": "jay-withers/delta"},
		 "conclusion": "failure", "created_at": "2026-11-27T18:00:00Z",
		 "html_url": "https://github.com/jay-withers/delta/actions/runs/9"}]}`)}
	got := &captured{}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, false)
	if err != nil {
		t.Fatal(err)
	}
	found := findingsOf(result, "delivery.failing_on_main")
	if len(found) != 1 || found[0].Repo != "jay-withers/delta" || *found[0].AgeDays != 2 {
		t.Errorf("got %+v", found)
	}
	if len(got.runsBranches) == 0 || slices.ContainsFunc(got.runsBranches, func(b string) bool { return b != "main" }) {
		t.Errorf("branches asked: %v", got.runsBranches)
	}
}

func TestReleasesShippedThisWeekAreListedButNeverSentOrSaved(t *testing.T) {
	fx := loadFixture(t, "full")
	store := setupScenario(t, fx)
	url := "https://github.com/jay-withers/delta/releases/tag/v0.4.0"
	editDetail(t, &fx, "jay-withers/delta", func(d map[string]any) {
		d["releases"] = map[string]any{"nodes": []any{
			map[string]any{"tagName": "v0.4.0", "publishedAt": "2026-11-27T18:00:00Z", "url": url},
			map[string]any{"tagName": "v0.3.0", "publishedAt": "2026-11-01T18:00:00Z", "url": "old"},
		}}
	})
	got := &captured{}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Shipped) != 1 || result.Shipped[0].Repo != "jay-withers/delta" ||
		len(result.Shipped[0].Releases) != 1 || result.Shipped[0].Releases[0].URL != url {
		t.Errorf("shipped %+v", result.Shipped)
	}
	if asked.prompt == "" || strings.Contains(asked.prompt, url) || strings.Contains(string(store.saved), url) {
		t.Error("a shipped release reached the prompt or the state")
	}
}

func TestTheSharedWorkflowsLatestIsTheHighestStableVersion(t *testing.T) {
	repos := []model.RepoSnapshot{{FullName: "o/a"}, {FullName: "jay-withers/workflows", Releases: []model.Release{
		{Tag: "v2.0.0-rc.1", Prerelease: true},
		{Tag: "v3.0.0", Draft: true},
		{Tag: "v1.35.1"},
		{Tag: "nightly"},
		{Tag: "v1.40.0"},
		{Tag: "v1.9.0"},
	}}}
	attachSharedWorkflows(repos, "jay-withers/workflows")
	if repos[0].SharedWorkflows == nil || repos[0].SharedWorkflows.Latest != "v1.40.0" {
		t.Errorf("got %+v", repos[0].SharedWorkflows)
	}
	unreleased := []model.RepoSnapshot{{FullName: "jay-withers/workflows", Releases: []model.Release{{Tag: "v1.0.0", Prerelease: true}}}}
	if attachSharedWorkflows(unreleased, "jay-withers/workflows"); unreleased[0].SharedWorkflows != nil {
		t.Error("no stable release, nothing to compare with")
	}
}

func TestShippedThisWeekSkipsPrereleasesAndSaysWhenThePageIsFull(t *testing.T) {
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	recent := model.Ptr(now.Add(-time.Hour))
	page := func(last *time.Time) []model.Release {
		var out []model.Release
		for i := range github.ReleasePage {
			out = append(out, model.Release{Tag: fmt.Sprintf("v%d", i), PublishedAt: recent})
		}
		out[len(out)-1].PublishedAt = last
		return out
	}
	repos := []model.RepoSnapshot{
		{FullName: "o/a", Releases: []model.Release{{Tag: "rc", PublishedAt: recent, Prerelease: true}, {Tag: "draft", PublishedAt: recent, Draft: true}, {Tag: "v1", PublishedAt: recent}}},
		{FullName: "o/full", Releases: page(recent)},
		{FullName: "o/older", Releases: page(model.Ptr(now.Add(-30 * 24 * time.Hour)))},
	}
	got := shippedThisWeek(repos, now)
	if len(got) != 3 || len(got[0].Releases) != 1 || got[0].Releases[0].Tag != "v1" || got[0].More {
		t.Fatalf("got %+v", got)
	}
	if !got[1].More || len(got[1].Releases) != github.ReleasePage || got[2].More || len(got[2].Releases) != github.ReleasePage-1 {
		t.Errorf("full page %+v, older %+v", got[1], got[2])
	}
}

func TestShippedThisWeekIsTheSevenDaysBeforeTheRunByRepository(t *testing.T) {
	now := time.Date(2026, 12, 6, 18, 0, 0, 0, time.UTC)
	at := func(d time.Duration) *time.Time { return model.Ptr(now.Add(-d)) }
	day := 24 * time.Hour
	repos := []model.RepoSnapshot{
		{FullName: "o/b", Releases: []model.Release{{Tag: "b2", PublishedAt: at(time.Hour)}, {Tag: "b1", PublishedAt: at(7 * day)}, {Tag: "b0", PublishedAt: at(7*day + time.Second)}}},
		{FullName: "o/a", Releases: []model.Release{{Tag: "draft"}, {Tag: "a1", PublishedAt: at(3 * day)}}},
		{FullName: "o/c", Releases: []model.Release{{Tag: "c1", PublishedAt: at(30 * day)}}},
		{FullName: "o/d"},
	}
	got := shippedThisWeek(repos, now)
	if len(got) != 2 || got[0].Repo != "o/a" || got[1].Repo != "o/b" {
		t.Fatalf("got %+v", got)
	}
	if len(got[0].Releases) != 1 || got[0].Releases[0].Tag != "a1" ||
		len(got[1].Releases) != 2 || got[1].Releases[0].Tag != "b2" || got[1].Releases[1].Tag != "b1" {
		t.Errorf("got %+v", got)
	}
	if shippedThisWeek(repos[2:], now) != nil {
		t.Error("nothing shipped is nothing listed")
	}
}

const templateRepo = `{"name": "template-repo-base", "full_name": "jay-withers/template-repo-base", "default_branch": "main",
	"archived": false, "created_at": "2025-10-25T18:00:00Z", "topics": [], "description": "t",
	"html_url": "https://github.com/jay-withers/template-repo-base"}`

func TestStandardDriftIsSilentWhereTheFilesCouldNotBeRead(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Repos = append(fx.Repos, json.RawMessage(templateRepo))
	editDetail(t, &fx, "jay-withers/template-repo-base", func(d map[string]any) {
		d["commitlint"] = map[string]any{"text": "module.exports = { extends: ['@commitlint/config-conventional'] };\n"}
	})
	editDetail(t, &fx, "jay-withers/delta", func(d map[string]any) {
		d["makefile"], d["precommit"], d["commitlint"], d["terraform"] = nil, nil, nil, nil
	})
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range findingsOf(result, "standard.drift") {
		if f.Repo == "jay-withers/delta" {
			t.Errorf("got %+v", f)
		}
	}
}

func TestTheTemplatesCommitlintAndTheRepositorysFilesReachTheStandardCheck(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.Repos = append(fx.Repos, json.RawMessage(templateRepo))
	editDetail(t, &fx, "jay-withers/template-repo-base", func(d map[string]any) {
		d["commitlint"] = map[string]any{"text": "module.exports = { extends: ['@commitlint/config-conventional'] };\n"}
	})
	editDetail(t, &fx, "jay-withers/delta", func(d map[string]any) {
		d["commitlint"] = map[string]any{"text": "module.exports = { rules: {} };\n"}
		d["terraform"] = map[string]any{"entries": []any{map[string]any{"name": "landingzones", "object": map[string]any{"entries": []any{
			map[string]any{"name": "main.tf", "object": map[string]any{"text": "module \"n\" {\n  source = \"Azure/naming/azurerm\"\n}\n"}},
		}}}}}
	})
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	var found []model.Finding
	for _, f := range findingsOf(result, "standard.drift") {
		if f.Repo == "jay-withers/delta" {
			found = append(found, f)
		}
	}
	if len(found) != 1 ||
		!strings.Contains(found[0].Detail, "commitlint: commitlint.config.js isn't template-repo-base's") ||
		!strings.Contains(found[0].Detail, "tf-module-pin: terraform/landingzones/main.tf:2: module source Azure/naming/azurerm") {
		t.Errorf("got %+v", found)
	}
}

func TestASecretScanningAlertsValueAndLocationGoNowhere(t *testing.T) {
	fx := loadFixture(t, "full")
	store := setupScenario(t, fx)
	var logged bytes.Buffer
	restore := slog.Default()
	t.Cleanup(func() { slog.SetDefault(restore) })
	slog.SetDefault(slog.New(logging.NewHandler(&logged, "DEBUG", "root")))
	fx.Permissions["secret_scanning_alerts"] = "read"
	fx.SecretAlerts = map[string]json.RawMessage{"jay-withers/delta": json.RawMessage(`[{
		"number": 7, "state": "open", "secret_type": "leaked_type", "secret_type_display_name": "Leaked Kind",
		"created_at": "2026-11-27T18:00:00Z", "secret": "LEAK-value",
		"url": "https://api.github.com/LEAK-url", "html_url": "https://github.com/LEAK-html",
		"locations_url": "https://api.github.com/LEAK-locations",
		"first_location_detected": {"path": "LEAK-path"}}]`)}
	got := &captured{}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if found := findingsOf(result, "security.open_secret_scanning_alerts"); len(found) != 1 || found[0].Repo != "jay-withers/delta" {
		t.Fatalf("got %+v", found)
	}
	snapshot, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	email, err := json.Marshal(got.email)
	if err != nil {
		t.Fatal(err)
	}
	if asked.prompt == "" || store.saved == nil || len(got.email) == 0 || logged.Len() == 0 {
		t.Fatal("nothing to look through")
	}
	for name, text := range map[string]string{"result": string(snapshot), "digest": digest.Text(result) + digest.HTML(result),
		"email": string(email), "prompt": asked.prompt, "state": string(store.saved), "log": logged.String()} {
		if strings.Contains(text, "LEAK") {
			t.Errorf("the secret or its location reached the %s", name)
		}
	}
	if strings.Contains(asked.prompt, "Leaked Kind") || strings.Contains(string(store.saved), "Leaked Kind") {
		t.Error("the secret type reached the prompt or the state")
	}
}

func TestARepositoryWithALeakedSecretSendsNoFileContentsToTheModel(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	editDetail(t, &fx, "jay-withers/delta", func(d map[string]any) {
		d["readme"] = map[string]any{"text": "token: LEAK-readme"}
		d["renovate0"] = map[string]any{"text": `{"hostRules": [{"token": "LEAK-renovate"}]}`}
		d["dockerfile"] = map[string]any{"text": "FROM registry.example/LEAK-dockerfile:1\nUSER LEAK-user\n"}
	})
	got := &captured{}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(findingsOf(result, "security.open_secret_scanning_alerts")) != 1 || asked.prompt == "" {
		t.Fatal("nothing to look through")
	}
	if i := strings.Index(asked.prompt, "LEAK"); i >= 0 {
		t.Errorf("a file's contents reached the prompt: …%s…", asked.prompt[max(0, i-80):min(len(asked.prompt), i+40)])
	}
	if !strings.Contains(digest.Text(result), "LEAK-dockerfile") {
		t.Error("the email still quotes what the check found")
	}
}

// absenceChecks are what a snapshot with no file data raises.
var absenceChecks = []string{"renovate.missing_config", "hygiene.no_readme", "hygiene.no_ci"}

// priorState remembers one open finding per repository and check, and suppresses the first.
func priorState(t *testing.T, repos []string, check string) json.RawMessage {
	t.Helper()
	prior := state.Empty()
	for i, repo := range repos {
		f := model.Finding{Repo: repo, Check: check}
		prior.Findings[f.ID()] = state.KnownFinding{FirstSeen: "2026-10-01", Repo: repo, Check: check, Title: "remembered " + repo}
		if i == 0 {
			prior.Suppressed[f.ID()] = state.Suppression{Reason: "known", Added: "2026-10-01"}
		}
	}
	return json.RawMessage(prior.ToJSON())
}

// checkUnread asserts what a run may and may not say about repositories it could not read.
func checkUnread(t *testing.T, result model.ScanResult, saved []byte, unread []string, check string) {
	t.Helper()
	for _, f := range result.Findings {
		if slices.Contains(unread, f.Repo) && slices.Contains(absenceChecks, f.Check) {
			t.Errorf("raised from missing data: %s %s", f.Repo, f.Check)
		}
	}
	for _, r := range result.Resolved {
		if slices.Contains(unread, r.Repo) {
			t.Errorf("reported resolved: %+v", r)
		}
	}
	after, err := state.FromJSON(saved)
	if err != nil {
		t.Fatal(err)
	}
	for i, repo := range unread {
		id := model.Finding{Repo: repo, Check: check}.ID()
		if got := after.Findings[id]; got.FirstSeen != "2026-10-01" || got.Title != "remembered "+repo {
			t.Errorf("%s lost from state: %+v", repo, got)
		}
		if _, ok := after.Suppressed[id]; i == 0 && !ok {
			t.Errorf("%s lost its suppression", repo)
		}
	}
	text, html := digest.Text(result), digest.HTML(result)
	if !strings.Contains(text, "releases are not listed") || !strings.Contains(html, "releases are not listed") {
		t.Error("the digest does not say their releases are missing")
	}
	for _, repo := range unread {
		line := func(body string) bool {
			_, rest, found := strings.Cut(body, "Could not read ")
			rest, _, _ = strings.Cut(rest, "earlier findings are kept")
			return found && strings.Contains(rest, repo)
		}
		if !line(text) || !line(html) {
			t.Errorf("the digest does not say %s could not be read:\n%s", repo, text)
		}
	}
}

func TestOneFailedBatchOrNullAliasCostsOnlyItsOwnRepositories(t *testing.T) {
	for name, tc := range map[string]struct {
		breakIt func(*fixture)
		unread  []string
	}{
		// Batches are alpha, beta, gamma and then delta, epsilon.
		"failed batch": {func(fx *fixture) { fx.DetailFails = []string{"jay-withers/delta"} },
			[]string{"jay-withers/delta", "jay-withers/epsilon"}},
		"null alias": {func(fx *fixture) { delete(fx.Details, "jay-withers/delta") },
			[]string{"jay-withers/delta"}},
	} {
		t.Run(name, func(t *testing.T) {
			fx := loadFixture(t, "full")
			fx.PriorState = priorState(t, tc.unread, "hygiene.no_readme")
			store := setupScenario(t, fx)
			tc.breakIt(&fx)
			got := &captured{}
			result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: got}}, true)
			if err != nil {
				t.Fatal(err)
			}
			checkUnread(t, result, store.saved, tc.unread, "hygiene.no_readme")
			for _, r := range result.Repos {
				if r.FullName == "jay-withers/alpha" && len(r.Workflows)+len(r.OpenPRs) == 0 {
					t.Error("a repository in another batch was not read")
				}
			}
			for _, repo := range tc.unread {
				if strings.Contains(asked.prompt, `"repo":"`+repo+`","description"`) {
					t.Errorf("%s was described to the model from data never read", repo)
				}
			}
		})
	}
}

func TestFindingsThatNeedNoDetailAreStillRaisedForAnUnreadRepository(t *testing.T) {
	fx := loadFixture(t, "full")
	setupScenario(t, fx)
	fx.DetailFails = []string{"jay-withers/delta"}
	fx.Permissions["secret_scanning_alerts"] = "read"
	fx.SecretAlerts = map[string]json.RawMessage{"jay-withers/delta": json.RawMessage(
		`[{"secret_type": "x", "created_at": "2026-11-27T18:00:00Z"}]`)}
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, false)
	if err != nil {
		t.Fatal(err)
	}
	found := findingsOf(result, "security.open_secret_scanning_alerts")
	if len(found) != 1 || found[0].Repo != "jay-withers/delta" {
		t.Errorf("got %+v", found)
	}
}

func TestWhenEveryDetailQueryFailsNothingFalseIsReported(t *testing.T) {
	fx := loadFixture(t, "full")
	unread := []string{"jay-withers/alpha", "jay-withers/beta", "jay-withers/gamma", "jay-withers/delta", "jay-withers/epsilon"}
	fx.PriorState = priorState(t, unread, "hygiene.no_readme")
	store := setupScenario(t, fx)
	fx.DetailError = "Something went wrong while executing your query."
	result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, true)
	if err != nil {
		t.Fatal(err)
	}
	checkUnread(t, result, store.saved, unread, "hygiene.no_readme")
}

// A repository added without a canned detail reply comes back as a null alias.
func TestAnUnreadSourceRepositoryDoesNotResolveTheFindingsComparedAgainstIt(t *testing.T) {
	for name, tc := range map[string]struct{ source, check string }{
		"shared workflows": {workflowsRepo, "workflows.outdated_shared_workflows"},
		"template":         {templateRepo, "standard.drift"},
	} {
		t.Run(name, func(t *testing.T) {
			fx := loadFixture(t, "full")
			// epsilon is read, and has neither finding without the source to compare with.
			readRepo := []string{"jay-withers/epsilon"}
			fx.PriorState = priorState(t, readRepo, tc.check)
			prior, err := state.FromJSON(fx.PriorState)
			if err != nil {
				t.Fatal(err)
			}
			gone := model.Finding{Repo: readRepo[0], Check: "hygiene.stale"}
			prior.Findings[gone.ID()] = state.KnownFinding{FirstSeen: "2026-10-01", Repo: gone.Repo, Check: gone.Check, Title: "gone"}
			fx.PriorState = json.RawMessage(prior.ToJSON())
			store := setupScenario(t, fx)
			fx.Repos = append(fx.Repos, json.RawMessage(tc.source))
			result, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, true)
			if err != nil {
				t.Fatal(err)
			}
			if len(result.Resolved) != 1 || result.Resolved[0].Title != "gone" {
				t.Errorf("only the unrelated finding is resolved: %+v", result.Resolved)
			}
			after, err := state.FromJSON(store.saved)
			if err != nil {
				t.Fatal(err)
			}
			id := model.Finding{Repo: readRepo[0], Check: tc.check}.ID()
			if _, ok := after.Findings[id]; !ok {
				t.Error("lost from state")
			}
			if _, ok := after.Suppressed[id]; !ok {
				t.Error("lost its suppression")
			}
		})
	}
}

// Renovate raises pin bumps on Mondays, so a later release is not yet due.
func TestTheSharedWorkflowsLatestIsTheHighestReleasedBeforeMonday(t *testing.T) {
	restore := model.Now
	t.Cleanup(func() { model.Now = restore })
	model.Now = func() time.Time { return time.Date(2026, 12, 13, 18, 0, 0, 0, time.UTC) }
	on := func(day, hour int) *time.Time { return model.Ptr(time.Date(2026, 12, day, hour, 0, 0, 0, time.UTC)) }
	repos := []model.RepoSnapshot{{FullName: "jay-withers/workflows", Releases: []model.Release{
		{Tag: "v1.45.0", PublishedAt: on(11, 10)},
		{Tag: "v1.42.0", PublishedAt: on(7, 0)},
		{Tag: "v1.41.0", PublishedAt: on(6, 23)},
	}}}
	attachSharedWorkflows(repos, "jay-withers/workflows")
	if repos[0].SharedWorkflows == nil || repos[0].SharedWorkflows.Latest != "v1.41.0" {
		t.Errorf("got %+v", repos[0].SharedWorkflows)
	}
}
