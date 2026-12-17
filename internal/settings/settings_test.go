package settings

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

// isolate runs a test in an empty directory with no AWS account and fresh caches,
// as the Python conftest did: a developer's .env must not reach the suite.
func isolate(t *testing.T) {
	t.Helper()
	t.Chdir(t.TempDir())
	t.Setenv("SSM_PARAMETER_PREFIX", "")
	Reset()
	t.Cleanup(Reset)
	restore := ParameterGetter
	t.Cleanup(func() { ParameterGetter = restore })
	ParameterGetter = func(context.Context, string) (string, bool, error) {
		t.Fatal("a test reached for Parameter Store")
		return "", false, nil
	}
}

func writeDotenv(t *testing.T, text string) {
	t.Helper()
	if err := os.WriteFile(".env", []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDefaults(t *testing.T) {
	isolate(t)
	s := Get()
	if s.DeepSeekModel != "deepseek-flash" || s.GitHubAPIURL != "https://api.github.com" || s.CatalogueRepo != "jay-withers/github-repos" ||
		s.SharedWorkflowsRepo != "jay-withers/workflows" {
		t.Errorf("defaults: %+v", s)
	}
	if !s.IgnoredTopics()["no-scan"] || !s.IgnoredTopics()["tutorial"] || len(s.IgnoredTopics()) != 2 {
		t.Errorf("ignored topics: %v", s.IgnoredTopics())
	}
}

func TestEnvironmentBeatsDotenvAndEmptyStillCounts(t *testing.T) {
	isolate(t)
	writeDotenv(t, "STATE_TABLE=from-dotenv\nDEEPSEEK_MODEL=from-dotenv\nIGNORE_TOPICS= A, ,b \n")
	t.Setenv("STATE_TABLE", "")
	s := Get()
	if s.StateTable != "" {
		t.Errorf("an explicit empty variable must beat .env, got %q", s.StateTable)
	}
	if s.DeepSeekModel != "from-dotenv" {
		t.Errorf(".env beats the default, got %q", s.DeepSeekModel)
	}
	topics := s.IgnoredTopics()
	if !topics["a"] || !topics["b"] || len(topics) != 2 {
		t.Errorf("topics trimmed, lowered, blanks dropped: %v", topics)
	}
}

func TestParseDotenv(t *testing.T) {
	isolate(t)
	writeDotenv(t, strings.Join([]string{
		"# a comment",
		"",
		"PLAIN=value # trailing comment",
		"export EXPORTED=yes",
		`DOUBLE="line one\nline \"two\""`,
		"SINGLE='kept # as is'",
		"NOEQUALS",
		" SPACED = padded ",
	}, "\n"))
	got := ParseDotenv(".env")
	want := map[string]string{
		"PLAIN":    "value",
		"EXPORTED": "yes",
		"DOUBLE":   "line one\nline \"two\"",
		"SINGLE":   "kept # as is",
		"SPACED":   "padded",
	}
	if len(got) != len(want) {
		t.Errorf("got %q", got)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	if len(ParseDotenv("missing")) != 0 {
		t.Error("a missing file is empty")
	}
}

func TestSecretReadsEnvironmentThenDotenv(t *testing.T) {
	isolate(t)
	writeDotenv(t, "RESEND_API_KEY=from-dotenv\nGITHUB_APP_ID=dotenv-id\n")
	t.Setenv("GITHUB_APP_ID", "env-id")
	t.Setenv("RESEND_API_KEY", "")
	if v, err := Secret("GITHUB-APP-ID"); err != nil || v != "env-id" {
		t.Errorf("environment first: %q %v", v, err)
	}
	// Unlike settings, an empty variable falls through (appkit's `or`).
	if v, err := Secret("RESEND-API-KEY"); err != nil || v != "from-dotenv" {
		t.Errorf("then .env: %q %v", v, err)
	}
}

func TestSecretWithoutAParameterPrefixSaysHowToSetIt(t *testing.T) {
	isolate(t)
	_, err := Secret("GITHUB-APP-PRIVATE-KEY")
	if err == nil || !strings.Contains(err.Error(), "Set GITHUB_APP_PRIVATE_KEY in .env") ||
		!strings.Contains(err.Error(), "SSM_PARAMETER_PREFIX") {
		t.Errorf("got %v", err)
	}
	if v, err := OptionalSecret("DIGEST-EMAIL-TO"); v != "" || err != nil {
		t.Errorf("optional with no prefix is absent: %q %v", v, err)
	}
}

func TestARequiredSecretMissingFromParameterStoreIsAnError(t *testing.T) {
	isolate(t)
	t.Setenv("SSM_PARAMETER_PREFIX", "/repo-agent/test")
	Reset()
	ParameterGetter = func(context.Context, string) (string, bool, error) { return "", false, nil }
	v, err := Secret("RESEND-API-KEY")
	if err == nil || v != "" || !strings.Contains(err.Error(), "/repo-agent/test/RESEND-API-KEY") {
		t.Fatalf("got %q %v", v, err)
	}
	if strings.Contains(err.Error(), "--value") {
		t.Errorf("a secret on a command line lands in the shell history: %v", err)
	}
	if v, ok := cachedSecret("RESEND-API-KEY"); ok {
		t.Errorf("an absent secret is not cached: %q", v)
	}
}

func TestMultiLineQuotedValues(t *testing.T) {
	isolate(t)
	writeDotenv(t, "KEY=\"-----BEGIN-----\nabc\ndef\n-----END-----\"\nAFTER=1\n"+
		"SINGLE='one\ntwo'\nESCAPED=\"say \\\"hi\\\"\"\nOPEN=\"never closed\n")
	got := ParseDotenv(".env")
	if got["KEY"] != "-----BEGIN-----\nabc\ndef\n-----END-----" || got["AFTER"] != "1" ||
		got["SINGLE"] != "one\ntwo" || got["ESCAPED"] != `say "hi"` || got["OPEN"] != "never closed\n" {
		t.Errorf("got %q", got)
	}
}

func TestSecretFromParameterStoreIsCachedUntilReset(t *testing.T) {
	isolate(t)
	t.Setenv("SSM_PARAMETER_PREFIX", "/repo-agent/test/")
	Reset()
	calls := 0
	ParameterGetter = func(_ context.Context, path string) (string, bool, error) {
		calls++
		if path != "/repo-agent/test/RESEND-API-KEY" {
			t.Errorf("asked for %s", path)
		}
		return "re_stored", true, nil
	}
	for range 2 {
		if v, err := Secret("RESEND-API-KEY"); v != "re_stored" || err != nil {
			t.Errorf("got %q %v", v, err)
		}
	}
	if calls != 1 {
		t.Errorf("Parameter Store was asked %d times", calls)
	}
	Reset()
	if _, err := Secret("RESEND-API-KEY"); err != nil || calls != 2 {
		t.Errorf("after a reset it is read again: %d calls, %v", calls, err)
	}
}

func TestOptionalSecretAbsentIsEmptyButBrokenIsAnError(t *testing.T) {
	isolate(t)
	t.Setenv("SSM_PARAMETER_PREFIX", "/repo-agent/test")
	Reset()
	ParameterGetter = func(_ context.Context, path string) (string, bool, error) {
		if strings.HasSuffix(path, "/DIGEST-EMAIL-TO") {
			return "", false, nil
		}
		return "", false, errors.New("AccessDeniedException")
	}
	if v, err := OptionalSecret("DIGEST-EMAIL-TO"); v != "" || err != nil {
		t.Errorf("absent: %q %v", v, err)
	}
	if _, err := OptionalSecret("DEEPSEEK-API-KEY"); err == nil {
		t.Error("a broken credential must not look like not configured")
	}
	if _, err := Secret("RESEND-API-KEY"); err == nil {
		t.Error("required and broken is an error")
	}
}

// fakeAWS points the SDK at a local server, and away from the developer's own profile.
func fakeAWS(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL": srv.URL, "AWS_REGION": "eu-west-2", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "",
		"AWS_ENDPOINT_URL_SSM": "", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "",
		"AWS_CONFIG_FILE": os.DevNull, "AWS_SHARED_CREDENTIALS_FILE": os.DevNull, "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_SESSION_TOKEN": "",
	} {
		t.Setenv(name, value)
	}
	Reset()
}

func TestParameterGetterReadsADecryptedParameter(t *testing.T) {
	getter := ParameterGetter
	isolate(t)
	status, reply, asked := http.StatusOK, `{"Parameter": {"Value": "123456"}}`, ""
	fakeAWS(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		asked = r.Header.Get("X-Amz-Target") + " " + string(body)
		w.Header().Set("Content-Type", "application/x-amz-json-1.1")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	})
	ctx := context.Background()
	if v, found, err := getter(ctx, "/repo-agent/test/GITHUB-APP-ID"); v != "123456" || !found || err != nil {
		t.Errorf("got %q %v %v", v, found, err)
	}
	for _, want := range []string{"AmazonSSM.GetParameter", `"Name":"/repo-agent/test/GITHUB-APP-ID"`, `"WithDecryption":true`} {
		if !strings.Contains(asked, want) {
			t.Errorf("%s is not in the request: %s", want, asked)
		}
	}
	status, reply = http.StatusBadRequest, `{"__type": "ParameterNotFound"}`
	if _, found, err := getter(ctx, "/x"); found || err != nil {
		t.Errorf("missing: %v %v", found, err)
	}
	reply = `{"__type": "AccessDeniedException"}`
	if _, _, err := getter(ctx, "/x"); err == nil {
		t.Error("denied is an error, not a missing parameter")
	}
}

func TestAnUnusableAWSConfigurationIsAnError(t *testing.T) {
	getter := ParameterGetter
	isolate(t)
	fakeAWS(t, func(http.ResponseWriter, *http.Request) { t.Error("nothing should be asked") })
	t.Setenv("AWS_PROFILE", "missing")
	if _, _, err := getter(context.Background(), "/x"); err == nil {
		t.Error("a profile that does not exist is an error")
	}
}
