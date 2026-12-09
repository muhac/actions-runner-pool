package handlers

import (
	"bytes"
	"strings"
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

func mustIssue(t *testing.T, s *SetupStates) string {
	t.Helper()
	state, err := s.Issue()
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	return state
}

func TestSetupStates_IssuedStateStaysValid(t *testing.T) {
	s := NewSetupStates(nil)
	state := mustIssue(t, s)
	// Checking must not use the state up: a callback whose code exchange
	// failed has to be retryable.
	for i := range 2 {
		if !s.Valid(state) {
			t.Fatalf("check %d of an issued state = false, want true", i+1)
		}
	}
}

func TestSetupStates_IssuesDistinctStates(t *testing.T) {
	s := NewSetupStates(nil)
	if a, b := mustIssue(t, s), mustIssue(t, s); a == b {
		t.Fatalf("two issued states are equal: %q", a)
	}
}

// The state travels in a URL query and a cookie value.
func TestSetupStates_StateIsURLAndCookieSafe(t *testing.T) {
	state := mustIssue(t, NewSetupStates(nil))
	const safe = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if strings.Trim(state, safe) != "" {
		t.Fatalf("state %q contains characters outside the URL-safe alphabet", state)
	}
}

func TestSetupStates_RejectsStatesItDidNotIssue(t *testing.T) {
	s := NewSetupStates(nil)
	issued := mustIssue(t, s)
	foreign := mustIssue(t, NewSetupStates(nil))

	// Flip one character at a time: covers the nonce, the expiry and the
	// signature.
	var tampered []string
	for i := range issued {
		c := byte('A')
		if issued[i] == c {
			c = 'B'
		}
		tampered = append(tampered, issued[:i]+string(c)+issued[i+1:])
	}

	rejected := append([]string{
		"",
		"any",
		"0123456789abcdef0123456789abcdef",
		foreign,
		issued[:len(issued)-1],
		issued + "A",
		issued + "=",
		"!" + issued[1:],
	}, tampered...)
	for _, state := range rejected {
		if s.Valid(state) {
			t.Errorf("Valid(%q) = true for a state this server did not issue", state)
		}
	}
}

func TestSetupStates_Expiry(t *testing.T) {
	clk := newFakeClock()
	s := NewSetupStates(nil)
	s.now = clk.now

	state := mustIssue(t, s)
	clk.advance(stateCookieTTL - time.Second)
	if !s.Valid(state) {
		t.Fatal("state rejected one second before its TTL")
	}
	clk.advance(time.Second)
	if s.Valid(state) {
		t.Fatal("state accepted at its TTL, want it expired")
	}
}

// States are signed, not stored, so they outlive the process that issued
// them as long as the key does. A restart in the middle of a setup must not
// strand the App GitHub has already created.
func TestSetupStates_SameKeyAcceptsAcrossInstances(t *testing.T) {
	key := bytes.Repeat([]byte{0x42}, 32)
	before, after := NewSetupStates(key), NewSetupStates(key)
	if !after.Valid(mustIssue(t, before)) {
		t.Fatal("state issued under the same key was rejected by a new instance")
	}
}

func TestSetupStates_DifferentKeysDoNotAcceptEachOther(t *testing.T) {
	a := NewSetupStates(bytes.Repeat([]byte{0x01}, 32))
	b := NewSetupStates(bytes.Repeat([]byte{0x02}, 32))
	if b.Valid(mustIssue(t, a)) {
		t.Fatal("state signed with another key was accepted")
	}
}

// Without a key from the store, each instance must still get its own
// secret rather than a shared or empty one.
func TestSetupStates_NoKeyGeneratesARandomOne(t *testing.T) {
	a, b := NewSetupStates(nil), NewSetupStates([]byte{})
	if b.Valid(mustIssue(t, a)) {
		t.Fatal("two instances created without a key accept each other's states")
	}
}

// /setup is reachable without authentication. Issuing must not cost
// anything a flood could exhaust, nor invalidate states issued earlier.
func TestSetupStates_FloodDoesNotInvalidateEarlierStates(t *testing.T) {
	s := NewSetupStates(nil)
	operator := mustIssue(t, s)
	for range 5000 {
		mustIssue(t, s)
	}
	if !s.Valid(operator) {
		t.Fatal("a state issued before a flood of /setup requests was no longer valid")
	}
}

// A handler wired without a SetupStates must fail closed.
func TestSetupStates_NilReceiver(t *testing.T) {
	var s *SetupStates
	if s.Valid("anything") {
		t.Error("nil SetupStates accepted a state")
	}
	if _, err := s.Issue(); err == nil {
		t.Error("nil SetupStates issued a state without error")
	}
}

func TestSetupStates_ConcurrentUse(t *testing.T) {
	s := NewSetupStates(nil)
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
				if !s.Valid(state) {
					t.Errorf("issued state %q not accepted", state)
					return
				}
			}
		}()
	}
	wg.Wait()
}
