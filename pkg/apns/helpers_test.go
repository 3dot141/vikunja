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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/apns"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/require"
)

const (
	testUserID    = int64(7)
	testProjectID = int64(18)
	testTokenA    = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testTokenB    = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	testTokenC    = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	apiTokenUser1 = "tk_2eef46f40ebab3304919ab2e7e39993f75f29d2e"
	apiTokenUser2 = "tk_5e29ae2ae079781ff73b0a3e0fe4d75a0b8dcb7c"
)

var nextTaskIndex atomic.Int64

func init() {
	nextTaskIndex.Store(900)
}

func cleanAPNsTables(t *testing.T) {
	t.Helper()
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	_, err = engine.Exec("DELETE FROM apns_devices")
	require.NoError(t, err)
	_, err = engine.Exec("DELETE FROM apns_deliveries")
	require.NoError(t, err)
	t.Cleanup(func() {
		engine, err := db.CreateTestEngine()
		if err != nil {
			return
		}
		_, _ = engine.Exec("DELETE FROM apns_devices")
		_, _ = engine.Exec("DELETE FROM apns_deliveries")
	})
}

func newTestKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	der, err := x509.MarshalPKCS8PrivateKey(key)
	require.NoError(t, err)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	path := filepath.Join(t.TempDir(), "AuthKey_TEST.p8")
	require.NoError(t, os.WriteFile(path, pemBytes, 0o600))
	return key, path
}

type capturedAPNsRequest struct {
	Path       string
	Headers    http.Header
	Body       []byte
	ProtoMajor int
}

type mockAPNs struct {
	url       string
	server    *httptest.Server
	mu        sync.Mutex
	requests  []capturedAPNsRequest
	responder func(capturedAPNsRequest) (int, string)
}

func newMockAPNs(t *testing.T) *mockAPNs {
	t.Helper()
	m := &mockAPNs{}
	m.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		captured := capturedAPNsRequest{
			Path:       r.URL.Path,
			Headers:    r.Header.Clone(),
			Body:       body,
			ProtoMajor: r.ProtoMajor,
		}
		m.mu.Lock()
		m.requests = append(m.requests, captured)
		responder := m.responder
		m.mu.Unlock()
		status, reason := http.StatusOK, ""
		if responder != nil {
			status, reason = responder(captured)
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("apns-id", "test-apns-id")
		w.WriteHeader(status)
		if reason != "" {
			_, _ = w.Write([]byte(`{"reason":"` + reason + `"}`))
		} else {
			_, _ = w.Write([]byte(`{"apns-id":"test-id"}`))
		}
	}))
	m.server.EnableHTTP2 = true
	m.server.StartTLS()
	m.url = m.server.URL
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockAPNs) setResponder(fn func(capturedAPNsRequest) (int, string)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responder = fn
}

func (m *mockAPNs) requestsCopy() []capturedAPNsRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]capturedAPNsRequest, len(m.requests))
	copy(out, m.requests)
	return out
}

func (m *mockAPNs) resetRequests() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests = nil
}

func (m *mockAPNs) httpClient() *http.Client {
	pool := x509.NewCertPool()
	pool.AddCert(m.server.Certificate())
	return &http.Client{
		Timeout: 10 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig:   &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			ForceAttemptHTTP2: true,
		},
	}
}

func newTestClient(t *testing.T, m *mockAPNs, keyPath string, now func() time.Time) *apns.Client {
	t.Helper()
	client, err := apns.NewClient(apns.ClientConfig{
		TeamID:         "TEAMID1234",
		KeyID:          "KEYID12345",
		PrivateKeyPath: keyPath,
		BundleID:       apns.DefaultBundleID,
		SandboxHost:    m.url,
		ProductionHost: m.url,
		HTTPClient:     m.httpClient(),
		Now:            now,
		TokenTTL:       45 * time.Minute,
	})
	require.NoError(t, err)
	return client
}

