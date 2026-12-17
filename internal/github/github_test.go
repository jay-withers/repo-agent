package github

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/jay-withers/repo-agent/internal/fetch"
	"github.com/jay-withers/repo-agent/internal/settings"
)

var (
	keyOnce sync.Once
	key     *rsa.PrivateKey
)

// testKey is generated in process: never a committed PEM.
func testKey(t *testing.T) (*rsa.PrivateKey, string) {
	keyOnce.Do(func() {
		var err error
		if key, err = rsa.GenerateKey(rand.Reader, 2048); err != nil {
			t.Fatal(err)
		}
	})
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	return key, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))
}

func setup(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	k, p := testKey(t)
	t.Chdir(t.TempDir())
	t.Setenv("SSM_PARAMETER_PREFIX", "")
	t.Setenv("GITHUB_APP_ID", "123456")
	t.Setenv("GITHUB_APP_PRIVATE_KEY", p)
	settings.Reset()
	ResetCache()
	restore := fetch.Sleep
	fetch.Sleep = func(time.Duration) {}
	t.Cleanup(func() { settings.Reset(); ResetCache(); fetch.Sleep = restore })
	return k
}

type route func(*http.Request) (int, any)

type fake struct {
	routes map[string]route
	calls  []string
}

func (f *fake) RoundTrip(req *http.Request) (*http.Response, error) {
	f.calls = append(f.calls, req.Method+" "+req.URL.Path)
	for prefix, r := range f.routes {
		if strings.HasPrefix(req.Method+" "+req.URL.Path, prefix) {
			code, body := r(req)
			data, _ := json.Marshal(body)
			return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data)), Header: http.Header{}}, nil
		}
	}
	return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}")), Header: http.Header{}}, nil
}

func ok(body any) route { return func(*http.Request) (int, any) { return 200, body } }

func tokenRoutes(perms map[string]any, expires any) map[string]route {
	return map[string]route{
		"GET /app/installations": ok([]any{map[string]any{"id": 7}}),
		"POST /app/installations/7/access_tokens": func(*http.Request) (int, any) {
			return 201, map[string]any{"token": "ghs_x", "expires_at": expires, "permissions": perms}
		},
	}
}

func TestAppJWTIsSignedByTheAppKeyAndBackdated(t *testing.T) {
	k := setup(t)
	at := time.Unix(1_800_000_000, 0)
	signed, err := AppJWT(at)
	if err != nil {
		t.Fatal(err)
	}
	claims := jwt.MapClaims{}
	_, err = jwt.ParseWithClaims(signed, claims, func(*jwt.Token) (any, error) { return &k.PublicKey, nil },
		jwt.WithValidMethods([]string{"RS256"}), jwt.WithoutClaimsValidation())
	if err != nil {
		t.Fatal(err)
	}
	if claims["iss"] != "123456" || claims["iat"].(float64) != 1_800_000_000-60 || claims["exp"].(float64) != 1_800_000_000+540 {
		t.Errorf("claims %v", claims)
	}
}

func TestAppJWTRejectsABadKey(t *testing.T) {
	setup(t)
	t.Setenv("GITHUB_APP_PRIVATE_KEY", "-----BEGIN NOT A KEY-----")
	settings.Reset()
	if _, err := AppJWT(time.Now()); err == nil || !strings.Contains(err.Error(), "not an RSA PEM") {
		t.Errorf("got %v", err)
	}
	t.Setenv("GITHUB_APP_ID", "")
	settings.Reset()
	if _, err := AppJWT(time.Now()); err == nil {
		t.Error("a missing App id is an error")
	}
}

