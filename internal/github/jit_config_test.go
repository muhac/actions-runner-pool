package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGenerateJITConfig(t *testing.T) {
	labels := []string{"self-hosted", "Windows", "X64", "gharp-ci-job-v1-123-456-1-check-0"}
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.EscapedPath() != "/repos/an%20owner/runner-repo/actions/runners/generate-jitconfig" {
			t.Errorf("request = %s %s", r.Method, r.URL.EscapedPath())
		}
		if r.Header.Get("Authorization") != "Bearer install-token" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect request headers")
		}
		var request struct {
			Name       string   `json:"name"`
			Group      int64    `json:"runner_group_id"`
			Labels     []string `json:"labels"`
			WorkFolder string   `json:"work_folder"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if request.Name != "test-runner" || request.Group != 42 || request.WorkFolder != "_work" || !slices.Equal(request.Labels, labels) {
			t.Errorf("incorrect request body: %+v", request)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"encoded_jit_config":"fake-jit-%d"}`, calls.Add(1))
	}))
	t.Cleanup(srv.Close)
	client := newTestClient(t, srv.URL)
	for i := 1; i <= 2; i++ {
		config, err := client.GenerateJITConfig(context.Background(), "install-token", "an owner", "runner-repo", "test-runner", 42, labels, "_work")
		if err != nil || config != fmt.Sprintf("fake-jit-%d", i) {
			t.Fatalf("call %d did not return a fresh JIT config: %v", i, err)
		}
	}
}

func TestGenerateJITConfigRejectsUnsafeResponses(t *testing.T) {
	const secret = "fake-secret-from-server"
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"forbidden", http.StatusForbidden, `{"message":"` + secret + `"}`},
		{"redirect", http.StatusTemporaryRedirect, secret},
		{"malformed", http.StatusCreated, `{"encoded_jit_config":"` + secret},
		{"trailing garbage", http.StatusCreated, `{"encoded_jit_config":"` + secret + `"} invalid`},
		{"wrong type", http.StatusCreated, `{"encoded_jit_config":{"` + secret + `":true}}`},
		{"missing config", http.StatusCreated, `{"runner":{"name":"r"}}`},
		{"empty config", http.StatusCreated, `{"encoded_jit_config":""}`},
		{"whitespace config", http.StatusCreated, `{"encoded_jit_config":" "}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect/"+secret {
					t.Error("followed a redirect while minting a credential")
				}
				w.Header().Set("Location", "/redirect/"+secret)
				w.WriteHeader(tc.status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			t.Cleanup(srv.Close)
			c := newTestClient(t, srv.URL)
			config, err := c.GenerateJITConfig(context.Background(), "install-token", "owner", "repo", "r", 1, []string{"self-hosted"}, "_work")
			if err == nil || config != "" {
				t.Fatal("unsafe response was accepted")
			}
			if strings.Contains(err.Error(), secret) {
				t.Fatal("response credential escaped into a loggable error")
			}
		})
	}
}

type jitTestTransport func(*http.Request) (*http.Response, error)

func (f jitTestTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type jitTestTimeout struct{}

func (jitTestTimeout) Error() string   { return "fake-secret-in-transport-error" }
func (jitTestTimeout) Timeout() bool   { return true }
func (jitTestTimeout) Temporary() bool { return false }

func TestGenerateJITConfigRedactsTimeout(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"context deadline", fmt.Errorf("fake-secret-in-transport-error: %w", context.DeadlineExceeded)},
		{"network timeout", jitTestTimeout{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := newTestClient(t, "https://example.test/fake-secret-in-url")
			client.http.Transport = jitTestTransport(func(*http.Request) (*http.Response, error) {
				return nil, tc.err
			})
			config, err := client.GenerateJITConfig(t.Context(), "fake-secret-install-token", "owner", "repo", "r", 1, []string{"self-hosted"}, "_work")
			const want = "generate JIT config: request failed: context deadline exceeded"
			if config != "" || !errors.Is(err, context.DeadlineExceeded) || err.Error() != want {
				t.Fatal("timeout was not classified as context.DeadlineExceeded")
			}
		})
	}
}
