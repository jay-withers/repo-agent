package llm

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"

	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
)

const modelID = "openai.gpt-oss-120b-1:0"

func isolate(t *testing.T, triageModel string) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("TRIAGE_MODEL", triageModel)
	settings.Reset()
	t.Cleanup(settings.Reset)
}

// answers replaces the model, and counts how often it is asked.
func answers(t *testing.T, answer Answer, err error) *int {
	t.Helper()
	calls := 0
	restore := Converse
	t.Cleanup(func() { Converse = restore })
	Converse = func(context.Context, string, string, string, int32) (Answer, error) {
		calls++
		return answer, err
	}
	return &calls
}

// fakeBedrock points the SDK at a local server, and away from the developer's own profile.
func fakeBedrock(t *testing.T, status int, reply string) *string {
	t.Helper()
	asked := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = r.URL.Path + " " + string(body)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(srv.Close)
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL": srv.URL, "AWS_REGION": "eu-west-2", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "",
		"AWS_ENDPOINT_URL_BEDROCK_RUNTIME": "", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "", "AWS_BEARER_TOKEN_BEDROCK": "",
		"AWS_CONFIG_FILE": os.DevNull, "AWS_SHARED_CREDENTIALS_FILE": os.DevNull, "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_SESSION_TOKEN": "",
	} {
		t.Setenv(name, value)
	}
	settings.Reset()
	return &asked
}

var findings = []model.Finding{
	{Repo: "o/a", Check: "one", Severity: "high", Title: "1"},
	{Repo: "o/a", Check: "two", Severity: "low", Title: "2"},
	{Repo: "o/b", Check: "three", Severity: "low", Title: "3"},
}

var repos = []model.RepoSnapshot{{FullName: "o/a"}, {FullName: "o/b"}}

func TestTriageIsOffWithoutAModel(t *testing.T) {
	isolate(t, "")
	calls := answers(t, Answer{}, nil)
	if out := Triage(findings, repos); len(out.Findings) != 3 || out.Usage != nil || *calls != 0 {
		t.Errorf("got %+v after %d calls", out, *calls)
	}
	if err := Ping(); err != nil || *calls != 0 {
		t.Errorf("ping: %v after %d calls", err, *calls)
	}
}

func TestNothingToTriageAsksNothing(t *testing.T) {
	isolate(t, modelID)
	calls := answers(t, Answer{}, nil)
	if out := Triage(nil, repos); len(out.Findings) != 0 || out.Usage != nil || *calls != 0 {
		t.Errorf("got %+v after %d calls", out, *calls)
	}
}

func TestTriageReordersButNeverDrops(t *testing.T) {
	isolate(t, modelID)
	answers(t, Answer{StopReason: "end_turn", PromptTokens: 1000, CompletionTokens: 10,
		Text: `{"summary": " s ", "order": ["` + findings[2].ID() + `", "made-up"], "themes": ["t"],
		"suggestions": [{"repo": "o/zz", "text": "x"}, {"text": "estate"}, {"repo": "o/a", "text": " "}]}`}, nil)
	out := Triage(findings, repos)
	if len(out.Findings) != 3 || out.Findings[0].Check != "three" || out.Findings[1].Check != "one" {
		t.Errorf("order %v", out.Findings)
	}
	if out.Summary != "s" || len(out.Suggestions) != 1 || out.Suggestions[0].Text != "estate" {
		t.Errorf("summary %q suggestions %v", out.Summary, out.Suggestions)
	}
	if out.Usage == nil || out.Usage.Failed || out.Usage.PromptTokens != 1000 {
		t.Errorf("usage %+v", out.Usage)
	}
}

func TestTriageFailureKeepsTheFindingsAndSaysSo(t *testing.T) {
	cases := map[string]struct {
		answer Answer
		err    error
		logged string
	}{
		"truncated": {Answer{Text: "{", StopReason: "max_tokens"}, nil, "10000-token cap"},
		"filtered":  {Answer{Text: `{}`, StopReason: "content_filtered"}, nil, "stopped early: content_filtered"},
		"invalid":   {Answer{Text: `{"summary": 3}`, StopReason: "end_turn"}, nil, "summary is not a string"},
		"empty":     {Answer{StopReason: "end_turn"}, nil, "not a JSON object"},
		"denied":    {Answer{}, errors.New("AccessDeniedException"), "AccessDeniedException"},
	}
	for name, c := range cases {
		isolate(t, modelID)
		answers(t, c.answer, c.err)
		out := Triage(findings, repos)
		if len(out.Findings) != 3 || out.Summary != "" || out.Usage == nil || !out.Usage.Failed || out.Usage.Model != modelID {
			t.Errorf("%s: %+v usage %+v", name, out, out.Usage)
		}
		if _, _, err := ask(modelID, "p"); err == nil || !strings.Contains(err.Error(), c.logged) {
			t.Errorf("%s: error %v", name, err)
		}
	}
}

