package scan

// The golden files pin the output byte for byte. Nothing regenerates them: a
// deliberate change to an output edits its golden file in the same PR.
import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jay-withers/repo-agent/internal/digest"
	"github.com/jay-withers/repo-agent/internal/fetch"
	"github.com/jay-withers/repo-agent/internal/github"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
	"github.com/jay-withers/repo-agent/internal/state"
)

// goldenDir is absolute: each case chdirs into an empty directory.
var goldenDir = func() string {
	dir, err := filepath.Abs("../../testdata/golden")
	if err != nil {
		panic(err)
	}
	return dir
}()

type fixture struct {
	Now           string                     `json:"now"`
	SendEmail     bool                       `json:"send_email"`
	ImageTag      *string                    `json:"image_tag"`
	Permissions   map[string]string          `json:"permissions"`
	Repos         []json.RawMessage          `json:"repos"`
	Details       map[string]json.RawMessage `json:"details"`
	Alerts        map[string]json.RawMessage `json:"alerts"`
	AlertsMissing []string                   `json:"alerts_missing"`
	Issues        map[string]json.RawMessage `json:"issues"`
	Runs          map[string]json.RawMessage `json:"runs"`
	SecretAlerts  map[string]json.RawMessage `json:"secret_alerts"`
	Dependabot    map[string]json.RawMessage `json:"dependabot_alerts"`
	Secrets       map[string]json.RawMessage `json:"secrets"`
	Catalogue     *string                    `json:"catalogue"`
	Freeze        *string                    `json:"freeze"`
	DetailError   string                     `json:"detail_error"`
	// DetailFails names repositories whose whole batch is refused; no golden uses it.
	DetailFails []string        `json:"-"`
	PriorState  json.RawMessage `json:"prior_state"`
	EmailTo     *string         `json:"email_to"`
	DeepSeek    *struct {
		Reply   json.RawMessage `json:"reply"`
		Model   string          `json:"model"`
		Usage   json.RawMessage `json:"usage"`
		Balance json.RawMessage `json:"balance"`
	} `json:"deepseek"`
}

var (
	keyOnce sync.Once
	keyPEM  string
)

// testKey is generated in process: never a committed PEM in a public repository.
func testKey(t *testing.T) string {
	keyOnce.Do(func() {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatal(err)
		}
		der, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			t.Fatal(err)
		}
		keyPEM = string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
	})
	return keyPEM
}

type memStore struct {
	prior    []byte
	saved    []byte
	readErr  error
	writeErr error
}

func (m *memStore) Read(context.Context) ([]byte, bool, error) {
	return m.prior, m.prior != nil, m.readErr
}

func (m *memStore) Write(_ context.Context, data []byte) error {
	if m.writeErr != nil {
		return m.writeErr
	}
	m.saved = data
	return nil
}

type captured struct {
	detailQuery  string
	prompt       string
	systemPrompt string
	email        map[string]any
	emailStatus  int
	freezeReads  int
	runsBranches []string
}

type transport struct {
	t   *testing.T
	fx  fixture
	got *captured
}

func reply(status int, body any) *http.Response {
	var data []byte
	switch b := body.(type) {
	case json.RawMessage:
		data = b
	default:
		data, _ = json.Marshal(b)
	}
	return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(bytes.NewReader(data))}
}

// perRepoPage is one repository's page, or the 404 GitHub gives where the feature is off.
func perRepoPage(pages map[string]json.RawMessage, path, suffix string) *http.Response {
	if page, ok := pages[strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), suffix)]; ok {
		return reply(200, page)
	}
	return reply(404, map[string]any{"message": "Not Found"})
}

