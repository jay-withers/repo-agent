package state

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jay-withers/repo-agent/internal/model"
	"github.com/jay-withers/repo-agent/internal/settings"
)

var day = time.Date(2026, 11, 29, 18, 0, 0, 0, time.UTC)

func f(repo, check string) model.Finding {
	return model.Finding{Repo: repo, Check: check, Severity: "low", Title: check + " title"}
}

func TestFindingIDIsTheFirstTwelveOfSha256(t *testing.T) {
	// sha256("o/a:hygiene.no_readme"), as the Python computed it.
	if id := f("o/a", "hygiene.no_readme").ID(); id != "1885f6c1129b" {
		t.Errorf("got %s", id)
	}
}

func TestReconcile(t *testing.T) {
	model.Now = func() time.Time { return day }
	t.Cleanup(func() { model.Now = func() time.Time { return time.Now().UTC() } })
	kept, fresh, held, expired := f("o/a", "kept"), f("o/a", "fresh"), f("o/a", "held"), f("o/a", "expired")
	gone := KnownFinding{FirstSeen: "2026-01-01", Repo: "o/z", Check: "gone", Title: "gone"}
	prior := State{
		Findings: map[string]KnownFinding{
			kept.ID():      {FirstSeen: "2026-10-01"},
			"zzzzzzzzzzzz": gone,
		},
		Suppressed: map[string]Suppression{
			held.ID():     {Reason: "ok", Until: model.Ptr("2026-11-29")},
			expired.ID():  {Reason: "ok", Until: model.Ptr("2026-11-28")},
			"orphan00000": {Reason: "nothing found"},
		},
	}
	r := Reconcile(prior, []model.Finding{kept, fresh, held, expired}, func(KnownFinding) bool { return false }, day)
	if len(r.Findings) != 3 || len(r.Suppressed) != 1 || r.Suppressed[0].Check != "held" {
		t.Fatalf("reported %v, held %v", r.Findings, r.Suppressed)
	}
	if r.Findings[0].IsNew || r.Findings[0].FirstSeen != "2026-10-01" || !r.Findings[1].IsNew || r.Findings[1].FirstSeen != "2026-11-29" {
		t.Errorf("annotations %+v", r.Findings)
	}
	if len(r.New()) != 2 {
		t.Errorf("new %v", r.New())
	}
	if len(r.Resolved) != 1 || r.Resolved[0] != gone {
		t.Errorf("resolved %v", r.Resolved)
	}
	if _, ok := r.State.Suppressed[held.ID()]; !ok || len(r.State.Suppressed) != 1 {
		t.Errorf("expired and orphaned suppressions are dropped: %v", r.State.Suppressed)
	}
	if len(r.State.Findings) != 4 || *r.State.LastRun != "2026-11-29T18:00:00+00:00" {
		t.Errorf("carried %v, last run %v", r.State.Findings, *r.State.LastRun)
	}
}

func TestAnUnparseableExpiryExpires(t *testing.T) {
	if (Suppression{Until: model.Ptr("next week")}).Active(day) {
		t.Error("a typo must not suppress for ever")
	}
	if !(Suppression{Until: model.Ptr("20261129")}).Active(day) || !(Suppression{}).Active(day) {
		t.Error("compact dates and no expiry are active")
	}
}

func TestJSONRoundTrip(t *testing.T) {
	s := Empty()
	s.LastRun = model.Ptr("2026-11-29T18:00:00+00:00")
	s.Findings["b"] = KnownFinding{FirstSeen: "2026-01-01", Repo: "o/b", Check: "c", Title: "ü"}
	s.Findings["a"] = KnownFinding{FirstSeen: "2026-01-02"}
	s.Suppressed["a"] = Suppression{Reason: "why", Added: "2026-01-03"}
	text := s.ToJSON()
	if !strings.HasPrefix(text, "{\n  \"version\": 1,\n  \"last_run\": \"2026-11-29T18:00:00+00:00\",\n  \"findings\": {\n    \"a\":") ||
		!strings.Contains(text, "\"title\": \"\\u00fc\"") || !strings.Contains(text, `"until": null`) {
		t.Errorf("not the Python's shape:\n%s", text)
	}
	back, err := FromJSON([]byte(text))
	if err != nil || back.Findings["b"] != s.Findings["b"] || back.Suppressed["a"].Reason != "why" || *back.LastRun != *s.LastRun {
		t.Errorf("round trip: %+v %v", back, err)
	}
	if Empty().ToJSON() != "{\n  \"version\": 1,\n  \"last_run\": null,\n  \"findings\": {},\n  \"suppressed\": {}\n}" {
		t.Errorf("empty: %s", Empty().ToJSON())
	}
}

