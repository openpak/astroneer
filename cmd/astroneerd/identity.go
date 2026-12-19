package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

// nxIdentity matches the response returned by openpak-nx-baas's authenticated
// internal endpoint POST /internal/switch/identity.
type nxIdentity struct {
	PID           uint64 `json:"pid"`
	AccountID     string `json:"account_id"`
	BaasUserID    string `json:"baas_user_id"`
	Nickname      string `json:"nickname"`
	ApplicationID string `json:"application_id"`
}

var (
	errIdentityRejected    = errors.New("identity rejected")
	errIdentityLocked      = errors.New("account locked")
	errIdentityUnavailable = errors.New("identity unavailable")
)

type nxIdentityClient struct {
	baseURL string
	key     string
	client  *http.Client
}

func newNXIdentityClient(baseURL, key string) *nxIdentityClient {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	key = strings.TrimSpace(key)
	if baseURL == "" || key == "" {
		return nil
	}
	return &nxIdentityClient{
		baseURL: baseURL,
		key:     key,
		client: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (c *nxIdentityClient) verifyIDToken(ctx context.Context, idToken string) (nxIdentity, error) {
	var out nxIdentity
	body, err := json.Marshal(map[string]string{"id_token": idToken})
	if err != nil {
		return out, errIdentityUnavailable
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/internal/switch/identity", bytes.NewReader(body))
	if err != nil {
		return out, errIdentityUnavailable
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Key", c.key)
	resp, err := c.client.Do(req)
	if err != nil {
		return out, errIdentityUnavailable
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusNotFound:
		return out, errIdentityRejected
	case http.StatusForbidden, http.StatusGone:
		return out, errIdentityLocked
	default:
		return out, errIdentityUnavailable
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return out, errIdentityUnavailable
	}
	if out.PID == 0 || out.AccountID == "" || out.BaasUserID == "" {
		return out, errIdentityRejected
	}
	return out, nil
}
