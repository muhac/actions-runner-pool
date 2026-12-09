package handlers

import (
	"sync"
	"testing"
	"time"
)

// fakeClock is a settable time source for SetupStates.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClockedStates() (*SetupStates, *fakeClock) {
	clk := newFakeClock()
	s := NewSetupStates()
	s.now = clk.now
	return s, clk
}

func mustIssue(t *testing.T, s *SetupStates) string {
	t.Helper()
	state, err := s.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	return state
}

func TestSetupStates_IssuedStateIsPendingUntilForgotten(t *testing.T) {
	s := NewSetupStates()
	state := mustIssue(t, s)
	if len(state) < 32 {
		t.Fatalf("state %q shorter than 128 bits of hex", state)
	}
	// Checking must not use the state up: a callback whose code exchange
	// failed has to be retryable.
	for i := range 2 {
		if !s.Pending(state) {
			t.Fatalf("Pending check %d of an issued state = false, want true", i+1)
		}
	}
	s.Forget(state)
	if s.Pending(state) {
		t.Fatal("state still pending after Forget")
	}
}

func TestSetupStates_IssuesDistinctStates(t *testing.T) {
	s := NewSetupStates()
	if a, b := mustIssue(t, s), mustIssue(t, s); a == b {
		t.Fatalf("two issued states are equal: %q", a)
	}
}

func TestSetupStates_RejectsStatesItDidNotIssue(t *testing.T) {
	s := NewSetupStates()
	mustIssue(t, s)
	for _, state := range []string{"", "any", "0123456789abcdef0123456789abcdef"} {
		if s.Pending(state) {
			t.Errorf("Pending(%q) = true for a state that was never issued", state)
		}
	}
}

func TestSetupStates_Expiry(t *testing.T) {
	s, clk := newClockedStates()

	fresh := mustIssue(t, s)
	clk.advance(stateCookieTTL - time.Second)
	if !s.Pending(fresh) {
		t.Fatal("state rejected one second before its TTL")
	}

	stale := mustIssue(t, s)
	clk.advance(stateCookieTTL)
	if s.Pending(stale) {
		t.Fatal("state accepted at its TTL, want it expired")
	}
}

// /setup is reachable without authentication, so the table must not grow
// with the number of requests.
func TestSetupStates_BoundedAndEvictsOldest(t *testing.T) {
	s, clk := newClockedStates()

	oldest := mustIssue(t, s)
	for range maxPendingSetupStates - 1 {
		clk.advance(time.Millisecond)
		mustIssue(t, s)
	}
	clk.advance(time.Millisecond)
	newest := mustIssue(t, s)

	if n := len(s.pending); n > maxPendingSetupStates {
		t.Fatalf("pending states = %d, want at most %d", n, maxPendingSetupStates)
	}
	if s.Pending(oldest) {
		t.Error("oldest state survived although the table was full")
	}
	if !s.Pending(newest) {
		t.Error("newest state was not kept")
	}
}

func TestSetupStates_IssueDropsExpiredEntries(t *testing.T) {
	s, clk := newClockedStates()
	for range 10 {
		mustIssue(t, s)
	}
	clk.advance(stateCookieTTL)
	mustIssue(t, s)
	if n := len(s.pending); n != 1 {
		t.Fatalf("pending states = %d after the first ten expired, want 1", n)
	}
}

// A handler wired without a state table must fail closed.
func TestSetupStates_NilReceiver(t *testing.T) {
	var s *SetupStates
	if s.Pending("anything") {
		t.Error("nil SetupStates accepted a state")
	}
	s.Forget("anything") // must not panic
	if _, err := s.Issue(); err == nil {
		t.Error("nil SetupStates issued a state without error")
	}
}

func TestSetupStates_ConcurrentUse(t *testing.T) {
	s := NewSetupStates()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 200 {
				state, err := s.Issue()
				if err != nil {
					t.Errorf("Issue: %v", err)
					return
				}
				if !s.Pending(state) {
					t.Errorf("issued state %q not accepted", state)
					return
				}
				s.Forget(state)
			}
		}()
	}
	wg.Wait()
}
