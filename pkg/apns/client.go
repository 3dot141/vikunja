// Vikunja is a to-do list application to facilitate your life.
// Copyright 2018-present Vikunja and contributors. All rights reserved.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package apns

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTokenTTL is well under Apple's 60-minute provider JWT limit.
	DefaultTokenTTL = 45 * time.Minute
	apnsPushType    = "alert"
)

// ClientConfig configures the token-based APNs HTTP/2 client.
type ClientConfig struct {
	TeamID         string
	KeyID          string
	PrivateKey     *ecdsa.PrivateKey
	PrivateKeyPath string
	BundleID       string
	SandboxHost    string
	ProductionHost string
	// HTTPClient may be injected by tests. Production builds an HTTP/2 client.
	HTTPClient *http.Client
	Now        func() time.Time
	TokenTTL   time.Duration
}

// Payload is the JSON notification payload sent to APNs. The fields mirror what
// Atask's AppleHostPlugin and notifications extension parse.
type Payload struct {
	APS         map[string]any `json:"aps"`
	Kind        string         `json:"kind"`
	TaskID      int64          `json:"task_id,omitempty"`
	TaskIDAlias int64          `json:"taskId,omitempty"`
	Title       string         `json:"title,omitempty"`
	Date        string         `json:"date,omitempty"`
	Slot        string         `json:"slot,omitempty"`
	ScheduledAt string         `json:"scheduled_at,omitempty"`
}

// NewAlertPayload builds the common aps envelope with time-sensitive alert
// presentation. A subtitle is included only when non-empty.
func NewAlertPayload(kind, title, subtitle, body, threadID string) Payload {
	alert := map[string]any{"title": title, "body": body}
	if strings.TrimSpace(subtitle) != "" {
		alert["subtitle"] = subtitle
	}
	aps := map[string]any{
		"alert":              alert,
		"sound":              "default",
		"interruption-level": "time-sensitive",
	}
	if threadID != "" {
		aps["thread-id"] = threadID
	}
	return Payload{APS: aps, Kind: kind}
}

// Error is a non-200 APNs response.
type Error struct {
	StatusCode int
	Reason     string
	Body       string
}

func (e *Error) Error() string {
	return fmt.Sprintf("apns: status %d reason=%s", e.StatusCode, e.Reason)
}

// IsInvalidDevice reports whether Apple permanently rejected the device token.
func IsInvalidDevice(err error) bool {
	var apnsErr *Error
	if !errors.As(err, &apnsErr) {
		return false
	}
	return apnsErr.StatusCode == http.StatusGone ||
		(apnsErr.StatusCode == http.StatusBadRequest && strings.EqualFold(apnsErr.Reason, "BadDeviceToken"))
}

// Client sends alerts to Apple's sandbox or production endpoints using an ES256
// provider JWT cached for less than an hour and an HTTP/2 transport.
type Client struct {
	cfg      ClientConfig
	bundleID string
	http     *http.Client
	now      func() time.Time
	tokenTTL time.Duration

	keyOnce sync.Once
	key     *ecdsa.PrivateKey
	keyErr  error

	mu        sync.Mutex
	cachedJWT string
	cachedAt  time.Time
}

// NewClient prepares the HTTP/2 APNs client. When cfg.PrivateKey is nil the PEM
// key is loaded lazily from cfg.PrivateKeyPath on the first request.
func NewClient(cfg ClientConfig) (*Client, error) {
	cfg.TeamID = strings.TrimSpace(cfg.TeamID)
	cfg.KeyID = strings.TrimSpace(cfg.KeyID)
	if cfg.TeamID == "" || cfg.KeyID == "" {
		return nil, errors.New("apns: team ID and key ID are required")
	}
	cfg.BundleID = strings.TrimSpace(cfg.BundleID)
	if cfg.BundleID == "" {
		cfg.BundleID = DefaultBundleID
	}
	cfg.SandboxHost = strings.TrimRight(strings.TrimSpace(cfg.SandboxHost), "/")
	if cfg.SandboxHost == "" {
		cfg.SandboxHost = DefaultSandboxHost
	}
	cfg.ProductionHost = strings.TrimRight(strings.TrimSpace(cfg.ProductionHost), "/")
	if cfg.ProductionHost == "" {
		cfg.ProductionHost = DefaultProductionHost
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.TokenTTL <= 0 || cfg.TokenTTL >= 60*time.Minute {
		cfg.TokenTTL = DefaultTokenTTL
	}
	c := &Client{
		cfg:      cfg,
		bundleID: cfg.BundleID,
		now:      cfg.Now,
		tokenTTL: cfg.TokenTTL,
	}
	if cfg.HTTPClient != nil {
		c.http = cfg.HTTPClient
	} else {
		c.http = &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				ForceAttemptHTTP2: true,
				TLSClientConfig:   &tls.Config{MinVersion: tls.VersionTLS12},
			},
		}
	}
	if cfg.PrivateKey != nil {
		c.key = cfg.PrivateKey
	}
	return c, nil
}

