package handlers

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"
)

// maxPendingSetupStates bounds the table: /setup is reachable without
// authentication, so the number of requests must not decide how much
// memory the table holds.
const maxPendingSetupStates = 1024

// SetupStates records the state values /setup has issued, so the callback
// can tell a manifest flow this server started from one the caller made
// up. The cookie alone cannot: the request supplies it together with the
// query parameter it is compared against.
//
// States live in memory only, so a restart in the middle of a setup
// invalidates it: the operator has to reload /setup, and delete the App
// GitHub created for the interrupted attempt.
type SetupStates struct {
	mu      sync.Mutex
	now     func() time.Time
	pending map[string]time.Time // state → expiry
}

// NewSetupStates returns an empty table. The setup and callback handlers
// must share one instance.
func NewSetupStates() *SetupStates {
	return &SetupStates{now: time.Now, pending: make(map[string]time.Time)}
}

// Issue generates a state, records it for stateCookieTTL and returns it.
func (s *SetupStates) Issue() (string, error) {
	if s == nil {
		return "", errors.New("setup state table not configured")
	}
	state, err := randomState()
	if err != nil {
		return "", err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	for k, expiry := range s.pending {
		if !now.Before(expiry) {
			delete(s.pending, k)
		}
	}
	// When full, drop the entry closest to expiry rather than refuse.
	// Refusing would let one burst of /setup requests block every setup
	// for stateCookieTTL; evicting takes a flood sustained for as long as
	// the operator is on GitHub's confirmation page to push their state
	// out. Neither stops a determined flood: that needs /setup itself to
	// be gated.
	for len(s.pending) >= maxPendingSetupStates {
		var oldest string
		var oldestExpiry time.Time
		for k, expiry := range s.pending {
			if oldest == "" || expiry.Before(oldestExpiry) {
				oldest, oldestExpiry = k, expiry
			}
		}
		delete(s.pending, oldest)
	}
	s.pending[state] = now.Add(stateCookieTTL)
	return state, nil
}

// Pending reports whether state was issued by this table and has not
// expired. It leaves the state in place: GitHub has already created the
// App when the callback runs, so a callback that fails after this check
// must be able to retry with the same state.
func (s *SetupStates) Pending(state string) bool {
	if s == nil || state == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	expiry, ok := s.pending[state]
	return ok && s.now().Before(expiry)
}

// Forget drops state once the setup it belongs to has completed.
func (s *SetupStates) Forget(state string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.pending, state)
}

func randomState() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
