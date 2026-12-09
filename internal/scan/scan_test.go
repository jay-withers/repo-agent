package scan

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
)

// TestASecretFailureFailsTheRunAndSavesNothing: when the recipient cannot be
// read, no email was attempted, so the findings must not be recorded as
// seen, and the job must fail rather than exit 0.
func TestASecretFailureFailsTheRunAndSavesNothing(t *testing.T) {
	fx := loadFixture(t, "full")
	store := setupScenario(t, fx)
	t.Setenv("KEY_VAULT_URI", "https://kv.example")
	t.Setenv("DIGEST_EMAIL_TO", "")
	settings.Reset()
	restore := settings.VaultGetter
	t.Cleanup(func() { settings.VaultGetter = restore })
	settings.VaultGetter = func(_ context.Context, _, name string) (string, bool, error) {
		return "", false, errors.New("403 reading " + name)
	}
	_, err := Run(&http.Client{Transport: transport{t: t, fx: fx, got: &captured{}}}, true)
	if err == nil {
		t.Error("the run must fail")
	}
	if store.saved != nil {
		t.Error("state was saved for a digest nobody was sent")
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
