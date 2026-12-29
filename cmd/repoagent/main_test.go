package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/golang-jwt/jwt/v5"

	"github.com/jay-withers/repo-agent/internal/github"
	"github.com/jay-withers/repo-agent/internal/llm"
	"github.com/jay-withers/repo-agent/internal/logging"
	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
	"github.com/jay-withers/repo-agent/internal/state"
)

type memStore struct {
	data    []byte
	fail    bool
	readErr error
	written []byte
}

func (m *memStore) Read(context.Context) ([]byte, bool, error) {
	return m.data, m.data != nil, m.readErr
}
func (m *memStore) Write(_ context.Context, d []byte) error {
	if m.fail {
		return errors.New("denied")
	}
	m.written = d
	return nil
}

func isolate(t *testing.T, store state.Store) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("SSM_PARAMETER_PREFIX", "")
	settings.Reset()
	github.ResetCache()
	restore := state.DefaultStore
	state.DefaultStore = func() (state.Store, error) { return store, nil }
	logger := slog.Default()
	t.Cleanup(func() { settings.Reset(); github.ResetCache(); state.DefaultStore = restore; slog.SetDefault(logger) })
	model.Now = func() time.Time { return time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { model.Now = func() time.Time { return time.Now().UTC() } })
}

func runCLI(argv ...string) (int, string, string) { return runCLIWith("", argv...) }

func runCLIWith(stdin string, argv ...string) (int, string, string) {
	var out, errs bytes.Buffer
	code := run(argv, strings.NewReader(stdin), &out, &errs)
	return code, out.String(), errs.String()
}

func TestUsageErrorsExitTwo(t *testing.T) {
	for _, argv := range [][]string{
		{}, {"bogus"}, {"suppress", "abc"}, {"suppress", "--reason"}, {"suppress", "--colour", "x"},
		{"unsuppress"}, {"scan", "extra"}, {"state", "-x"}, {"restore", "state.json"}, {"restore", "--reason", "x"}, {"state", "--force"},
	} {
		if code, _, errs := runCLI(argv...); code != 2 || !strings.Contains(errs, "repoagent: error:") {
			t.Errorf("%v: exit %d, %q", argv, code, errs)
		}
	}
	if code, out, _ := runCLI("--help"); code != 0 || !strings.Contains(out, "usage: repoagent") {
		t.Error("--help")
	}
	if code, _, _ := runCLI("suppress", "-h"); code != 0 {
		t.Error("suppress -h")
	}
}

func TestParseAcceptsOptionsEitherSideOfTheID(t *testing.T) {
	for _, argv := range [][]string{
		{"suppress", "abc", "--reason", "why", "--until", "2026-12-31"},
		{"suppress", "--reason=why", "abc", "--until=2026-12-31"},
	} {
		a, err := parse(argv)
		if err != nil || a.findingID != "abc" || *a.reason != "why" || *a.until != "2026-12-31" {
			t.Errorf("%v: %+v %v", argv, a, err)
		}
	}
}

func TestStatePrintsTheDocument(t *testing.T) {
	isolate(t, &memStore{data: []byte(`{"findings": {"abc": {"first_seen": "2026-01-01"}}}`)})
	code, out, _ := runCLI("state")
	if code != 0 || !strings.Contains(out, `"abc": {`) || !strings.HasSuffix(out, "}\n") {
		t.Errorf("exit %d: %s", code, out)
	}
}

