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

package apns_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/apns"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func decodeJWTPart(t *testing.T, part string) map[string]any {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(part)
	require.NoError(t, err)
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return decoded
}

func TestProviderJWTES256AndCache(t *testing.T) {
	key, keyPath := newTestKey(t)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	client, err := apns.NewClient(apns.ClientConfig{
		TeamID:         "TEAMID1234",
		KeyID:          "KEYID12345",
		PrivateKeyPath: keyPath,
		Now:            func() time.Time { return now },
	})
	require.NoError(t, err)

	token, err := client.ProviderJWT()
	require.NoError(t, err)
	parts := strings.Split(token, ".")
	require.Len(t, parts, 3)
	header := decodeJWTPart(t, parts[0])
	claims := decodeJWTPart(t, parts[1])
	assert.Equal(t, "ES256", header["alg"])
	assert.Equal(t, "KEYID12345", header["kid"])
	assert.Equal(t, "TEAMID1234", claims["iss"])
	assert.Equal(t, float64(now.Unix()), claims["iat"])

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	require.NoError(t, err)
	require.Len(t, sig, 64)
	r := new(big.Int).SetBytes(sig[:32])
	s := new(big.Int).SetBytes(sig[32:])
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	assert.True(t, ecdsa.Verify(&key.PublicKey, digest[:], r, s), "JWT signature must verify with the generated P-256 public key")

	cached, err := client.ProviderJWT()
	require.NoError(t, err)
	assert.Equal(t, token, cached, "token is cached before TTL")

	now = now.Add(46 * time.Minute)
	refreshed, err := client.ProviderJWT()
	require.NoError(t, err)
	assert.NotEqual(t, token, refreshed, "token refreshes after 45m TTL")
	refreshedClaims := decodeJWTPart(t, strings.Split(refreshed, ".")[1])
	assert.Equal(t, float64(now.Unix()), refreshedClaims["iat"])
}

func TestClientSendHTTP2HeadersAndEnvironments(t *testing.T) {
	_, keyPath := newTestKey(t)
	sandbox := newMockAPNs(t)
	production := newMockAPNs(t)

	pool := x509.NewCertPool()
	pool.AddCert(sandbox.server.Certificate())
	pool.AddCert(production.server.Certificate())
	httpClient := &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2: true,
		},
	}
	client, err := apns.NewClient(apns.ClientConfig{
		TeamID:         "TEAMID1234",
		KeyID:          "KEYID12345",
		PrivateKeyPath: keyPath,
		BundleID:       "com.yes365.atask",
		SandboxHost:    sandbox.url,
		ProductionHost: production.url,
		HTTPClient:     httpClient,
	})
	require.NoError(t, err)

	payload := apns.NewAlertPayload("task_reminder", "Title", "", "Body", "reminders")
	payload.TaskID = 42
	payload.TaskIDAlias = 42
	payload.Title = "Title"
	payload.ScheduledAt = "2026-12-16T10:00:00Z"

	sandboxDevice := apns.Device{
		DeviceToken: testTokenA,
		Environment: "sandbox",
		BundleID:    "com.example.custom",
	}
	require.NoError(t, client.Send(context.Background(), sandboxDevice, payload))
	productionDevice := apns.Device{
		DeviceToken: testTokenB,
		Environment: "production",
	}
	require.NoError(t, client.Send(context.Background(), productionDevice, payload))
	// Explicitly exercise the sandbox default host selection too.
	require.NoError(t, client.Send(context.Background(), apns.Device{DeviceToken: testTokenC, Environment: "production"}, payload))

	sandboxReqs := sandbox.requestsCopy()
	require.Len(t, sandboxReqs, 1)
	req := sandboxReqs[0]
	assert.Equal(t, 2, req.ProtoMajor, "APNs requests must use HTTP/2")
	assert.Equal(t, "/3/device/"+testTokenA, req.Path)
	assert.Equal(t, "com.example.custom", req.Headers.Get("apns-topic"))
	assert.Equal(t, "alert", req.Headers.Get("apns-push-type"))
	assert.Equal(t, "10", req.Headers.Get("apns-priority"))
	assert.Equal(t, "application/json", req.Headers.Get("content-type"))
	assert.True(t, strings.HasPrefix(req.Headers.Get("authorization"), "bearer "))

	prodReqs := production.requestsCopy()
	require.Len(t, prodReqs, 2)
	assert.Equal(t, "/3/device/"+testTokenB, prodReqs[0].Path)
	assert.Equal(t, "com.yes365.atask", prodReqs[0].Headers.Get("apns-topic"), "empty device bundle falls back to server bundle")
	assert.Equal(t, 2, prodReqs[0].ProtoMajor)
	assert.Equal(t, req.Headers.Get("authorization"), prodReqs[0].Headers.Get("authorization"), "provider JWT is cached across sends")

	body := decodedBody(t, req.Body)
	assert.Equal(t, "task_reminder", body["kind"])
	assert.Equal(t, float64(42), body["task_id"])
	assert.Equal(t, float64(42), body["taskId"])
	assert.Equal(t, "Title", body["title"])
	assert.Equal(t, "2026-12-16T10:00:00Z", body["scheduled_at"])
	aps, ok := body["aps"].(map[string]any)
	require.True(t, ok)
	alert, ok := aps["alert"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "Title", alert["title"])
	assert.Equal(t, "Body", alert["body"])
	_, hasSubtitle := alert["subtitle"]
	assert.False(t, hasSubtitle, "empty subtitle is omitted")
	assert.Equal(t, "default", aps["sound"])
	assert.Equal(t, "time-sensitive", aps["interruption-level"])
	assert.Equal(t, "reminders", aps["thread-id"])
}