func TestConverseSendsThePromptAndReadsTheReply(t *testing.T) {
	isolate(t, modelID)
	asked := fakeBedrock(t, 200, `{"output": {"message": {"role": "assistant", "content": [
		{"reasoningContent": {"reasoningText": {"text": "hmm"}}}, {"text": "{\"summary\":"}, {"text": " \"s\"}"}]}},
		"stopReason": "end_turn", "usage": {"inputTokens": 12, "outputTokens": 34, "totalTokens": 46}, "metrics": {"latencyMs": 1}}`)
	got, err := Converse(context.Background(), modelID, "SYSTEM", "PROMPT", 10_000)
	if want := (Answer{Text: `{"summary": "s"}`, StopReason: "end_turn", PromptTokens: 12, CompletionTokens: 34}); err != nil || got != want {
		t.Errorf("got %+v %v", got, err)
	}
	for _, want := range []string{"/model/" + modelID + "/converse ", `"system":[{"text":"SYSTEM"}]`, `"content":[{"text":"PROMPT"}]`,
		`"role":"user"`, `"maxTokens":10000`, `"temperature":0.2`, `"additionalModelRequestFields":{"reasoning_effort":"low"}`} {
		if !strings.Contains(*asked, want) {
			t.Errorf("%s is not in the request: %s", want, *asked)
		}
	}
}

func TestPingFailsWhenTheModelMayNotBeCalled(t *testing.T) {
	isolate(t, modelID)
	asked := fakeBedrock(t, 403, `{"message": "not authorized to perform: bedrock:InvokeModel"}`)
	if err := Ping(); err == nil || !strings.Contains(err.Error(), "not authorized") {
		t.Errorf("got %v", err)
	}
	if !strings.Contains(*asked, `"maxTokens":1`) || strings.Contains(*asked, `"maxTokens":10`) {
		t.Errorf("a ping asks for one token: %s", *asked)
	}
}