func TestSuppressAndUnsuppress(t *testing.T) {
	store := &memStore{data: []byte(`{"findings": {"abc": {"first_seen": "2026-01-01"}}}`)}
	isolate(t, store)
	code, out, _ := runCLI("suppress", "abc", "--reason", "known", "--until", "2027-01-01")
	if code != 0 || !strings.Contains(out, "INFO    repoagent.state state updated: abc suppressed") {
		t.Errorf("exit %d: %s", code, out)
	}
	saved, _ := state.FromJSON(store.written)
	rule := saved.Suppressed["abc"]
	if rule.Reason != "known" || *rule.Until != "2027-01-01" || rule.Added != "2026-11-29" {
		t.Errorf("rule %+v", rule)
	}

	store.data = store.written
	if code, out, _ := runCLI("unsuppress", "abc"); code != 0 || !strings.Contains(out, "state updated: abc unsuppressed") {
		t.Errorf("unsuppress: exit %d: %s", code, out)
	}
	if saved, _ := state.FromJSON(store.written); len(saved.Suppressed) != 0 {
		t.Error("still suppressed")
	}
}

func TestOperatorCommandsReportFailure(t *testing.T) {
	store := &memStore{data: []byte(`{}`)}
	isolate(t, store)
	if code, out, _ := runCLI("unsuppress", "nope"); code != 1 || !strings.Contains(out, "ERROR   repoagent.state nope is not suppressed") {
		t.Errorf("exit %d: %s", code, out)
	}
	if code, out, _ := runCLI("suppress", "x", "--reason", "r", "--until", "soon"); code != 1 || !strings.Contains(out, "is not a YYYY-MM-DD date") {
		t.Errorf("exit %d: %s", code, out)
	}
	code, out, _ := runCLI("suppress", "unknown", "--reason", "pre-emptive")
	if code != 0 || !strings.Contains(out, "WARNING repoagent.state unknown is not a finding this run knows about") {
		t.Errorf("an unknown id warns and still suppresses: exit %d: %s", code, out)
	}
	store.fail = true
	if code, out, _ := runCLI("suppress", "x", "--reason", "r"); code != 1 || !strings.Contains(out, "nothing was changed: denied") {
		t.Errorf("a failed save is a failure: exit %d: %s", code, out)
	}
}