func TestFromJSONTolerance(t *testing.T) {
	s, err := FromJSON([]byte(`{"findings": {"x": {"repo": "no first_seen"}, "y": {"first_seen": "2026-01-01", "extra": 1}},
		"suppressed": {"z": {"reason": "r", "until": 20261231}, "w": null}}`))
	if err != nil || len(s.Findings) != 1 || *s.Suppressed["z"].Until != "20261231" || len(s.Suppressed) != 1 {
		t.Errorf("got %+v %v", s, err)
	}
	// A hand edit costs a field, never the document (which the next scan
	// would overwrite, losing every suppression).
	kept, err := FromJSON([]byte(`{"version": 1.0, "suppressed": {"a": {"until": null}, "b": {"reason": null}}}`))
	if err != nil || len(kept.Suppressed) != 2 {
		t.Errorf("got %+v %v", kept, err)
	}
	for _, bad := range []string{`not json`, `{"version": 2}`, `{"version": 1.5}`, `{"version": "one"}`} {
		if _, err := FromJSON([]byte(bad)); err == nil {
			t.Errorf("%s should be refused", bad)
		}
	}
}

type fakeStore struct {
	data     []byte
	found    bool
	readErr  error
	writeErr error
	written  []byte
}

func (s *fakeStore) Read(context.Context) ([]byte, bool, error) { return s.data, s.found, s.readErr }
func (s *fakeStore) Write(_ context.Context, d []byte) error {
	s.written = d
	return s.writeErr
}

func useStore(t *testing.T, s Store, err error) {
	restore := DefaultStore
	t.Cleanup(func() { DefaultStore = restore })
	DefaultStore = func() (Store, error) { return s, err }
}

func TestLoadTellsAbsentStateFromUnreadableState(t *testing.T) {
	denied := errors.New("denied")
	for name, tc := range map[string]struct {
		store    Store
		storeErr error
		fails    bool
		exists   bool
	}{
		"history off":  {},
		"missing":      {store: &fakeStore{}},
		"read error":   {store: &fakeStore{readErr: denied}, fails: true},
		"unreadable":   {store: &fakeStore{data: []byte("{"), found: true}, fails: true, exists: true},
		"broken store": {storeErr: denied, fails: true},
	} {
		useStore(t, tc.store, tc.storeErr)
		s, err := Load()
		if (err != nil) != tc.fails || s.Findings == nil || len(s.Findings) != 0 {
			t.Errorf("%s: %+v %v", name, s, err)
		}
		exists, err := Exists()
		if exists != tc.exists || (err != nil) != (tc.fails && !tc.exists) {
			t.Errorf("%s: exists %v %v", name, exists, err)
		}
	}
	useStore(t, &fakeStore{data: []byte(`{"findings": {"a": {"first_seen": "2026-01-01"}}}`), found: true}, nil)
	if s, err := Load(); err != nil || len(s.Findings) != 1 {
		t.Errorf("got %+v %v", s, err)
	}
}

func TestSaveReportsWhetherItLanded(t *testing.T) {
	store := &fakeStore{}
	useStore(t, store, nil)
	if err := Save(Empty()); err != nil || !bytes.HasPrefix(store.written, []byte("{\n  \"version\": 1")) {
		t.Errorf("save: %v", err)
	}
	denied := errors.New("denied")
	useStore(t, &fakeStore{writeErr: denied}, nil)
	if err := Save(Empty()); !errors.Is(err, denied) {
		t.Errorf("a failed write: %v", err)
	}
	useStore(t, nil, nil)
	if err := Save(Empty()); !errors.Is(err, ErrNoStore) {
		t.Errorf("no store: %v", err)
	}
	useStore(t, nil, denied)
	if err := Save(Empty()); !errors.Is(err, denied) {
		t.Errorf("a broken store: %v", err)
	}
}