func TestTokenIsCachedUntilNearExpiry(t *testing.T) {
	setup(t)
	f := &fake{routes: tokenRoutes(map[string]any{"issues": "read"}, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))}
	client := &http.Client{Transport: f}
	for range 3 {
		if tok, err := Token(client); err != nil || tok != "ghs_x" {
			t.Fatalf("got %q %v", tok, err)
		}
	}
	if len(f.calls) != 2 {
		t.Errorf("minted more than once: %v", f.calls)
	}
	if yes, _ := Permitted(client, "issues"); !yes {
		t.Error("issues is granted")
	}
	if yes, _ := Permitted(client, "security_events"); yes {
		t.Error("security_events is not")
	}
	headers, _ := AuthHeaders(client)
	if headers["Authorization"] != "Bearer ghs_x" || headers["X-GitHub-Api-Version"] != "2022-11-28" {
		t.Errorf("headers %v", headers)
	}

	// Two minutes from expiry it mints again.
	now = func() time.Time { return time.Now().Add(59 * time.Minute) }
	t.Cleanup(func() { now = time.Now })
	if _, err := Token(client); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 4 {
		t.Errorf("did not re-mint near expiry: %v", f.calls)
	}
}

func TestUnparseableExpiryAssumesAnHour(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := parseExpiry("tomorrow", from); !got.Equal(from.Add(time.Hour)) {
		t.Errorf("got %v", got)
	}
	if got := parseExpiry(nil, from); !got.Equal(from.Add(time.Hour)) {
		t.Errorf("got %v", got)
	}
	if got := parseExpiry("2026-01-01T05:00:00Z", from); got.Hour() != 5 {
		t.Errorf("got %v", got)
	}
}

func TestInstallationIDNeedsOneInstallation(t *testing.T) {
	setup(t)
	none := &http.Client{Transport: &fake{routes: map[string]route{"GET /app/installations": ok([]any{})}}}
	if _, err := InstallationID(none, "jwt"); err == nil || !strings.Contains(err.Error(), "no installations") {
		t.Errorf("got %v", err)
	}
	two := &http.Client{Transport: &fake{routes: map[string]route{"GET /app/installations": ok([]any{
		map[string]any{"id": 1, "account": map[string]any{"login": "a"}}, map[string]any{"id": 2},
	})}}}
	if id, err := InstallationID(two, "jwt"); err != nil || id != 1 {
		t.Errorf("takes the first: %d %v", id, err)
	}
	noID := &http.Client{Transport: &fake{routes: map[string]route{"GET /app/installations": ok([]any{map[string]any{}})}}}
	if _, err := InstallationID(noID, "jwt"); err == nil {
		t.Error("an installation with no id is an error")
	}
	broken := &http.Client{Transport: &fake{}}
	if _, err := InstallationID(broken, "jwt"); err == nil {
		t.Error("a 404 is an error")
	}
	if _, err := Token(broken); err == nil {
		t.Error("Token reports the failure")
	}
	if _, err := Permitted(broken, "issues"); err == nil {
		t.Error("Permitted reports the failure")
	}
}

func TestTokenWithoutATokenIsAnError(t *testing.T) {
	setup(t)
	routes := tokenRoutes(nil, nil)
	routes["POST /app/installations/7/access_tokens"] = ok(map[string]any{})
	if _, err := Token(&http.Client{Transport: &fake{routes: routes}}); err == nil {
		t.Error("expected an error")
	}
}

func TestInstallationReposPagesByTotalCount(t *testing.T) {
	setup(t)
	page := 0
	routes := tokenRoutes(nil, "2099-01-01T00:00:00Z")
	routes["GET /installation/repositories"] = func(r *http.Request) (int, any) {
		page++
		if r.URL.Query().Get("page") != map[int]string{1: "1", 2: "2"}[page] || r.URL.Query().Get("per_page") != "100" {
			t.Errorf("page %d asked %s", page, r.URL.RawQuery)
		}
		batch := []any{map[string]any{"name": "a"}, "not an object"}
		return 200, map[string]any{"total_count": 2, "repositories": batch}
	}
	repos, err := InstallationRepos(&http.Client{Transport: &fake{routes: routes}})
	if err != nil || len(repos) != 2 || page != 2 {
		t.Errorf("%d repos over %d pages, %v", len(repos), page, err)
	}
}

func TestPerRepoReadsNothingWithoutThePermission(t *testing.T) {
	setup(t)
	f := &fake{routes: tokenRoutes(map[string]any{"metadata": "read"}, "2099-01-01T00:00:00Z")}
	alerts, err := CodeScanningAlerts(&http.Client{Transport: f}, []string{"o/a"})
	if err != nil || len(alerts) != 0 {
		t.Errorf("got %v %v", alerts, err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "code-scanning") {
			t.Errorf("asked anyway: %s", c)
		}
	}
}