func testKey(t *testing.T) string {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	return string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

type github200 struct{}

func (github200) RoundTrip(req *http.Request) (*http.Response, error) {
	body := any([]any{map[string]any{"id": 1}})
	if req.Method == http.MethodPost {
		body = map[string]any{"token": "ghs", "expires_at": "2099-01-01T00:00:00Z"}
	}
	data, _ := json.Marshal(body)
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func TestSelfcheck(t *testing.T) {
	isolate(t, nil)
	var out bytes.Buffer
	slog.SetDefault(slog.New(logging.NewHandler(&out, "INFO", "repoagent")))
	if err := selfcheck(); err == nil || !strings.Contains(out.String(), "selfcheck: FAIL secret GITHUB-APP-ID") ||
		!strings.Contains(out.String(), "selfcheck: ok secret DIGEST-EMAIL-TO (optional)") {
		t.Errorf("%v: %s", err, out.String())
	}

	t.Setenv("GITHUB_APP_ID", "1")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", testKey(t))
	t.Setenv("RESEND_API_KEY", "re")
	settings.Reset()
	useTransport(t, github200{})
	out.Reset()
	if err := selfcheck(); err != nil || !strings.Contains(out.String(), "selfcheck: all checks passed") ||
		strings.Contains(out.String(), "ghs") {
		t.Errorf("%v: %s", err, out.String())
	}
}

func TestScanFailureExitsOne(t *testing.T) {
	isolate(t, nil)
	if code, out, _ := runCLI("render"); code != 1 || !strings.Contains(out, "ERROR   repoagent.cli repoagent render failed:") {
		t.Errorf("no credentials: exit %d: %s", code, out)
	}
}

const savedState = `{"version": 1, "last_run": "2026-12-13T18:00:00+00:00",
	"findings": {"abc": {"first_seen": "2026-01-01", "repo": "o/a", "check": "c", "title": "t"}},
	"suppressed": {"abc": {"reason": "known", "until": null, "added": "2026-02-01"}}}`

func TestRestoreSavesTheDocumentOnStdin(t *testing.T) {
	store := &memStore{}
	isolate(t, store)
	code, out, _ := runCLIWith(savedState, "restore")
	if code != 0 || !strings.Contains(out, "state restored: 1 known finding(s), 1 suppression(s)") {
		t.Errorf("exit %d: %s", code, out)
	}
	want, _ := state.FromJSON([]byte(savedState))
	if string(store.written) != want.ToJSON() {
		t.Errorf("saved %s", store.written)
	}
}

func TestRestoreRefusesADocumentWithNothingToRestore(t *testing.T) {
	store := &memStore{}
	isolate(t, store)
	for _, bad := range []string{"", "\n", "not json", "null", "{}", `{"version": 2}`, `{"findings": [], "suppressed": {}}`} {
		if code, out, _ := runCLIWith(bad, "restore"); code != 1 || !strings.Contains(out, "nothing was restored") {
			t.Errorf("%q: exit %d: %s", bad, code, out)
		}
	}
	if store.written != nil {
		t.Errorf("wrote %s", store.written)
	}
	store.fail = true
	if code, out, _ := runCLIWith(savedState, "restore"); code != 1 || !strings.Contains(out, "nothing was restored: denied") {
		t.Errorf("a failed save: exit %d: %s", code, out)
	}
	if err := restore(iotest.ErrReader(errors.New("broken pipe")), false); err == nil {
		t.Error("unreadable stdin is an error")
	}
}

func TestRestoreReplacesExistingStateOnlyWhenForced(t *testing.T) {
	for name, store := range map[string]*memStore{
		"existing":   {data: []byte(`{"findings": {}}`)},
		"unreadable": {data: []byte("{")},
		"read error": {readErr: errors.New("AccessDeniedException")},
	} {
		isolate(t, store)
		if code, out, _ := runCLIWith(savedState, "restore"); code != 1 || store.written != nil || !strings.Contains(out, "--force") {
			t.Errorf("%s: exit %d, wrote %s: %s", name, code, store.written, out)
		}
		if code, out, _ := runCLIWith("{}", "restore", "--force"); code != 1 || store.written != nil {
			t.Errorf("%s: --force still needs something to restore: exit %d: %s", name, code, out)
		}
		if code, out, _ := runCLIWith(savedState, "restore", "--force"); code != 0 || store.written == nil {
			t.Errorf("%s: forced: exit %d: %s", name, code, out)
		}
	}
}

func TestStateThatCannotBeReadIsNeverOverwritten(t *testing.T) {
	for name, store := range map[string]*memStore{
		"read error": {readErr: errors.New("AccessDeniedException")},
		"unreadable": {data: []byte("{")},
	} {
		isolate(t, store)
		for _, argv := range [][]string{{"suppress", "abc", "--reason", "known"}, {"unsuppress", "abc"}, {"state"}} {
			code, out, _ := runCLI(argv...)
			if code != 1 || store.written != nil || !strings.Contains(out, "could not read the state document") {
				t.Errorf("%s: %v: exit %d, wrote %s: %s", name, argv, code, store.written, out)
			}
		}
	}
}

func TestSelfcheckFailsWhenTheStateCannotBeRead(t *testing.T) {
	store := &memStore{}
	lambdaEstate(t, store)
	if err := selfcheck(); err != nil {
		t.Errorf("no state yet is fine: %v", err)
	}
	store.readErr = errors.New("AccessDeniedException")
	var out bytes.Buffer
	slog.SetDefault(slog.New(logging.NewHandler(&out, "INFO", "repoagent")))
	if err := selfcheck(); err == nil || !strings.Contains(out.String(), "FAIL storage: AccessDeniedException") {
		t.Errorf("%v: %s", err, out.String())
	}
}

func TestSelfcheckFailsWhenTheModelMayNotBeCalled(t *testing.T) {
	lambdaEstate(t, &memStore{})
	t.Setenv("TRIAGE_MODEL", "m")
	settings.Reset()
	restore := llm.Converse
	t.Cleanup(func() { llm.Converse = restore })
	var refused error
	llm.Converse = func(context.Context, string, string, string, int32) (llm.Answer, error) { return llm.Answer{}, refused }
	if err := selfcheck(); err != nil {
		t.Errorf("a model that answers is fine: %v", err)
	}
	refused = errors.New("AccessDeniedException")
	var out bytes.Buffer
	slog.SetDefault(slog.New(logging.NewHandler(&out, "INFO", "repoagent")))
	if err := selfcheck(); err == nil || !strings.Contains(out.String(), "FAIL triage model: AccessDeniedException") {
		t.Errorf("%v: %s", err, out.String())
	}
}

func useTransport(t *testing.T, rt http.RoundTripper) {
	t.Helper()
	restore := http.DefaultTransport
	http.DefaultTransport = rt
	t.Cleanup(func() { http.DefaultTransport = restore })
}

// fakeEstate is an App installed on no repositories, and a mail provider.
type fakeEstate struct {
	tokens, emails int
	refuseEmail    bool
	appID          string
}

func (f *fakeEstate) RoundTrip(req *http.Request) (*http.Response, error) {
	status, body := 200, any(map[string]any{"data": map[string]any{}})
	switch {
	case req.URL.Host == "api.resend.com":
		f.emails++
		if f.refuseEmail {
			status = 422
		}
		body = map[string]any{"id": "re_1"}
	case strings.HasSuffix(req.URL.Path, "/access_tokens"):
		f.tokens++
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(strings.TrimPrefix(req.Header.Get("Authorization"), "Bearer "), claims)
		if err != nil {
			return nil, err
		}
		f.appID, _ = claims["iss"].(string)
		body = map[string]any{"token": "ghs", "expires_at": "2099-01-01T00:00:00Z"}
	case req.URL.Path == "/app/installations":
		body = []any{map[string]any{"id": 1}}
	case req.URL.Path == "/installation/repositories":
		body = map[string]any{"total_count": 0, "repositories": []any{}}
	}
	data, _ := json.Marshal(body)
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data))}, nil
}

