package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/muhac/actions-runner-pool/internal/config"
	"github.com/muhac/actions-runner-pool/internal/store"
)

const testAdminToken = "test-admin-token"

var adminAuth = map[string]string{"Authorization": "Bearer " + testAdminToken}

func writableCfg() *config.Config {
	return &config.Config{AllowAdminEdit: true, AdminToken: testAdminToken}
}

func authorize(req *http.Request) *http.Request {
	req.Header.Set("Authorization", "Bearer "+testAdminToken)
	return req
}

// ALLOW_ADMIN_EDIT without ADMIN_TOKEN used to leave every write open to
// anyone who could reach the server.
func TestJobs_Writes_RefusedWithoutAdminToken(t *testing.T) {
	st := &jobsStore{jobsByID: map[int64]*store.Job{
		7: {ID: 7, Status: "pending"},
		9: {ID: 9, Status: "completed"},
	}}
	h := &JobsHandler{Cfg: &config.Config{AllowAdminEdit: true}, Store: st}

	cases := []struct {
		name, id string
		call     func(http.ResponseWriter, *http.Request)
	}{
		{"retry", "9", h.Retry},
		{"cancel", "7", h.Cancel},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/jobs/"+tc.id+"/"+tc.name, nil)
			req.SetPathValue("job_id", tc.id)
			rr := httptest.NewRecorder()
			tc.call(rr, req)

			if rr.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rr.Code)
			}
			if !strings.Contains(rr.Body.String(), "ADMIN_TOKEN") {
				t.Errorf("body %q does not say ADMIN_TOKEN is what is missing", rr.Body.String())
			}
		})
	}
	if st.retryCalls != 0 || st.cancelCalls != 0 {
		t.Fatalf("store was written: retry=%d cancel=%d", st.retryCalls, st.cancelCalls)
	}
}

func TestAppConfig_Patch_RefusedWithoutAdminToken(t *testing.T) {
	st := seededStore(t, generatePEM(t))
	h := newRotateHandler(&config.Config{AllowAdminEdit: true}, st)

	rr := doPatch(t, h, `{"webhook_secret":"abcdefghij1234567890"}`, nil)
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status=%d want 403, body=%s", rr.Code, rr.Body.String())
	}
	if !strings.Contains(rr.Body.String(), "ADMIN_TOKEN") {
		t.Errorf("body %q does not say ADMIN_TOKEN is what is missing", rr.Body.String())
	}
	if st.totalWrites() != 0 {
		t.Fatalf("store write applied despite forbidden (totalWrites=%d)", st.totalWrites())
	}
}

func TestDashboard_ReadonlyWhenFlagOnWithoutAdminToken(t *testing.T) {
	h := &DashboardHandler{Cfg: &config.Config{AllowAdminEdit: true}}

	rr := httptest.NewRecorder()
	h.Get(rr, httptest.NewRequest(http.MethodGet, "/", nil))

	body := rr.Body.String()
	start := strings.Index(body, `class="readonly-banner"`)
	if start < 0 {
		t.Fatal("expected the read-only banner")
	}
	banner := body[start : start+strings.Index(body[start:], "</div>")]
	if !strings.Contains(banner, "ADMIN_TOKEN") {
		t.Errorf("banner %q does not say ADMIN_TOKEN is what is missing", banner)
	}
	if strings.Count(body, `type="submit" disabled`) < 3 {
		t.Error("rotate buttons should be disabled")
	}
	if !strings.Contains(body, `const allowAdminEdit = false`) {
		t.Error("JS allowAdminEdit flag should be false")
	}
	if strings.Contains(body, "<th>Actions</th>") {
		t.Error("Actions column should be hidden")
	}
}
