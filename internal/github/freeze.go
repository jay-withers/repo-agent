package github

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/jay-withers/repo-agent/internal/jv"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/pyfmt"
	"github.com/jay-withers/repo-agent/internal/settings"
)

// FreezeWhyChars caps the description a finding quotes.
const FreezeWhyChars = 160

// RenovateFreeze reads the shared preset's Freeze rules, or nil where it could not.
func RenovateFreeze(client *http.Client) *model.Freeze {
	cfg := settings.Get()
	text := fileAtHead(client, "RenovateFreeze", "Renovate freeze rules", cfg.FreezeRepo, cfg.FreezePath)
	if text == nil {
		return nil
	}
	rules := ParseFreezeRules(*text)
	clientLog.Info(fmt.Sprintf("%s:%s holds %d freeze rule(s)", cfg.FreezeRepo, cfg.FreezePath, len(rules)))
	return &model.Freeze{Path: cfg.FreezePath, Rules: rules}
}

// ParseFreezeRules summarises each packageRule that is switched off and whose
// description starts "Freeze": the preset's own convention for a temporary hold.
func ParseFreezeRules(text string) []model.FreezeRule {
	var preset map[string]any
	if json.Unmarshal([]byte(text), &preset) != nil {
		return nil
	}
	var rules []model.FreezeRule
	for _, r := range jv.List(preset["packageRules"]) {
		rule := jv.Obj(r)
		if enabled, ok := rule["enabled"].(bool); !ok || enabled || !strings.HasPrefix(jv.Str(rule, "description"), "Freeze") {
			continue
		}
		rules = append(rules, model.FreezeRule{What: freezeSummary(rule), Why: firstSentence(jv.Str(rule, "description"))})
	}
	return rules
}

func firstSentence(text string) string {
	if i := strings.Index(text, ". "); i >= 0 {
		text = text[:i+1]
	}
	if cut, truncated := pyfmt.Truncate(text, FreezeWhyChars); truncated {
		return strings.TrimSpace(cut) + "…"
	}
	return text
}

// freezeSummary is what a rule holds, qualified by where it looks: "terraform (mise)".
func freezeSummary(rule map[string]any) string {
	what := strings.Join(strs(rule, "matchPackageNames", "matchDepNames", "matchUpdateTypes"), ", ")
	where := strings.Join(strs(rule, "matchManagers", "matchDatasources"), ", ")
	switch {
	case what == "" && where == "":
		return "every package"
	case what == "":
		return where
	case where == "":
		return what
	}
	return what + " (" + where + ")"
}

func strs(obj map[string]any, keys ...string) []string {
	var out []string
	for _, k := range keys {
		for _, v := range jv.List(obj[k]) {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
