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
	"strconv"
	"strings"
	"time"

	"code.vikunja.io/api/pkg/config"
	"code.vikunja.io/api/pkg/log"
)

const (
	// DefaultBundleID is the default APNs topic for Atask clients.
	DefaultBundleID = "com.yes365.atask"
	// DefaultPollInterval is how often the scheduler checks for due notifications.
	DefaultPollInterval = 30 * time.Second
	// DefaultTriggerLookback is how far back a notification may be and still fire.
	DefaultTriggerLookback = 2 * time.Minute
	// DefaultTriggerGrace is how far ahead a notification may be and still fire.
	DefaultTriggerGrace = 15 * time.Second
	// DefaultTimezone is the fallback IANA timezone for devices without one.
	DefaultTimezone = "Asia/Shanghai"
	// DefaultSandboxHost is Apple's sandbox APNs endpoint.
	DefaultSandboxHost = "https://api.sandbox.push.apple.com"
	// DefaultProductionHost is Apple's production APNs endpoint.
	DefaultProductionHost = "https://api.push.apple.com"
)

// Config holds the APNs runtime configuration.
//
// Enabled is computed as follows:
//   - when apns.enabled is explicitly set, its boolean value wins, but APNs is
//     still disabled if team ID, key ID or private key path is missing;
//   - when apns.enabled is unset, APNs auto-enables only when team ID, key ID
//     and private key path are all non-empty.
type Config struct {
	Enabled         bool
	TeamID          string
	KeyID           string
	PrivateKeyPath  string
	BundleID        string
	PollInterval    time.Duration
	TriggerLookback time.Duration
	TriggerGrace    time.Duration
	DefaultTimezone string
	SandboxHost     string
	ProductionHost  string
}

// LoadConfig reads the APNs configuration from Vikunja's config/config env.
func LoadConfig() Config {
	teamID := strings.TrimSpace(config.APNSTeamID.GetString())
	keyID := strings.TrimSpace(config.APNSKeyID.GetString())
	privateKeyPath := strings.TrimSpace(config.APNSPrivateKeyPath.GetString())
	credentialsComplete := teamID != "" && keyID != "" && privateKeyPath != ""

	rawEnabled := strings.TrimSpace(config.APNSEnabled.GetString())
	enabled := false
	if rawEnabled == "" {
		enabled = credentialsComplete
	} else if parsed, err := strconv.ParseBool(rawEnabled); err == nil {
		enabled = parsed && credentialsComplete
		if parsed && !credentialsComplete {
			log.Warning("APNs is enabled but team_id, key_id or private_key_path is missing; APNs will stay disabled")
		}
	} else {
		log.Warningf("Invalid boolean value for apns.enabled %q; APNs will stay disabled", rawEnabled)
	}

	bundleID := strings.TrimRight(strings.TrimSpace(config.APNSBundleID.GetString()), "/")
	if bundleID == "" {
		bundleID = DefaultBundleID
	}
	defaultTimezone := strings.TrimSpace(config.APNSDefaultTimezone.GetString())
	if defaultTimezone == "" {
		defaultTimezone = DefaultTimezone
	}
	if _, err := time.LoadLocation(defaultTimezone); err != nil {
		log.Warningf("Invalid apns.default_timezone %q; falling back to %s", defaultTimezone, DefaultTimezone)
		defaultTimezone = DefaultTimezone
	}
	sandboxHost := strings.TrimRight(strings.TrimSpace(config.APNSSandboxHost.GetString()), "/")
	if sandboxHost == "" {
		sandboxHost = DefaultSandboxHost
	}
	productionHost := strings.TrimRight(strings.TrimSpace(config.APNSProductionHost.GetString()), "/")
	if productionHost == "" {
		productionHost = DefaultProductionHost
	}

	return Config{
		Enabled:         enabled,
		TeamID:          teamID,
		KeyID:           keyID,
		PrivateKeyPath:  privateKeyPath,
		BundleID:        bundleID,
		PollInterval:    parsePositiveDuration(config.APNSPollInterval.GetString(), DefaultPollInterval, "apns.poll_interval"),
		TriggerLookback: parseNonNegativeDuration(config.APNSTriggerLookback.GetString(), DefaultTriggerLookback, "apns.trigger_lookback"),
		TriggerGrace:    parseNonNegativeDuration(config.APNSTriggerGrace.GetString(), DefaultTriggerGrace, "apns.trigger_grace"),
		DefaultTimezone: defaultTimezone,
		SandboxHost:     sandboxHost,
		ProductionHost:  productionHost,
	}
}

func parsePositiveDuration(raw string, fallback time.Duration, key string) time.Duration {
	d, ok := parseDuration(raw)
	if !ok || d <= 0 {
		if strings.TrimSpace(raw) != "" {
			log.Warningf("Invalid %s %q; falling back to %s", key, raw, fallback)
		}
		return fallback
	}
	return d
}

func parseNonNegativeDuration(raw string, fallback time.Duration, key string) time.Duration {
	d, ok := parseDuration(raw)
	if !ok || d < 0 {
		if strings.TrimSpace(raw) != "" {
			log.Warningf("Invalid %s %q; falling back to %s", key, raw, fallback)
		}
		return fallback
	}
	return d
}

func parseDuration(raw string) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, false
	}
	return d, true
}