func TestPerRepoKeepsUnreadableAsNil(t *testing.T) {
	setup(t)
	routes := tokenRoutes(map[string]any{"issues": "read"}, "2099-01-01T00:00:00Z")
	routes["GET /repos/o/list/issues"] = ok([]any{})
	routes["GET /repos/o/object/issues"] = ok(map[string]any{})
	issues, err := OpenIssues(&http.Client{Transport: &fake{routes: routes}}, []string{"o/list", "o/object", "o/missing"})
	if err != nil {
		t.Fatal(err)
	}
	if issues["o/list"] == nil || len(issues["o/list"]) != 0 {
		t.Errorf("an empty page is a fact: %v", issues["o/list"])
	}
	if issues["o/object"] != nil || issues["o/missing"] != nil {
		t.Errorf("unreadable is nil: %v", issues)
	}
}

// detailRoutes answers every detail query but the ones `refuse` picks, with o1's alias null.
func detailRoutes(batches *[]map[string]any, refuse func(map[string]any) bool) map[string]route {
	routes := tokenRoutes(nil, "2099-01-01T00:00:00Z")
	routes["POST /graphql"] = func(r *http.Request) (int, any) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		vars := body["variables"].(map[string]any)
		if refuse(vars) {
			return 502, map[string]any{}
		}
		*batches = append(*batches, vars)
		data := map[string]any{}
		for k := range vars {
			if strings.HasPrefix(k, "o") && k != "o1" {
				data["r"+k[1:]] = map[string]any{"nameWithOwner": "x"}
			}
		}
		return 200, map[string]any{"data": data}
	}
	return routes
}

var sevenRepos = []string{"own/a", "own/b", "own/c", "own/d", "own/e", "own/f", "own/g"}

func TestRepoDetailsAsksForAtMostThreeRepositoriesARequest(t *testing.T) {
	setup(t)
	var batches []map[string]any
	routes := detailRoutes(&batches, func(map[string]any) bool { return false })
	details := RepoDetails(&http.Client{Transport: &fake{routes: routes}}, sevenRepos)
	if len(batches) != 3 || len(batches[0]) != 6 || len(batches[1]) != 6 || len(batches[2]) != 2 {
		t.Errorf("batches %v", batches)
	}
	if len(details) != 5 || details["own/b"] != nil || details["own/e"] != nil {
		t.Errorf("null aliases are omitted: %v", details)
	}
	// A name is a variable, never part of the document.
	query, vars := DetailQuery([]string{`o/") { evil }`})
	if strings.Contains(query, "evil") || vars["n0"] != `") { evil }` {
		t.Error("the name leaked into the query")
	}
}

func TestAFailedDetailBatchCostsOnlyItsOwnRepositories(t *testing.T) {
	setup(t)
	var batches []map[string]any
	routes := detailRoutes(&batches, func(vars map[string]any) bool { return vars["n0"] == "d" })
	details := RepoDetails(&http.Client{Transport: &fake{routes: routes}}, sevenRepos)
	if got := slices.Sorted(maps.Keys(details)); !slices.Equal(got, []string{"own/a", "own/c", "own/g"}) {
		t.Errorf("got %v", got)
	}
}

func TestCatalogue(t *testing.T) {
	setup(t)
	routes := tokenRoutes(nil, "2099-01-01T00:00:00Z")
	routes["POST /graphql"] = ok(map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{
		"text": "repos = {\n  \"a\" = {\n    code_scanning = true\n  }\n}\n",
	}}}})
	cat := Catalogue(&http.Client{Transport: &fake{routes: routes}})
	if len(cat) != 1 || !cat["a"].CodeScanning {
		t.Errorf("got %v", cat)
	}

	routes["POST /graphql"] = ok(map[string]any{"data": map[string]any{"repository": nil}})
	if Catalogue(&http.Client{Transport: &fake{routes: routes}}) != nil {
		t.Error("no file is nil, not empty")
	}
	routes["POST /graphql"] = func(*http.Request) (int, any) { return 401, map[string]any{} }
	if Catalogue(&http.Client{Transport: &fake{routes: routes}}) != nil {
		t.Error("an unreadable catalogue is nil")
	}
	if Catalogue(&http.Client{Transport: &fake{}}) != nil {
		t.Error("no token is nil")
	}
	t.Setenv("CATALOGUE_REPO", "")
	settings.Reset()
	if Catalogue(&http.Client{Transport: &fake{routes: routes}}) != nil {
		t.Error("switched off is nil")
	}
}