func (c *Client) loadKey() (*ecdsa.PrivateKey, error) {
	c.keyOnce.Do(func() {
		if c.key != nil {
			return
		}
		raw, err := os.ReadFile(c.cfg.PrivateKeyPath)
		if err != nil {
			c.keyErr = fmt.Errorf("apns: read private key: %w", err)
			return
		}
		block, _ := pem.Decode(raw)
		if block == nil {
			c.keyErr = errors.New("apns: private key is not PEM encoded")
			return
		}
		var parsed any
		switch block.Type {
		case "EC PRIVATE KEY":
			parsed, err = x509.ParseECPrivateKey(block.Bytes)
		default:
			parsed, err = x509.ParsePKCS8PrivateKey(block.Bytes)
		}
		if err != nil {
			c.keyErr = fmt.Errorf("apns: parse private key: %w", err)
			return
		}
		ecKey, ok := parsed.(*ecdsa.PrivateKey)
		if !ok || ecKey.Curve == nil || ecKey.Curve.Params().BitSize != 256 {
			c.keyErr = errors.New("apns: private key must be an ECDSA P-256 key")
			return
		}
		c.key = ecKey
	})
	return c.key, c.keyErr
}

// ProviderJWT returns a cached ES256 provider JWT, refreshing it after TokenTTL.
func (c *Client) ProviderJWT() (string, error) {
	key, err := c.loadKey()
	if err != nil {
		return "", err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	if c.cachedJWT != "" && !now.Before(c.cachedAt) && now.Sub(c.cachedAt) < c.tokenTTL {
		return c.cachedJWT, nil
	}
	header := struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}{Alg: "ES256", Kid: c.cfg.KeyID}
	claims := struct {
		Iss string `json:"iss"`
		Iat int64  `json:"iat"`
	}{Iss: c.cfg.TeamID, Iat: now.Unix()}
	hb, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	cb, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hb) + "." + base64.RawURLEncoding.EncodeToString(cb)
	digest := sha256.Sum256([]byte(signingInput))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", fmt.Errorf("apns: sign JWT: %w", err)
	}
	size := (key.Curve.Params().BitSize + 7) / 8
	sig := make([]byte, size*2)
	r.FillBytes(sig[:size])
	s.FillBytes(sig[size:])
	jwt := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
	c.cachedJWT = jwt
	c.cachedAt = now
	return jwt, nil
}

func (c *Client) hostFor(environment string) string {
	if strings.EqualFold(strings.TrimSpace(environment), "production") {
		return c.cfg.ProductionHost
	}
	return c.cfg.SandboxHost
}

// SendResult carries metadata from a successful APNs delivery.
type SendResult struct {
	APNsID string
}

// Send delivers one payload to a device, setting apns-topic from its bundle ID
// (or the server default). Returns nil on HTTP 200.
func (c *Client) Send(ctx context.Context, device Device, payload Payload) error {
	_, err := c.SendWithResult(ctx, device, payload)
	return err
}

// SendWithResult is Send that also returns the APNs response metadata.
func (c *Client) SendWithResult(ctx context.Context, device Device, payload Payload) (*SendResult, error) {
	if strings.TrimSpace(device.DeviceToken) == "" {
		return nil, errors.New("apns: empty device token")
	}
	jwt, err := c.ProviderJWT()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	host := c.hostFor(device.Environment)
	url := host + "/3/device/" + device.DeviceToken
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	topic := strings.TrimSpace(device.BundleID)
	if topic == "" {
		topic = c.bundleID
	}
	req.Header.Set("authorization", "bearer "+jwt)
	req.Header.Set("apns-topic", topic)
	req.Header.Set("apns-push-type", apnsPushType)
	req.Header.Set("apns-priority", "10")
	req.Header.Set("content-type", "application/json")

	resp, err := c.http.Do(req)
	if err != nil {
		// net/http errors embed the request URL, which contains the device token;
		// redact it so scheduler logs never leak tokens.
		msg := strings.ReplaceAll(err.Error(), device.DeviceToken, "[redacted]")
		return nil, fmt.Errorf("apns: request failed: %s", msg)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode == http.StatusOK {
		return &SendResult{APNsID: strings.TrimSpace(resp.Header.Get("apns-id"))}, nil
	}
	var apnsResp struct {
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(raw, &apnsResp)
	reason := strings.TrimSpace(apnsResp.Reason)
	if reason == "" {
		reason = http.StatusText(resp.StatusCode)
	}
	return nil, &Error{StatusCode: resp.StatusCode, Reason: reason, Body: strings.TrimSpace(string(raw))}
}