func lambdaEstate(t *testing.T, store state.Store) *fakeEstate {
	t.Helper()
	isolate(t, store)
	t.Setenv("GITHUB_APP_ID", "1")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", testKey(t))
	t.Setenv("RESEND_API_KEY", "re")
	t.Setenv("DIGEST_EMAIL_TO", "a@example.com")
	t.Setenv("TRIAGE_MODEL", "")
	estate := &fakeEstate{}
	useTransport(t, estate)
	return estate
}

func invoke(t *testing.T, payload string) error {
	t.Helper()
	_, err := lambda.NewHandler(handle).Invoke(context.Background(), []byte(payload))
	return err
}

func TestOnlyAnExplicitScanEventSendsAnEmail(t *testing.T) {
	store := &memStore{}
	estate := lambdaEstate(t, store)
	for _, payload := range []string{`{}`, `null`, `{"key1": "value1"}`, `{"command": ""}`, `{"command": "selfcheck"}`} {
		if err := invoke(t, payload); err != nil {
			t.Errorf("%s: %v", payload, err)
		}
	}
	for _, payload := range []string{`{"command": "render"}`, `{"command": "restore"}`, `{"command": "SCAN "}`} {
		if err := invoke(t, payload); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("%s: %v", payload, err)
		}
	}
	if estate.emails != 0 || store.written != nil {
		t.Fatalf("%d emails, state %s", estate.emails, store.written)
	}
	if err := invoke(t, `{"command": "scan"}`); err != nil || estate.emails != 1 || store.written == nil {
		t.Errorf("scan: %v, %d emails, state %s", err, estate.emails, store.written)
	}
}

func TestAFailureFailsTheInvocation(t *testing.T) {
	estate := lambdaEstate(t, &memStore{fail: true})
	if err := invoke(t, `{"command": "scan"}`); err == nil || !strings.Contains(err.Error(), "denied") || estate.emails != 1 {
		t.Errorf("a save that fails after the email: %v, %d emails", err, estate.emails)
	}
	t.Setenv("GITHUB_APP_ID", "")
	for _, payload := range []string{`{"command": "scan"}`, `{"command": "selfcheck"}`} {
		if err := invoke(t, payload); err == nil {
			t.Errorf("%s: no App id must fail the invocation", payload)
		}
	}
}