func TestParseCatalogueEntries(t *testing.T) {
	text := `
other = { "x" = {} }
repos = {
  "a" = {
    # "fake" = {
    required_status_checks = [
      { context = "pre-commit / Pre-commit" }, # trailing
      { context = "b" },
    ]
    nested = {
      "notarepo" = {
      }
    }
  }
  "empty" = {
  }
}
"after" = {
}
`
	got := ParseCatalogueEntries(text)
	if len(got) != 2 || len(got["a"].RequiredChecks) != 2 || !got["a"].RequiredChecks["pre-commit / Pre-commit"] || len(got["empty"].RequiredChecks) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestRenovateFreezeReadsThePresetAndFailsQuietly(t *testing.T) {
	setup(t)
	routes := tokenRoutes(nil, "2099-01-01T00:00:00Z")
	var asked map[string]any
	routes["POST /graphql"] = func(req *http.Request) (int, any) {
		var body map[string]any
		_ = json.NewDecoder(req.Body).Decode(&body)
		asked, _ = body["variables"].(map[string]any)
		return 200, map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{
			"text": `{"packageRules": [{"description": "Freeze x", "matchPackageNames": ["x"], "enabled": false}]}`,
		}}}}
	}
	got := RenovateFreeze(&http.Client{Transport: &fake{routes: routes}})
	if got == nil || got.Path != "terraform.json" || len(got.Rules) != 1 || got.Rules[0].What != "x" {
		t.Errorf("got %+v", got)
	}
	if asked["owner"] != "jay-withers" || asked["name"] != "renovate" || asked["path"] != "HEAD:terraform.json" {
		t.Errorf("asked %v", asked)
	}

	routes["POST /graphql"] = ok(map[string]any{"data": map[string]any{"repository": nil}})
	if RenovateFreeze(&http.Client{Transport: &fake{routes: routes}}) != nil {
		t.Error("no file is nil")
	}
	routes["POST /graphql"] = func(*http.Request) (int, any) { return 401, map[string]any{} }
	if RenovateFreeze(&http.Client{Transport: &fake{routes: routes}}) != nil {
		t.Error("unreadable is nil")
	}
	if RenovateFreeze(&http.Client{Transport: &fake{}}) != nil {
		t.Error("no token is nil")
	}
	t.Setenv("FREEZE_REPO", "")
	settings.Reset()
	if RenovateFreeze(&http.Client{Transport: &fake{routes: routes}}) != nil {
		t.Error("switched off is nil")
	}
}

func TestLatestRunsAsksForTheDefaultBranchAndReadsTheRunsList(t *testing.T) {
	setup(t)
	routes := tokenRoutes(map[string]any{"actions": "read"}, "2099-01-01T00:00:00Z")
	routes["GET /repos/o/a/actions/runs"] = func(r *http.Request) (int, any) {
		q := r.URL.Query()
		if q.Get("branch") != "trunk" || q.Get("per_page") != "100" || q.Has("state") {
			t.Errorf("asked %s", r.URL.RawQuery)
		}
		return 200, map[string]any{"total_count": 1, "workflow_runs": []any{map[string]any{"name": "ci-go"}}}
	}
	routes["GET /repos/o/empty/actions/runs"] = ok(map[string]any{"total_count": 0, "workflow_runs": []any{}})
	routes["GET /repos/o/odd/actions/runs"] = ok([]any{})
	runs, err := LatestRuns(&http.Client{Transport: &fake{routes: routes}},
		map[string]string{"o/a": "trunk", "o/empty": "main", "o/odd": "main", "o/missing": "main"})
	if err != nil {
		t.Fatal(err)
	}
	if len(runs["o/a"]) != 1 || runs["o/empty"] == nil || len(runs["o/empty"]) != 0 {
		t.Errorf("got %v", runs)
	}
	if runs["o/odd"] != nil || runs["o/missing"] != nil {
		t.Errorf("unreadable is nil: %v", runs)
	}
}

