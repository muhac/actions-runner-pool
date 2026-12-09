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
		SetupToken:    flowSetupToken,
	}
	return NewRouter(cfg, st, github.NewClient(cfg), nil, nil)
}

const flowSetupToken = "fedcba9876543210fedcba9876543210"

// startSetup opens the setup link from gharp's log, as the operator would,
// and returns the state cookie the browser would hold, or nil when the
// page did not start a flow.
func startSetup(t *testing.T, h http.Handler) *http.Cookie {
	t.Helper()
	code, ck := getSetup(t, h, "/setup?token="+flowSetupToken)
	if code != http.StatusOK {
		t.Fatalf("GET /setup with the setup token: status=%d", code)
	}
	return ck
}

func getSetup(t *testing.T, h http.Handler, target string) (int, *http.Cookie) {
	t.Helper()
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, target, nil))
	for _, c := range rr.Result().Cookies() {
		if c.Name == "gharp_state" {
			return rr.Code, c
		}
	}
	return rr.Code, nil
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

// The window this closes: on an instance with no App, whoever reached
// /setup first could complete the flow with an App of their own. Without
// the token from the log there is no state to get, and without a state the
// callback refuses.
func TestSetupFlow_FreshInstanceCannotBeClaimedWithoutTheToken(t *testing.T) {
	h, st, conversions := setupFlowRouter(t)

	for _, target := range []string{"/setup", "/setup?token=", "/setup?token=ffffffffffffffffffffffffffffffff"} {
		code, ck := getSetup(t, h, target)
		if code != http.StatusForbidden {
			t.Errorf("GET %s: status=%d want 403", target, code)
		}
		if ck != nil {
			t.Errorf("GET %s: issued state %q without the token", target, ck.Value)
		}
	}

	forged := &http.Cookie{Name: "gharp_state", Value: "any"}
	if code := callback(t, h, "attacker-code", "any", forged); code != http.StatusBadRequest {
		t.Errorf("callback without an issued state: status=%d want 400", code)
	}
	if got := storedApp(t, st); got != nil {
		t.Fatalf("an App was stored without the setup token: %+v", got)
	}
	if n := conversions.Load(); n != 0 {
		t.Errorf("manifest conversions = %d, want 0", n)
	}

	// The operator, holding the token, is not affected.
	ck := startSetup(t, h)
	if code := callback(t, h, "owner-code", ck.Value, ck); code != http.StatusOK {
		t.Fatalf("operator callback: status=%d want 200", code)
	}
}

// After a BASE_URL change the stored App may keep working (http to https,
// for one), so nothing tells the operator that setup is open again. It must
// take the token to replace that App.
func TestSetupFlow_BaseURLChangeNeedsTheTokenToReplaceTheApp(t *testing.T) {
	h, st, conversions := setupFlowRouter(t)
	if err := st.SaveAppConfig(t.Context(), &store.AppConfig{
		AppID: 42, Slug: "owner-app", WebhookSecret: "owner-secret",
		PEM: []byte("OWNER-PEM"), ClientID: "Iv1.owner",
		BaseURL: "http://gharp.example.test",
	}); err != nil {
		t.Fatal(err)
	}

	if code, ck := getSetup(t, h, "/setup"); code != http.StatusForbidden || ck != nil {
		t.Fatalf("GET /setup without the token after a BASE_URL change: status=%d cookie=%v, want 403 and none", code, ck)
	}
	forged := &http.Cookie{Name: "gharp_state", Value: "any"}
	if code := callback(t, h, "attacker-code", "any", forged); code != http.StatusBadRequest {
		t.Errorf("callback without an issued state: status=%d want 400", code)
	}
	if got := storedApp(t, st); got == nil || got.AppID != 42 || string(got.PEM) != "OWNER-PEM" {
		t.Fatalf("stored App replaced without the setup token: %+v", got)
	}
	if n := conversions.Load(); n != 0 {
		t.Errorf("manifest conversions = %d, want 0", n)
	}

	// The documented migration still works for the token holder.
	ck := startSetup(t, h)
	if code := callback(t, h, "attacker-code", ck.Value, ck); code != http.StatusOK {
		t.Fatalf("callback with the token holder's state: status=%d want 200", code)
	}
	if got := storedApp(t, st); got == nil || got.AppID != 666 || got.BaseURL != "https://gharp.example.test" {
		t.Fatalf("App not replaced for the new BASE_URL: %+v", got)
	}
}
