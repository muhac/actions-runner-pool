package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/github"
	"github.com/muhac/actions-runner-pool/internal/store"
)

// fakeManifestAPI stands in for GitHub's manifest conversion endpoint. It
// returns a different App for every code, the way GitHub hands back
// whichever App the code belongs to, and counts the exchanges.
func fakeManifestAPI(t *testing.T) (baseURL string, conversions *atomic.Int32) {
	t.Helper()
	conversions = &atomic.Int32{}
	apps := map[string]string{
		"owner-code":    `{"id":42,"slug":"owner-app","webhook_secret":"owner-secret","pem":"OWNER-PEM","client_id":"Iv1.owner","client_secret":"owner-client"}`,
		"attacker-code": `{"id":666,"slug":"attacker-app","webhook_secret":"attacker-secret","pem":"ATTACKER-PEM","client_id":"Iv1.attacker","client_secret":"attacker-client"}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/app-manifests/"), "/conversions")
		body, ok := apps[code]
		if !ok || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		conversions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv.URL, conversions
}

func setupFlowRouter(t *testing.T) (http.Handler, *store.SQLite, *atomic.Int32) {
	t.Helper()
	st, err := store.OpenSQLite("file:" + t.TempDir() + "/setup.db?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	apiBase, conversions := fakeManifestAPI(t)
	return bootRouter(t, st, apiBase), st, conversions
}

// bootRouter builds a router the way main() does for one process lifetime:
// the setup state key comes from the store.
func bootRouter(t *testing.T, st *store.SQLite, apiBase string) http.Handler {
	t.Helper()
	key, err := st.GetOrCreateSetupStateKey(t.Context())
	if err != nil {
		t.Fatalf("setup state key: %v", err)
	}
	cfg := &config.Config{
		BaseURL:       "https://gharp.example.test",
		GitHubAPIBase: apiBase,
		SetupStateKey: key,
	}
	return NewRouter(cfg, st, github.NewClient(cfg), nil, nil)
}

// startSetup opens /setup and returns the state cookie the browser would
// hold, or nil when the page did not start a flow.
func startSetup(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/setup", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /setup: status=%d body=%s", rr.Code, rr.Body.String())
	}
	for _, c := range rr.Result().Cookies() {
		if c.Name == "gharp_state" {
			return c
		}
	}
	return nil
}

func callback(t *testing.T, h http.Handler, code, state string, cookie *http.Cookie) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/github/app/callback?code="+code+"&state="+state, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code
}

func storedApp(t *testing.T, st *store.SQLite) *store.AppConfig {
	t.Helper()
	got, err := st.GetAppConfig(t.Context())
	if err != nil {
		t.Fatalf("GetAppConfig: %v", err)
	}
	return got
}

// The manifest flow through the real router and sqlite: the state /setup
// issues is the one the callback accepts, which only holds if the router
// hands both handlers the same state table.
func TestSetupFlow_StoresTheAppCreatedThroughSetup(t *testing.T) {
	h, st, conversions := setupFlowRouter(t)

	ck := startSetup(t, h)
	if ck == nil {
		t.Fatal("GET /setup on a fresh instance set no state cookie")
	}
	if code := callback(t, h, "owner-code", ck.Value, ck); code != http.StatusOK {
		t.Fatalf("callback: status=%d want 200", code)
	}

	got := storedApp(t, st)
	if got == nil || got.AppID != 42 || got.Slug != "owner-app" || string(got.PEM) != "OWNER-PEM" {
		t.Fatalf("stored App = %+v, want the one created through /setup", got)
	}
	if got.BaseURL != "https://gharp.example.test" {
		t.Errorf("stored base_url = %q", got.BaseURL)
	}
	if n := conversions.Load(); n != 1 {
		t.Errorf("manifest conversions = %d, want 1", n)
	}
}

// The reported takeover, end to end: once setup is complete no request can
// swap in another App, whether it invents its state, replays the one the
// owner used, or asks /setup for a new one.
func TestSetupFlow_InstalledAppCannotBeReplaced(t *testing.T) {
	h, st, conversions := setupFlowRouter(t)

	ownerCk := startSetup(t, h)
	if code := callback(t, h, "owner-code", ownerCk.Value, ownerCk); code != http.StatusOK {
		t.Fatalf("owner callback: status=%d want 200", code)
	}

	forged := &http.Cookie{Name: "gharp_state", Value: "any"}
	if code := callback(t, h, "attacker-code", "any", forged); code != http.StatusConflict {
		t.Errorf("forged state: status=%d want 409", code)
	}
	if code := callback(t, h, "attacker-code", ownerCk.Value, ownerCk); code != http.StatusConflict {
		t.Errorf("replayed owner state: status=%d want 409", code)
	}
	if ck := startSetup(t, h); ck != nil {
		t.Errorf("GET /setup issued state %q although an App is configured", ck.Value)
	}

	got := storedApp(t, st)
	if got == nil || got.AppID != 42 || got.Slug != "owner-app" ||
		string(got.PEM) != "OWNER-PEM" || got.WebhookSecret != "owner-secret" {
		t.Fatalf("installed App was replaced: %+v", got)
	}
	if n := conversions.Load(); n != 1 {
		t.Errorf("manifest conversions = %d, want 1 (attacker codes must not be exchanged)", n)
	}
}

// GitHub has already created the App when the callback arrives. A restart
// between /setup and the callback must not invalidate the flow, or that
// App is stranded with credentials nobody can fetch.
func TestSetupFlow_SurvivesRestartBetweenSetupAndCallback(t *testing.T) {
	st, err := store.OpenSQLite("file:" + t.TempDir() + "/restart.db?_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	apiBase, _ := fakeManifestAPI(t)

	ck := startSetup(t, bootRouter(t, st, apiBase))
	if ck == nil {
		t.Fatal("GET /setup set no state cookie")
	}

	restarted := bootRouter(t, st, apiBase)
	if code := callback(t, restarted, "owner-code", ck.Value, ck); code != http.StatusOK {
		t.Fatalf("callback after restart: status=%d want 200", code)
	}
	if got := storedApp(t, st); got == nil || got.AppID != 42 {
		t.Fatalf("stored App = %+v, want the one created through /setup", got)
	}
}

// Unauthenticated /setup requests must not be able to break a setup that
// is in progress.
func TestSetupFlow_FloodOfSetupRequestsDoesNotBreakPendingSetup(t *testing.T) {
	h, st, _ := setupFlowRouter(t)

	ck := startSetup(t, h)
	for range 2000 {
		startSetup(t, h)
	}

	if code := callback(t, h, "owner-code", ck.Value, ck); code != http.StatusOK {
		t.Fatalf("callback after flood: status=%d want 200", code)
	}
	if got := storedApp(t, st); got == nil || got.AppID != 42 {
		t.Fatalf("stored App = %+v, want the one created through /setup", got)
	}
}

// Before setup is complete, a request still needs a state that /setup
// issued; agreeing query and cookie values are not enough.
func TestSetupFlow_FreshInstanceRejectsStateItDidNotIssue(t *testing.T) {
	h, st, conversions := setupFlowRouter(t)
	startSetup(t, h) // a flow is in progress, but it is not the caller's

	forged := &http.Cookie{Name: "gharp_state", Value: "any"}
	if code := callback(t, h, "attacker-code", "any", forged); code != http.StatusBadRequest {
		t.Fatalf("forged state: status=%d want 400", code)
	}
	if got := storedApp(t, st); got != nil {
		t.Fatalf("an App was stored from a forged state: %+v", got)
	}
	if n := conversions.Load(); n != 0 {
		t.Errorf("manifest conversions = %d, want 0", n)
	}
}