func TestLatestRunsReadsNothingWithoutTheActionsPermission(t *testing.T) {
	setup(t)
	f := &fake{routes: tokenRoutes(map[string]any{"metadata": "read"}, "2099-01-01T00:00:00Z")}
	runs, err := LatestRuns(&http.Client{Transport: f}, map[string]string{"o/a": "main"})
	if err != nil || len(runs) != 0 {
		t.Errorf("got %v %v", runs, err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "actions/runs") {
			t.Errorf("asked anyway: %s", c)
		}
	}
}

func TestSecurityReadsAskNothingWithoutThePermission(t *testing.T) {
	setup(t)
	f := &fake{routes: tokenRoutes(map[string]any{"metadata": "read", "security_events": "read", "actions": "read"}, "2099-01-01T00:00:00Z")}
	client := &http.Client{Transport: f}
	for _, read := range []func(*http.Client, []string) (map[string][]any, map[string]bool, error){SecretScanningAlerts, DependabotAlerts} {
		if got, _, err := read(client, []string{"o/a"}); err != nil || len(got) != 0 {
			t.Errorf("got %v %v", got, err)
		}
	}
	if got, err := ActionsSecrets(client, []string{"o/a"}); err != nil || len(got) != 0 {
		t.Errorf("got %v %v", got, err)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "/repos/") {
			t.Errorf("asked anyway: %s", c)
		}
	}
}

func TestSecurityReadsAskForOpenAlertsAndNeverForTheSecretItself(t *testing.T) {
	setup(t)
	queries := map[string]string{}
	routes := tokenRoutes(map[string]any{"secret_scanning_alerts": "read", "vulnerability_alerts": "read", "secrets": "read"}, "2099-01-01T00:00:00Z")
	route := func(name string, body any) route {
		return func(r *http.Request) (int, any) { queries[name] = r.URL.RawQuery; return 200, body }
	}
	routes["GET /repos/o/a/secret-scanning/alerts"] = route("secret-scanning", []any{map[string]any{
		"secret_type": "aws_key", "secret_type_display_name": "AWS Key", "created_at": "2026-11-01T00:00:00Z",
		"secret": "AKIA-LEAKED", "html_url": "https://leak",
	}, map[string]any{"secret_type": "custom_pattern"}, "not an object"})
	routes["GET /repos/o/a/dependabot/alerts"] = route("dependabot", []any{map[string]any{
		"created_at": "2026-11-01T00:00:00Z", "dependency": map[string]any{"package": map[string]any{"name": "lodash"}},
		"security_advisory": map[string]any{"ghsa_id": "GHSA-aaaa", "severity": "HIGH"},
	}, "not an object"})
	routes["GET /repos/o/a/actions/secrets"] = route("secrets", map[string]any{"total_count": 1, "secrets": []any{
		map[string]any{"name": "TOKEN", "updated_at": "2025-01-02T00:00:00Z", "created_at": "2024-01-01T00:00:00Z"}, "not an object",
	}})
	client := &http.Client{Transport: &fake{routes: routes}}

	secrets, _, err := SecretScanningAlerts(client, []string{"o/a", "o/off"})
	if err != nil {
		t.Fatal(err)
	}
	got := ParseSecretAlerts(secrets["o/a"])
	if got == nil || len(*got) != 2 || (*got)[0].Type != "AWS Key" || (*got)[0].CreatedAt == nil || (*got)[1].Type != "custom_pattern" {
		t.Fatalf("got %+v", got)
	}
	if queries["secret-scanning"] != "state=open&per_page=100&hide_secret=true" {
		t.Errorf("asked %q", queries["secret-scanning"])
	}
	if ParseSecretAlerts(secrets["o/off"]) != nil {
		t.Error("unreadable is unknown")
	}

	deps, _, err := DependabotAlerts(client, []string{"o/a"})
	if err != nil {
		t.Fatal(err)
	}
	d := ParseDependabotAlerts(deps["o/a"])
	if d == nil || len(*d) != 1 || (*d)[0].Package != "lodash" || (*d)[0].GHSA != "GHSA-aaaa" || (*d)[0].Severity != "high" || (*d)[0].CreatedAt == nil {
		t.Fatalf("got %+v", d)
	}
	// This endpoint pages by cursor and rejects `page`.
	if queries["dependabot"] != "state=open&per_page=100" {
		t.Errorf("asked %q", queries["dependabot"])
	}

	actions, err := ActionsSecrets(client, []string{"o/a", "o/off"})
	if err != nil {
		t.Fatal(err)
	}
	a := ParseActionsSecrets(actions["o/a"])
	if a == nil || len(*a) != 1 || (*a)[0].Name != "TOKEN" || (*a)[0].UpdatedAt.Year() != 2025 {
		t.Fatalf("got %+v", a)
	}
	if queries["secrets"] != "per_page=100" || ParseActionsSecrets(actions["o/off"]) != nil || ParseDependabotAlerts(nil) != nil {
		t.Errorf("asked %q", queries["secrets"])
	}
}