func (tr transport) RoundTrip(req *http.Request) (*http.Response, error) {
	var body map[string]any
	if req.Body != nil {
		data, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(data, &body)
	}
	path := req.URL.Path
	fx := tr.fx
	switch req.URL.Host {
	case "api.github.com":
		switch {
		case path == "/app/installations":
			return reply(200, []any{map[string]any{"id": 42, "account": map[string]any{"login": "jay-withers"}}}), nil
		case path == "/app/installations/42/access_tokens":
			return reply(201, map[string]any{"token": "ghs_test", "expires_at": "2099-01-01T00:00:00Z", "permissions": fx.Permissions}), nil
		case path == "/installation/repositories":
			return reply(200, map[string]any{"total_count": len(fx.Repos), "repositories": fx.Repos}), nil
		case strings.HasSuffix(path, "/code-scanning/alerts"):
			name := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), "/code-scanning/alerts")
			page, ok := fx.Alerts[name]
			for _, missing := range fx.AlertsMissing {
				ok = ok && missing != name
			}
			if !ok {
				return reply(404, map[string]any{"message": "no analysis found"}), nil
			}
			return reply(200, page), nil
		case strings.HasSuffix(path, "/secret-scanning/alerts"):
			return perRepoPage(fx.SecretAlerts, path, "/secret-scanning/alerts"), nil
		case strings.HasSuffix(path, "/dependabot/alerts"):
			return perRepoPage(fx.Dependabot, path, "/dependabot/alerts"), nil
		case strings.HasSuffix(path, "/actions/secrets"):
			return perRepoPage(fx.Secrets, path, "/actions/secrets"), nil
		case strings.HasSuffix(path, "/issues"):
			name := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), "/issues")
			if page, ok := fx.Issues[name]; ok {
				return reply(200, page), nil
			}
			return reply(200, []any{}), nil
		case strings.HasSuffix(path, "/actions/runs"):
			name := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/"), "/actions/runs")
			tr.got.runsBranches = append(tr.got.runsBranches, req.URL.Query().Get("branch"))
			if page, ok := fx.Runs[name]; ok {
				return reply(200, page), nil
			}
			return reply(404, map[string]any{"message": "Not Found"}), nil
		case path == "/graphql":
			query, _ := body["query"].(string)
			if strings.Contains(query, "query Catalogue") || strings.Contains(query, "query RenovateFreeze") {
				file := fx.Catalogue
				if strings.Contains(query, "query RenovateFreeze") {
					tr.got.freezeReads++
					file = fx.Freeze
				}
				var obj any
				if file != nil {
					obj = map[string]any{"text": *file}
				}
				return reply(200, map[string]any{"data": map[string]any{"repository": map[string]any{"object": obj}}}), nil
			}
			if tr.got.detailQuery == "" {
				tr.got.detailQuery = query
			}
			if fx.DetailError != "" {
				return reply(200, map[string]any{"errors": []any{map[string]any{"message": fx.DetailError}}}), nil
			}
			variables, _ := body["variables"].(map[string]any)
			for key, name := range variables {
				owner := variables["o"+key[1:]]
				if key[0] == 'n' && slices.Contains(fx.DetailFails, fmt.Sprintf("%s/%s", owner, name)) {
					return reply(502, map[string]any{}), nil
				}
			}
			data := map[string]any{}
			for key, owner := range variables {
				if !strings.HasPrefix(key, "o") {
					continue
				}
				index := key[1:]
				full := fmt.Sprintf("%s/%s", owner, variables["n"+index])
				if d, ok := fx.Details[full]; ok {
					data["r"+index] = d
				} else {
					data["r"+index] = nil
				}
			}
			return reply(200, map[string]any{"data": data}), nil
		}
	case "api.deepseek.com":
		switch path {
		case "/chat/completions":
			messages, _ := body["messages"].([]any)
			tr.got.systemPrompt, _ = messages[0].(map[string]any)["content"].(string)
			tr.got.prompt, _ = messages[1].(map[string]any)["content"].(string)
			return reply(200, map[string]any{
				"model":   fx.DeepSeek.Model,
				"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"content": string(fx.DeepSeek.Reply)}}},
				"usage":   fx.DeepSeek.Usage,
			}), nil
		case "/user/balance":
			return reply(200, fx.DeepSeek.Balance), nil
		}
	case "api.resend.com":
		tr.got.email = body
		if tr.got.emailStatus != 0 {
			return reply(tr.got.emailStatus, map[string]any{"message": "refused"}), nil
		}
		return reply(200, map[string]any{"id": "re_123"}), nil
	}
	tr.t.Errorf("unexpected request %s %s", req.Method, req.URL)
	return reply(500, map[string]any{}), nil
}