func TestPayloadShapesMatchAtask(t *testing.T) {
	taskPayload := apns.NewAlertPayload("task_reminder", "买牛奶", "", "到期时间 09:00", "reminders")
	taskPayload.TaskID = 123
	taskPayload.TaskIDAlias = 123
	taskPayload.Title = "买牛奶"
	taskPayload.ScheduledAt = "2026-12-16T01:00:00Z"
	raw, err := json.Marshal(taskPayload)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"aps":{"alert":{"title":"买牛奶","body":"到期时间 09:00"},"sound":"default","interruption-level":"time-sensitive","thread-id":"reminders"},
		"kind":"task_reminder","task_id":123,"taskId":123,"title":"买牛奶","scheduled_at":"2026-12-16T01:00:00Z"
	}`, string(raw))

	summaryPayload := apns.NewAlertPayload("daily_summary", "每日摘要", "1 项今日", "• 买牛奶", "summary")
	summaryPayload.Date = "2026-12-16"
	summaryPayload.Slot = "morning"
	summaryPayload.ScheduledAt = "2026-12-16T00:30:00Z"
	raw, err = json.Marshal(summaryPayload)
	require.NoError(t, err)
	assert.JSONEq(t, `{
		"aps":{"alert":{"title":"每日摘要","subtitle":"1 项今日","body":"• 买牛奶"},"sound":"default","interruption-level":"time-sensitive","thread-id":"summary"},
		"kind":"daily_summary","date":"2026-12-16","slot":"morning","scheduled_at":"2026-12-16T00:30:00Z"
	}`, string(raw))
}

func TestClientInvalidDeviceErrors(t *testing.T) {
	_, keyPath := newTestKey(t)
	cases := []struct {
		name    string
		status  int
		reason  string
		invalid bool
	}{
		{"gone unregistered", http.StatusGone, "Unregistered", true},
		{"bad device token", http.StatusBadRequest, "BadDeviceToken", true},
		{"bad topic", http.StatusBadRequest, "BadTopic", false},
		{"server error", http.StatusInternalServerError, "InternalServerError", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mock := newMockAPNs(t)
			mock.setResponder(func(capturedAPNsRequest) (int, string) {
				return tc.status, tc.reason
			})
			client := newTestClient(t, mock, keyPath, time.Now)
			err := client.Send(context.Background(), apns.Device{DeviceToken: testTokenA, Environment: "sandbox"}, apns.NewAlertPayload("task_reminder", "t", "", "b", "reminders"))
			require.Error(t, err)
			assert.Equal(t, tc.invalid, apns.IsInvalidDevice(err))
			var apnsErr *apns.Error
			require.ErrorAs(t, err, &apnsErr)
			assert.Equal(t, tc.status, apnsErr.StatusCode)
			assert.Equal(t, tc.reason, apnsErr.Reason)
		})
	}
}