func TestTheDocumentSavedInAzureStillLoads(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "full", "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := FromJSON(raw)
	if err != nil || len(s.Findings) == 0 || len(s.Suppressed) == 0 || s.ToJSON() != string(raw) {
		t.Errorf("%d findings, %d suppressions, %v", len(s.Findings), len(s.Suppressed), err)
	}
}

func TestHistoryIsOffWithoutATable(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("STATE_TABLE", "")
	settings.Reset()
	t.Cleanup(settings.Reset)
	if s, err := DefaultStore(); s != nil || err != nil {
		t.Errorf("got %v %v", s, err)
	}
}

// fakeAWS points the SDK at a local server, and away from the developer's own profile.
func fakeAWS(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	t.Chdir(t.TempDir())
	for name, value := range map[string]string{
		"AWS_ENDPOINT_URL": srv.URL, "AWS_REGION": "eu-west-2", "AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "",
		"AWS_ENDPOINT_URL_DYNAMODB": "", "AWS_IGNORE_CONFIGURED_ENDPOINT_URLS": "",
		"AWS_CONFIG_FILE": os.DevNull, "AWS_SHARED_CREDENTIALS_FILE": os.DevNull, "AWS_EC2_METADATA_DISABLED": "true",
		"AWS_ACCESS_KEY_ID": "test", "AWS_SECRET_ACCESS_KEY": "test", "AWS_SESSION_TOKEN": "",
		"STATE_TABLE": "repo-agent-test",
	} {
		t.Setenv(name, value)
	}
	settings.Reset()
	t.Cleanup(settings.Reset)
}

func TestTheStateIsOneItemInTheTable(t *testing.T) {
	var item json.RawMessage
	reply := ""
	fakeAWS(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			TableName      string
			Key            json.RawMessage
			ConsistentRead bool
			Item           json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.TableName != "repo-agent-test" {
			t.Errorf("request for %q: %v", in.TableName, err)
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		switch target := r.Header.Get("X-Amz-Target"); {
		case reply != "":
			if strings.Contains(reply, "__type") {
				w.WriteHeader(http.StatusBadRequest)
			}
			_, _ = w.Write([]byte(reply))
		case strings.HasSuffix(target, ".PutItem"):
			item = in.Item
			_, _ = w.Write([]byte("{}"))
		case strings.HasSuffix(target, ".GetItem"):
			if !in.ConsistentRead || string(in.Key) != `{"id":{"S":"state"}}` {
				t.Errorf("read %s, consistent %v", in.Key, in.ConsistentRead)
			}
			if item == nil {
				_, _ = w.Write([]byte("{}"))
				return
			}
			_, _ = w.Write([]byte(`{"Item": ` + string(item) + `}`))
		default:
			t.Errorf("unexpected %s", target)
		}
	})
	store, err := DefaultStore()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, found, err := store.Read(ctx); found || err != nil {
		t.Errorf("no item is no state yet: %v %v", found, err)
	}

	s := Empty()
	s.Findings["a"] = KnownFinding{FirstSeen: "2026-01-01", Title: "ü"}
	if err := Save(s); err != nil {
		t.Fatal(err)
	}
	var saved map[string]map[string]string
	if err := json.Unmarshal(item, &saved); err != nil || saved["id"]["S"] != "state" || saved["document"]["S"] != s.ToJSON() {
		t.Errorf("item %s: %v", item, err)
	}
	if got, err := Load(); err != nil || got.Findings["a"] != s.Findings["a"] {
		t.Errorf("loaded %+v %v", got, err)
	}

	for _, broken := range []string{
		`{"__type": "AccessDeniedException"}`, `{"__type": "ResourceNotFoundException"}`,
		`{"Item": {"id": {"S": "state"}, "document": {"N": "1"}}}`,
	} {
		reply = broken
		if _, _, err := store.Read(ctx); err == nil {
			t.Errorf("%s should be an error, not a missing document", broken)
		}
	}
	reply = `{"__type": "AccessDeniedException"}`
	if Save(s) == nil {
		t.Error("a denied write is an error")
	}
}

func TestAnUnusableAWSConfigurationIsAnError(t *testing.T) {
	fakeAWS(t, func(http.ResponseWriter, *http.Request) { t.Error("nothing should be asked") })
	t.Setenv("AWS_PROFILE", "missing")
	if _, err := DefaultStore(); err == nil {
		t.Error("a profile that does not exist is an error")
	}
}
