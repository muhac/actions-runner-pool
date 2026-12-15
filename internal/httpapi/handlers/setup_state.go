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

// SetupStates signs a nonce and expiry so callbacks can be verified without
// storing each state. A valid state can be reused until expiry, but the
// callback refuses to replace an App configured for the current URL.
type SetupStates struct {
	key []byte
	now func() time.Time
}

// NewSetupStates uses a process-local key if none is supplied.
// Setup and callback handlers must share a signing key.
func NewSetupStates(key []byte) *SetupStates {
	if len(key) == 0 {
		key = make([]byte, sha256.Size)
		// Never fall back to a predictable signing key.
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