func compare(t *testing.T, scenario, name, got string) {
	t.Helper()
	want, err := os.ReadFile(filepath.Join(goldenDir, scenario, name))
	if err != nil {
		t.Fatalf("%s/%s: %v (a new scenario needs its golden files written and reviewed by hand)", scenario, name, err)
	}
	if got == string(want) {
		return
	}
	gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
	for i := 0; i < max(len(gl), len(wl)); i++ {
		var g, w string
		if i < len(gl) {
			g = gl[i]
		}
		if i < len(wl) {
			w = wl[i]
		}
		if g != w {
			t.Errorf("%s/%s differs from the golden file at line %d:\n  got:    %q\n  golden: %q", scenario, name, i+1, g, w)
			return
		}
	}
	t.Errorf("%s/%s differs from the golden file", scenario, name)
}

func TestGoldenParity(t *testing.T) {
	entries, err := os.ReadDir(goldenDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		scenario := entry.Name()
		t.Run(scenario, func(t *testing.T) { runGolden(t, scenario) })
	}
}

func loadFixture(t *testing.T, scenario string) fixture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(goldenDir, scenario, "fixture.json"))
	if err != nil {
		t.Fatal(err)
	}
	var fx fixture
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatal(err)
	}
	return fx
}

// setupScenario recreates where the golden files were written: an empty directory,
// the fixture's secrets, clock and prior state, and no sleeping.
func setupScenario(t *testing.T, fx fixture) *memStore {
	t.Helper()
	now, err := time.Parse(time.RFC3339, fx.Now)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("GITHUB_APP_ID", "123456")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", testKey(t))
	t.Setenv("RESEND_API_KEY", "re_test")
	t.Setenv("SSM_PARAMETER_PREFIX", "")
	for _, name := range []string{"DIGEST_EMAIL_TO", "DEEPSEEK_API_KEY", "IMAGE_TAG", "STATE_TABLE"} {
		t.Setenv(name, "")
		_ = os.Unsetenv(name)
	}
	if fx.EmailTo != nil {
		t.Setenv("DIGEST_EMAIL_TO", *fx.EmailTo)
	}
	if fx.DeepSeek != nil {
		t.Setenv("DEEPSEEK_API_KEY", "sk-test")
	}
	if fx.ImageTag != nil {
		t.Setenv("IMAGE_TAG", *fx.ImageTag)
	}
	settings.Reset()
	github.ResetCache()
	t.Cleanup(func() { settings.Reset(); github.ResetCache() })

	restoreNow, restoreSleep, restoreStore := model.Now, fetch.Sleep, state.DefaultStore
	t.Cleanup(func() { model.Now, fetch.Sleep, state.DefaultStore = restoreNow, restoreSleep, restoreStore })
	model.Now = func() time.Time { return now.UTC() }
	fetch.Sleep = func(time.Duration) {}
	store := &memStore{}
	if len(fx.PriorState) > 0 && string(fx.PriorState) != "null" {
		store.prior = fx.PriorState
		state.DefaultStore = func() (state.Store, error) { return store, nil }
	} else {
		state.DefaultStore = func() (state.Store, error) { return nil, nil }
	}
	return store
}

func runGolden(t *testing.T, scenario string) {
	fx := loadFixture(t, scenario)
	store := setupScenario(t, fx)

	got := &captured{}
	client := &http.Client{Transport: transport{t: t, fx: fx, got: got}}
	result, err := Run(client, fx.SendEmail)
	if err != nil {
		t.Fatal(err)
	}

	subject, text, html := digest.Subject(result), digest.Text(result), digest.HTML(result)
	compare(t, scenario, "subject.txt", subject)
	compare(t, scenario, "text.txt", text)
	compare(t, scenario, "html.html", html)
	if got.email != nil {
		if got.email["subject"] != subject || got.email["text"] != text || got.email["html"] != html {
			t.Error("the email sent is not the digest rendered")
		}
	}
	expect := func(name, value string) {
		_, statErr := os.Stat(filepath.Join(goldenDir, scenario, name))
		switch {
		case statErr == nil:
			compare(t, scenario, name, value)
		case value != "":
			t.Errorf("%s/%s: the scan produced one and there is no golden file", scenario, name)
		}
	}
	expect("prompt.json", got.prompt)
	expect("system_prompt.txt", got.systemPrompt)
	expect("detail_query.graphql", got.detailQuery)
	expect("state.json", string(store.saved))
}
