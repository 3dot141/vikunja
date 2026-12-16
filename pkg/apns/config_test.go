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
	"testing"
	"time"

	"code.vikunja.io/api/pkg/apns"
	"code.vikunja.io/api/pkg/config"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var apnsEnvKeys = []string{
	"VIKUNJA_APNS_ENABLED",
	"VIKUNJA_APNS_TEAM_ID",
	"VIKUNJA_APNS_KEY_ID",
	"VIKUNJA_APNS_PRIVATE_KEY_PATH",
	"VIKUNJA_APNS_BUNDLE_ID",
	"VIKUNJA_APNS_POLL_INTERVAL",
	"VIKUNJA_APNS_TRIGGER_LOOKBACK",
	"VIKUNJA_APNS_TRIGGER_GRACE",
	"VIKUNJA_APNS_DEFAULT_TIMEZONE",
	"VIKUNJA_APNS_SANDBOX_HOST",
	"VIKUNJA_APNS_PRODUCTION_HOST",
}

func loadConfigWithEnv(t *testing.T, env map[string]string) apns.Config {
	t.Helper()
	for _, key := range apnsEnvKeys {
		t.Setenv(key, env[key])
	}
	t.Cleanup(func() {
		config.ResetForTests()
		config.ServicePublicURL.Set("https://localhost")
		config.InitConfig()
	})
	config.ResetForTests()
	config.ServicePublicURL.Set("https://localhost")
	config.InitConfig()
	return apns.LoadConfig()
}

func TestLoadConfigDefaultsAndAutoEnable(t *testing.T) {
	cfg := loadConfigWithEnv(t, nil)
	assert.False(t, cfg.Enabled)
	assert.Equal(t, apns.DefaultBundleID, cfg.BundleID)
	assert.Equal(t, 30*time.Second, cfg.PollInterval)
	assert.Equal(t, 2*time.Minute, cfg.TriggerLookback)
	assert.Equal(t, 15*time.Second, cfg.TriggerGrace)
	assert.Equal(t, "Asia/Shanghai", cfg.DefaultTimezone)
	assert.Equal(t, "https://api.sandbox.push.apple.com", cfg.SandboxHost)
	assert.Equal(t, "https://api.push.apple.com", cfg.ProductionHost)

	creds := map[string]string{
		"VIKUNJA_APNS_TEAM_ID":          "C6422MSGP6",
		"VIKUNJA_APNS_KEY_ID":           "8M3FU8U5G2",
		"VIKUNJA_APNS_PRIVATE_KEY_PATH": "/run/secrets/apns/AuthKey.p8",
	}
	cfg = loadConfigWithEnv(t, creds)
	assert.True(t, cfg.Enabled, "credentials auto-enable APNs when enabled is unset")
	assert.Equal(t, "C6422MSGP6", cfg.TeamID)
	assert.Equal(t, "8M3FU8U5G2", cfg.KeyID)
	assert.Equal(t, "/run/secrets/apns/AuthKey.p8", cfg.PrivateKeyPath)
}

func TestLoadConfigExplicitEnabledFlag(t *testing.T) {
	creds := map[string]string{
		"VIKUNJA_APNS_TEAM_ID":          "C6422MSGP6",
		"VIKUNJA_APNS_KEY_ID":           "8M3FU8U5G2",
		"VIKUNJA_APNS_PRIVATE_KEY_PATH": "/run/secrets/apns/AuthKey.p8",
	}
	disabled := map[string]string{"VIKUNJA_APNS_ENABLED": "false"}
	for k, v := range creds {
		disabled[k] = v
	}
	cfg := loadConfigWithEnv(t, disabled)
	assert.False(t, cfg.Enabled, "explicit false disables even with credentials")

	cfg = loadConfigWithEnv(t, map[string]string{"VIKUNJA_APNS_ENABLED": "true"})
	assert.False(t, cfg.Enabled, "enabled without complete credentials stays disabled")

	cfg = loadConfigWithEnv(t, map[string]string{
		"VIKUNJA_APNS_ENABLED":          "true",
		"VIKUNJA_APNS_TEAM_ID":          "C6422MSGP6",
		"VIKUNJA_APNS_KEY_ID":           "8M3FU8U5G2",
		"VIKUNJA_APNS_PRIVATE_KEY_PATH": "/run/secrets/apns/AuthKey.p8",
	})
	assert.True(t, cfg.Enabled)
}

func TestLoadConfigOverridesAndInvalidFallbacks(t *testing.T) {
	cfg := loadConfigWithEnv(t, map[string]string{
		"VIKUNJA_APNS_BUNDLE_ID":        "com.example.app",
		"VIKUNJA_APNS_POLL_INTERVAL":    "45s",
		"VIKUNJA_APNS_TRIGGER_LOOKBACK": "3m",
		"VIKUNJA_APNS_TRIGGER_GRACE":    "20s",
		"VIKUNJA_APNS_DEFAULT_TIMEZONE": "America/New_York",
		"VIKUNJA_APNS_SANDBOX_HOST":     "https://sandbox.example.test/",
		"VIKUNJA_APNS_PRODUCTION_HOST":  "https://prod.example.test/",
	})
	require.False(t, cfg.Enabled)
	assert.Equal(t, "com.example.app", cfg.BundleID)
	assert.Equal(t, 45*time.Second, cfg.PollInterval)
	assert.Equal(t, 3*time.Minute, cfg.TriggerLookback)
	assert.Equal(t, 20*time.Second, cfg.TriggerGrace)
	assert.Equal(t, "America/New_York", cfg.DefaultTimezone)
	assert.Equal(t, "https://sandbox.example.test", cfg.SandboxHost)
	assert.Equal(t, "https://prod.example.test", cfg.ProductionHost)

	cfg = loadConfigWithEnv(t, map[string]string{
		"VIKUNJA_APNS_POLL_INTERVAL":    "not-a-duration",
		"VIKUNJA_APNS_TRIGGER_LOOKBACK": "-5m",
		"VIKUNJA_APNS_TRIGGER_GRACE":    "bogus",
		"VIKUNJA_APNS_DEFAULT_TIMEZONE": "Not/AZone",
	})
	assert.Equal(t, 30*time.Second, cfg.PollInterval)
	assert.Equal(t, 2*time.Minute, cfg.TriggerLookback)
	assert.Equal(t, 15*time.Second, cfg.TriggerGrace)
	assert.Equal(t, "Asia/Shanghai", cfg.DefaultTimezone)
}