// linked serves cursor pages: `after` picks the page, and every page but the last links the next.
type linked struct {
	pages   int
	host    string
	failAt  int
	queries []string
}

func (l *linked) RoundTrip(req *http.Request) (*http.Response, error) {
	reply := func(code int, link string, body any) (*http.Response, error) {
		data, _ := json.Marshal(body)
		h := http.Header{}
		if link != "" {
			h.Set("Link", link)
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(bytes.NewReader(data)), Header: h}, nil
	}
	switch {
	case req.URL.Path == "/app/installations":
		return reply(200, "", []any{map[string]any{"id": 7}})
	case req.Method == "POST":
		return reply(201, "", map[string]any{"token": "ghs_x", "expires_at": "2099-01-01T00:00:00Z",
			"permissions": map[string]any{"secret_scanning_alerts": "read", "vulnerability_alerts": "read"}})
	}
	if req.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("the token was sent to %s", req.URL.Host)
	}
	l.queries = append(l.queries, req.URL.RawQuery)
	n, _ := strconv.Atoi(req.URL.Query().Get("after"))
	if l.failAt > 0 && n == l.failAt {
		return reply(404, "", map[string]any{})
	}
	link := ""
	if n+1 < l.pages {
		link = fmt.Sprintf(`<https://%s/repositories/1/x?per_page=100&after=%d>; rel="next", <https://%s/x>; rel="first"`, l.host, n+1, l.host)
	}
	return reply(200, link, []any{map[string]any{"number": n}})
}

func TestAlertReadsFollowTheNextLinkUpToACap(t *testing.T) {
	reads := map[string]func(*http.Client, []string) (map[string][]any, map[string]bool, error){
		"dependabot": DependabotAlerts, "secret scanning": SecretScanningAlerts,
	}
	for name, read := range reads {
		for _, c := range []struct {
			pages, failAt, want int
			more                bool
		}{{1, 0, 1, false}, {3, 0, 3, false}, {10, 0, 10, false}, {12, 0, 10, true}, {3, 2, 2, true}} {
			setup(t)
			l := &linked{pages: c.pages, failAt: c.failAt, host: "elsewhere.example"}
			got, more, err := read(&http.Client{Transport: l}, []string{"o/a"})
			if err != nil || len(got["o/a"]) != c.want || more["o/a"] != c.more {
				t.Errorf("%s %+v: %d alerts, more %v, %v", name, c, len(got["o/a"]), more["o/a"], err)
			}
			for _, q := range l.queries {
				if !strings.HasPrefix(q, "state=open&per_page=100") || (name == "secret scanning") != strings.Contains(q, "hide_secret=true") {
					t.Errorf("%s asked %q", name, q)
				}
			}
		}
	}
}