func newTestClientWithEnvironments(t *testing.T, sandbox, production *mockAPNs, keyPath string) *apns.Client {
	t.Helper()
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
		BundleID:       apns.DefaultBundleID,
		SandboxHost:    sandbox.url,
		ProductionHost: production.url,
		HTTPClient:     httpClient,
	})
	require.NoError(t, err)
	return client
}

func captureStandardLog(t *testing.T) func() string {
	t.Helper()
	dir := t.TempDir()
	log.ConfigureStandardLogger(true, "file", dir, "INFO", "text")
	t.Cleanup(func() {
		log.InitLogger()
	})
	return func() string {
		raw, err := os.ReadFile(filepath.Join(dir, "standard.log"))
		require.NoError(t, err)
		return string(raw)
	}
}

func newTestSchedulerConfig(m *mockAPNs) apns.Config {
	return apns.Config{
		Enabled:         true,
		BundleID:        apns.DefaultBundleID,
		PollInterval:    time.Minute,
		TriggerLookback: 2 * time.Minute,
		TriggerGrace:    15 * time.Second,
		DefaultTimezone: "Asia/Shanghai",
		SandboxHost:     m.url,
		ProductionHost:  m.url,
	}
}

func testDevice(userID int64, token string) *apns.Device {
	return &apns.Device{
		UserID:                  userID,
		DeviceToken:             token,
		Platform:                "ios",
		Environment:             "sandbox",
		BundleID:                apns.DefaultBundleID,
		Timezone:                "UTC",
		Locale:                  "zh-Hans",
		TaskRemindersEnabled:    true,
		DailySummaryEnabled:     false,
		DailySummaryHour:        8,
		DailySummaryMinute:      30,
		AfternoonSummaryEnabled: false,
		AfternoonSummaryHour:    14,
		AfternoonSummaryMinute:  0,
	}
}

func saveDevice(t *testing.T, d *apns.Device) *apns.Device {
	t.Helper()
	s := db.NewSession()
	defer s.Close()
	saved, err := apns.UpsertDevice(s, d)
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	return saved
}

func insertScheduledTask(t *testing.T, userID, projectID int64, mutate func(*models.Task)) *models.Task {
	t.Helper()
	idx := nextTaskIndex.Add(1)
	task := &models.Task{
		Title:       "Test task",
		ProjectID:   projectID,
		Index:       idx,
		CreatedByID: userID,
	}
	if mutate != nil {
		mutate(task)
	}
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	_, err = engine.Insert(task)
	require.NoError(t, err)
	t.Cleanup(func() {
		_, _ = engine.Exec("DELETE FROM task_reminders WHERE task_id = ?", task.ID)
		_, _ = engine.Exec("DELETE FROM tasks WHERE id = ?", task.ID)
	})
	return task
}

func addReminder(t *testing.T, taskID int64, reminder time.Time, relativeTo string, relativePeriod int64) {
	t.Helper()
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	rem := &models.TaskReminder{
		TaskID:         taskID,
		Reminder:       reminder,
		RelativeTo:     models.ReminderRelation(relativeTo),
		RelativePeriod: relativePeriod,
	}
	_, err = engine.Insert(rem)
	require.NoError(t, err)
}

func findDevice(t *testing.T, token string) (*apns.Device, bool) {
	t.Helper()
	s := db.NewReadSession()
	defer s.Close()
	d, has, err := apns.GetDeviceByToken(s, token)
	require.NoError(t, err)
	return d, has
}

func deliveryCount(t *testing.T) int64 {
	t.Helper()
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	count, err := engine.Table("apns_deliveries").Count()
	require.NoError(t, err)
	return count
}

func decodedBody(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(body, &decoded))
	return decoded
}

func maskForTest(token string) string {
	if len(token) <= 10 {
		return token
	}
	return token[:6] + "..." + token[len(token)-4:]
}
