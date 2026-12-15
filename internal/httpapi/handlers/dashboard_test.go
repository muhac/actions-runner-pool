package handlers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/muhac/actions-runner-pool/internal/config"
)

func TestDashboard_RendersPageShell(t *testing.T) {
	h := &DashboardHandler{}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	h.Get(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type = %q, want text/html", ct)
	}
	body := rr.Body.String()
	for _, want := range []string{
		`id="app"`,
		`id="authForm"`,
		`type="submit"`,
		`authForm.addEventListener("submit"`,
		`/stats`,
		`/jobs`,
		`sessionStorage`,
		`retry`,
		`cancel`,
		`Rotate credentials`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard body missing %q", want)
		}
	}
}

// Render the disabled state before the operator enters a secret.
func TestDashboard_ReadonlyBannerWhenFlagOff(t *testing.T) {
	h := &DashboardHandler{Cfg: &config.Config{AllowAdminEdit: false}}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	h.Get(rr, req)

	body := rr.Body.String()
	if !strings.Contains(body, "Admin writes are disabled") {
		t.Fatalf("expected read-only banner; body=%q", body[:min(400, len(body))])
	}
	if !strings.Contains(body, `ALLOW_ADMIN_EDIT=true`) {
		t.Fatal("banner should mention ALLOW_ADMIN_EDIT=true")
	}
	if strings.Count(body, `type="submit" disabled`) < 3 {
		t.Fatalf("expected 3 disabled rotate buttons, got body=%q", body[strings.Index(body, "Rotate credentials"):min(len(body), strings.Index(body, "Rotate credentials")+2000)])
	}
	if !strings.Contains(body, `const allowAdminEdit = false`) {
		t.Fatal("JS allowAdminEdit flag should be false")
	}
	if strings.Contains(body, "<th>Actions</th>") {
		t.Fatal("Actions column header should be hidden when writes are disabled")
	}
	if !strings.Contains(body, `data-readonly="true"`) {
		t.Fatal("Admin button should be tagged read-only when writes are disabled")
	}
}

func TestDashboard_NoBannerWhenFlagOn(t *testing.T) {
	h := &DashboardHandler{Cfg: writableCfg()}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	h.Get(rr, req)

	body := rr.Body.String()
	if !strings.Contains(body, "<th>Actions</th>") {
		t.Fatal("Actions column header should render when writes are enabled")
	}
	if strings.Contains(body, "Admin writes are disabled") {
		t.Fatal("read-only banner should not render when flag is on")
	}
	if strings.Contains(body, `type="submit" disabled`) {
		t.Fatal("rotate buttons should not be disabled when flag is on")
	}
	if !strings.Contains(body, `const allowAdminEdit = true`) {
		t.Fatal("JS allowAdminEdit flag should be true")
	}
}