func TestPingForgivesAModelThatIsOnlyBusy(t *testing.T) {
	restore := Converse
	t.Cleanup(func() { Converse = restore })
	for name, c := range map[string]struct {
		err  error
		pass bool
	}{
		"throttled":    {&types.ThrottlingException{}, true},
		"not ready":    {&types.ModelNotReadyException{}, true},
		"timed out":    {&types.ModelTimeoutException{}, true},
		"unavailable":  {&types.ServiceUnavailableException{}, true},
		"slow":         {fmt.Errorf("canceled: %w", context.DeadlineExceeded), true},
		"denied":       {&types.AccessDeniedException{}, false},
		"unknown":      {&types.ResourceNotFoundException{}, false},
		"bad request":  {&types.ValidationException{}, false},
		"unconfigured": {errors.New("no credentials"), false},
	} {
		isolate(t, modelID)
		Converse = func(context.Context, string, string, string, int32) (Answer, error) { return Answer{}, c.err }
		if err := Ping(); (err == nil) != c.pass {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestAFencedReplyIsStillRead(t *testing.T) {
	isolate(t, modelID)
	for _, text := range []string{"```json\n{\"summary\": \"s\"}\n```", "Here it is:\n{\"summary\": \"s\"}\n"} {
		answers(t, Answer{StopReason: "end_turn", Text: text}, nil)
		if out := Triage(findings, repos); out.Summary != "s" || out.Usage.Failed {
			t.Errorf("%q: %+v", text, out)
		}
	}
}

func TestAnUnusableAWSConfigurationIsAnError(t *testing.T) {
	isolate(t, modelID)
	fakeBedrock(t, 200, `{}`)
	t.Setenv("AWS_PROFILE", "missing")
	if err := Ping(); err == nil {
		t.Error("a profile that does not exist is an error")
	}
}

func TestUsageCostsAKnownModelOnly(t *testing.T) {
	answer := Answer{PromptTokens: 1_000_000, CompletionTokens: 2_000_000}
	if u := Usage(modelID, answer); u.CostUSD == nil || *u.CostUSD < 2.0899 || *u.CostUSD > 2.0901 {
		t.Errorf("usage %+v", u)
	}
	if u := Usage("other", answer); u.CostUSD != nil || u.CompletionTokens != 2_000_000 {
		t.Errorf("a model with no price has no cost: %+v", u)
	}
}

func TestParseReplyValidation(t *testing.T) {
	long := strings.Repeat("é", 2001)
	bad := []string{
		`[]`, `null`, `{"summary": null}`, `{"summary": "` + long + `"}`, `{"order": [1]}`, `{"order": null}`,
		`{"themes": ["a", "b", "c", "d"]}`, `{"themes": [null, "x"]}`, `{"order": ["a", null]}`, `{"suggestions": {}}`, `{"suggestions": [null]}`,
		`{"suggestions": [{"text": 1}]}`, `{"suggestions": [{"repo": "` + strings.Repeat("x", 201) + `"}]}`,
		`{"suggestions": [{"text": "` + strings.Repeat("x", 401) + `"}]}`,
	}
	for _, content := range bad {
		if _, err := ParseReply(content); err == nil {
			t.Errorf("%.60s should fail validation", content)
		}
	}
	r, err := ParseReply(`{"summary": "` + strings.Repeat("é", 2000) + `", "unknown": 1, "suggestions": [{"repo": "o/a", "text": "t"}]}`)
	if err != nil || r.Suggestions[0].Repo != "o/a" {
		t.Errorf("got %+v %v", r, err)
	}
}

func TestPromptClipsFilesAndSendsNoWorkflowText(t *testing.T) {
	readme := strings.Repeat("r", 1300)
	repo := model.RepoSnapshot{FullName: "o/a", Readme: &readme, RenovateConfig: model.Ptr(""),
		Workflows: []model.Workflow{{Name: "ci.yml", Text: "SECRET WORKFLOW TEXT"}}}
	prompt := UserPrompt(findings[:1], []model.RepoSnapshot{repo, {FullName: "o/clean"}})
	if strings.Contains(prompt, "SECRET WORKFLOW TEXT") || strings.Contains(prompt, "o/clean") ||
		!strings.Contains(prompt, `"workflows":["ci.yml"]`) || !strings.Contains(prompt, `"renovate_config":null`) ||
		!strings.Contains(prompt, strings.Repeat("r", 1200)+"\\n\\u2026 [truncated]") {
		t.Errorf("prompt: %s", prompt)
	}
	if strings.Contains(UserPrompt(findings, nil), `"repo":"o/a","description"`) {
		t.Error("a finding with no snapshot sends no context")
	}
}

func TestTheSystemPromptNamesTheStandardRulesAsAlreadyChecked(t *testing.T) {
	_, rule7, _ := strings.Cut(SystemPrompt, "7. ")
	rule7, _, _ = strings.Cut(rule7, "8. ")
	for _, want := range []string{"Makefile targets", "pre-commit hooks", "commitlint", "job timeouts", "concurrency", "Terraform module pins"} {
		if !strings.Contains(rule7, want) {
			t.Errorf("rule 7 doesn't name %s", want)
		}
	}
}

func TestThePromptGetsAFindingsPromptDetailInsteadOfItsDetail(t *testing.T) {
	f := model.Finding{Repo: "o/a", Check: "standard.drift", Severity: "low", Title: "t",
		Detail: "tf-module-pin: terraform/main.tf:6: module source x", PromptDetail: model.Ptr("tf-module-pin (1)")}
	prompt := UserPrompt([]model.Finding{f}, nil)
	if strings.Contains(prompt, "terraform/main.tf") || !strings.Contains(prompt, `"detail":"tf-module-pin (1)"`) {
		t.Errorf("prompt: %s", prompt)
	}
}

// The alert's own finding can be suppressed while the secret is still in the file.
func TestAnOpenSecretAlertWithholdsFilesAndDetailsEvenWithoutItsFinding(t *testing.T) {
	repo := model.RepoSnapshot{FullName: "o/a", Readme: model.Ptr("LEAK-readme"),
		SecretAlerts: &[]model.SecretScanningAlert{{Type: "t"}}}
	findings := []model.Finding{{Repo: "o/a", Check: "c", Detail: "LEAK-detail"}}
	if got := UserPrompt(findings, []model.RepoSnapshot{repo}); strings.Contains(got, "LEAK") {
		t.Errorf("sent %s", got)
	}
	repo.SecretAlerts = &[]model.SecretScanningAlert{}
	if got := UserPrompt(findings, []model.RepoSnapshot{repo}); !strings.Contains(got, "LEAK-readme") || !strings.Contains(got, "LEAK-detail") {
		t.Errorf("nothing open withholds nothing: %s", got)
	}
}