func TestARefusedEmailFailsTheScan(t *testing.T) {
	store := &memStore{}
	estate := lambdaEstate(t, store)
	estate.refuseEmail = true
	if err := invoke(t, `{"command": "scan"}`); err == nil {
		t.Error("the invocation must fail")
	}
	if code, out, _ := runCLI("scan"); code != 1 || !strings.Contains(out, "repoagent scan failed: the digest email was not sent") {
		t.Errorf("exit %d: %s", code, out)
	}
	if estate.emails != 2 || store.written != nil {
		t.Errorf("%d emails, state %s", estate.emails, store.written)
	}
}

func TestAScanThatCannotSaveItsStateExitsOne(t *testing.T) {
	estate := lambdaEstate(t, &memStore{fail: true})
	if code, out, _ := runCLI("scan"); code != 1 || estate.emails != 1 || !strings.Contains(out, "repoagent scan failed: could not save state") {
		t.Errorf("exit %d, %d emails: %s", code, estate.emails, out)
	}
}

func TestAWarmContainerStartsAfresh(t *testing.T) {
	estate := lambdaEstate(t, nil)
	t.Setenv("GITHUB_APP_ID", "")
	t.Setenv("SSM_PARAMETER_PREFIX", "/repo-agent/test")
	restore := settings.ParameterGetter
	t.Cleanup(func() { settings.ParameterGetter = restore })
	stored := "first"
	settings.ParameterGetter = func(_ context.Context, path string) (string, bool, error) {
		return stored, path == "/repo-agent/test/GITHUB-APP-ID", nil
	}
	for n, id := range []string{"first", "second"} {
		stored = id
		if err := invoke(t, `{}`); err != nil {
			t.Fatal(err)
		}
		if estate.tokens != n+1 || estate.appID != id {
			t.Errorf("invocation %d: %d tokens minted, as App %q", n+1, estate.tokens, estate.appID)
		}
	}
	t.Setenv("LOG_LEVEL", "ERROR")
	if err := invoke(t, `{}`); err != nil || settings.Get().LogLevel != "ERROR" {
		t.Errorf("settings were not read again: %v", err)
	}
}

// TestMain lets a test run the real main() in a child process.
func TestMain(m *testing.M) {
	if os.Getenv("REPOAGENT_TEST_MAIN") != "" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestTheBinaryIsALambdaHandlerUnderTheRuntimeAPI(t *testing.T) {
	const base = "/2018-06-01/runtime/invocation/"
	failure := make(chan string, 1)
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case base + "next":
			if asked.Add(1) > 1 {
				<-r.Context().Done()
				return
			}
			w.Header().Set("Lambda-Runtime-Aws-Request-Id", "one")
			w.Header().Set("Lambda-Runtime-Deadline-Ms", strconv.FormatInt(time.Now().Add(time.Minute).UnixMilli(), 10))
			_, _ = io.WriteString(w, `{"command": "bogus"}`)
		case base + "one/error":
			body, _ := io.ReadAll(r.Body)
			failure <- string(body)
			w.WriteHeader(http.StatusAccepted)
		default:
			failure <- "unexpected " + r.URL.Path
		}
	}))
	t.Cleanup(srv.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	child := exec.CommandContext(ctx, os.Args[0])
	child.Dir = t.TempDir()
	child.Env = []string{"REPOAGENT_TEST_MAIN=1", "AWS_LAMBDA_RUNTIME_API=" + strings.TrimPrefix(srv.URL, "http://")}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	select {
	case got := <-failure:
		if !strings.Contains(got, "unknown command 'bogus'") {
			t.Errorf("got %s", got)
		}
	case <-ctx.Done():
		t.Error("the binary never reported the invocation")
	}
}
