package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"time"
)

const (
	setupStateNonceLen   = 16
	setupStatePayloadLen = setupStateNonceLen + 8 // nonce + expiry (unix seconds)
)

// SetupStates issues the state values /setup hands out and tells the
// callback whether a state is one this server issued. The cookie alone
// cannot: the request supplies it together with the query parameter it is
// compared against.
//
// A state is a random nonce and an expiry, signed with a server-side key.
// Nothing is stored per state. /setup is reachable without authentication,
// so a table of issued states would be something its callers could fill up
// or evict from, breaking a setup in progress.
//
// States are therefore not single-use: one stays valid until it expires,
// which lets a callback that failed after GitHub created the App be
// retried. Reuse after setup is refused by the configured-App check in the
// callback, not here.
type SetupStates struct {
	key []byte
	now func() time.Time
}

// NewSetupStates returns a SetupStates that signs with key. The setup and
// callback handlers must share one instance. An empty key is replaced by a
// random one, which makes issued states die with the process.
func NewSetupStates(key []byte) *SetupStates {
	if len(key) == 0 {
		key = make([]byte, sha256.Size)
		// crypto/rand.Read does not fail on supported platforms; a
		// predictable key would let anyone mint states, so do not run
		// with one.
		if _, err := rand.Read(key); err != nil {
			panic("handlers: generate setup state key: " + err.Error())
		}
	}
	return &SetupStates{key: append([]byte(nil), key...), now: time.Now}
}

// Issue returns a new state, valid for stateCookieTTL.
func (s *SetupStates) Issue() (string, error) {
	if s == nil {
		return "", errors.New("setup states not configured")
	}
	payload := make([]byte, setupStatePayloadLen)
	if _, err := rand.Read(payload[:setupStateNonceLen]); err != nil {
		return "", err
	}
	expiry := s.now().Add(stateCookieTTL).Unix()
	binary.BigEndian.PutUint64(payload[setupStateNonceLen:], uint64(expiry))
	return base64.RawURLEncoding.EncodeToString(append(payload, s.sign(payload)...)), nil
}

// Valid reports whether state was issued by a SetupStates holding the same
// key and has not expired.
func (s *SetupStates) Valid(state string) bool {
	if s == nil {
		return false
	}
	// Strict rejects encodings whose trailing bits are not zero, so every
	// accepted state has exactly one spelling.
	raw, err := base64.RawURLEncoding.Strict().DecodeString(state)
	if err != nil || len(raw) != setupStatePayloadLen+sha256.Size {
		return false
	}
	payload, sig := raw[:setupStatePayloadLen], raw[setupStatePayloadLen:]
	if !hmac.Equal(sig, s.sign(payload)) {
		return false
	}
	expiry := int64(binary.BigEndian.Uint64(payload[setupStateNonceLen:]))
	return s.now().Unix() < expiry
}

func (s *SetupStates) sign(payload []byte) []byte {
	mac := hmac.New(sha256.New, s.key)
	mac.Write(payload)
	return mac.Sum(nil)
}
