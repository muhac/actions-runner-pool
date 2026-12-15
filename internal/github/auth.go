package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// AppJWT backdates the issue time by a minute to tolerate clock skew.
func (c *Client) AppJWT(pem []byte, appID int64) (string, error) {
	key, err := jwt.ParseRSAPrivateKeyFromPEM(pem)
	if err != nil {
		return "", fmt.Errorf("parse pem: %w", err)
	}
	now := time.Now()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.RegisteredClaims{
		IssuedAt:  jwt.NewNumericDate(now.Add(-60 * time.Second)),
		ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute)),
		Issuer:    fmt.Sprintf("%d", appID),
	})
	signed, err := tok.SignedString(key)
	if err != nil {
		return "", fmt.Errorf("sign jwt: %w", err)
	}
	return signed, nil
}

type cachedInstallationToken struct {
	token string
	exp   time.Time
}

// InstallationToken reuses a token until five minutes before its reported expiry.
func (c *Client) InstallationToken(ctx context.Context, jwt string, installationID int64) (string, error) {
	if v, ok := c.tokenCache.Load(installationID); ok {
		ct := v.(cachedInstallationToken)
		if c.nowFn().Before(ct.exp) {
			return ct.token, nil
		}
		c.tokenCache.Delete(installationID)
	}
	tok, exp, err := c.fetchInstallationToken(ctx, jwt, installationID)
	if err != nil {
		return "", err
	}
	c.tokenCache.Store(installationID, cachedInstallationToken{
		token: tok,
		exp:   exp.Add(-5 * time.Minute),
	})
	return tok, nil
}

func (c *Client) fetchInstallationToken(ctx context.Context, jwt string, installationID int64) (string, time.Time, error) {
	url := fmt.Sprintf("%s/app/installations/%d/access_tokens", c.cfg.GitHubAPIBase, installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+jwt)
	req.Header.Set("Accept", "application/vnd.github+json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", time.Time{}, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode/100 != 2 {
		return "", time.Time{}, fmt.Errorf("installation token: status %d", resp.StatusCode)
	}
	var body struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", time.Time{}, fmt.Errorf("decode token: %w", err)
	}
	if body.Token == "" {
		return "", time.Time{}, errors.New("installation token: empty token in response")
	}
	if body.ExpiresAt.IsZero() {
		return "", time.Time{}, errors.New("installation token: missing expires_at in response")
	}
	if !body.ExpiresAt.After(c.nowFn()) {
		return "", time.Time{}, errors.New("installation token: expires_at already in the past")
	}
	return body.Token, body.ExpiresAt, nil
}
