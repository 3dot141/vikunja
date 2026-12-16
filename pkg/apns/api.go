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
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/user"

	"github.com/labstack/echo/v5"
)

const (
	// DevicesPath is the authenticated device registration endpoint.
	DevicesPath = "/api/v1/user/push-devices"
	maxBodySize = 64 << 10
)

type deviceRequest struct {
	DeviceToken             string `json:"device_token"`
	Platform                string `json:"platform"`
	Environment             string `json:"environment"`
	BundleID                string `json:"bundle_id"`
	Timezone                string `json:"timezone"`
	Locale                  string `json:"locale"`
	TaskRemindersEnabled    *bool  `json:"task_reminders_enabled"`
	DailySummaryEnabled     *bool  `json:"daily_summary_enabled"`
	DailySummaryHour        *int   `json:"daily_summary_hour"`
	DailySummaryMinute      *int   `json:"daily_summary_minute"`
	AfternoonSummaryEnabled *bool  `json:"afternoon_summary_enabled"`
	AfternoonSummaryHour    *int   `json:"afternoon_summary_hour"`
	AfternoonSummaryMinute  *int   `json:"afternoon_summary_minute"`
}

// IsPushDevicesPath reports whether path is a push-device route. Those routes
// authorize any valid API token for its own user even though sibling /user
// routes are excluded from scoped token route tables.
func IsPushDevicesPath(path string) bool {
	return path == DevicesPath || strings.HasPrefix(path, DevicesPath+"/")
}

// RegisterRoutes mounts the native APNs device registration endpoints on the
// authenticated user route group.
func RegisterRoutes(g *echo.Group) {
	g.POST("/push-devices", upsertDeviceHandler)
	g.GET("/push-devices", listDevicesHandler)
	g.DELETE("/push-devices/:token", deleteDeviceHandler)
}

func normalizeDeviceToken(raw string) (string, error) {
	token := strings.ToLower(strings.TrimSpace(raw))
	if token == "" {
		return "", echo.NewHTTPError(http.StatusBadRequest, "device_token is required")
	}
	if len(token) < 16 || len(token) > 255 || len(token)%2 != 0 {
		return "", echo.NewHTTPError(http.StatusBadRequest, "device_token must be a hex string between 16 and 255 characters")
	}
	if _, err := hex.DecodeString(token); err != nil {
		return "", echo.NewHTTPError(http.StatusBadRequest, "device_token must be a valid hexadecimal string")
	}
	return token, nil
}

func normalizeLocale(locale string) string {
	lower := strings.ToLower(strings.TrimSpace(locale))
	if lower == "en" || strings.HasPrefix(lower, "en-") {
		return "en"
	}
	return "zh-Hans"
}

func upsertDeviceHandler(c *echo.Context) error {
	u, err := user.GetCurrentUser(c)
	if err != nil {
		return err
	}
	cfg := LoadConfig()

	var req deviceRequest
	dec := json.NewDecoder(io.LimitReader(c.Request().Body, maxBodySize))
	if err := dec.Decode(&req); err != nil {
		return echo.NewHTTPError(http.StatusBadRequest, "invalid JSON body")
	}

	token, err := normalizeDeviceToken(req.DeviceToken)
	if err != nil {
		return err
	}

	platform := strings.ToLower(strings.TrimSpace(req.Platform))
	if platform == "" {
		platform = "ios"
	}
	if platform != "ios" && platform != "macos" {
		return echo.NewHTTPError(http.StatusBadRequest, "platform must be ios or macos")
	}
	environment := strings.ToLower(strings.TrimSpace(req.Environment))
	if environment == "" {
		environment = "sandbox"
	}
	if environment != "sandbox" && environment != "production" {
		return echo.NewHTTPError(http.StatusBadRequest, "environment must be sandbox or production")
	}
	timezone := strings.TrimSpace(req.Timezone)
	if timezone != "" {
		if _, err := time.LoadLocation(timezone); err != nil {
			return echo.NewHTTPError(http.StatusBadRequest, "invalid timezone")
		}
	}
	bundleID := strings.TrimSpace(req.BundleID)
	if bundleID == "" {
		bundleID = cfg.BundleID
	}
	locale := normalizeLocale(req.Locale)

	validateHour := func(name string, v *int) error {
		if v != nil && (*v < 0 || *v > 23) {
			return echo.NewHTTPError(http.StatusBadRequest, name+" out of range")
		}
		return nil
	}
	validateMinute := func(name string, v *int) error {
		if v != nil && (*v < 0 || *v > 59) {
			return echo.NewHTTPError(http.StatusBadRequest, name+" out of range")
		}
		return nil
	}
	if err := validateHour("daily_summary_hour", req.DailySummaryHour); err != nil {
		return err
	}
	if err := validateMinute("daily_summary_minute", req.DailySummaryMinute); err != nil {
		return err
	}
	if err := validateHour("afternoon_summary_hour", req.AfternoonSummaryHour); err != nil {
		return err
	}
	if err := validateMinute("afternoon_summary_minute", req.AfternoonSummaryMinute); err != nil {
		return err
	}

	s := db.NewSession()
	defer s.Close()

	existing, has, err := GetDeviceByToken(s, token)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	d := &Device{
		UserID:                  u.ID,
		DeviceToken:             token,
		Platform:                platform,
		Environment:             environment,
		BundleID:                bundleID,
		Timezone:                timezone,
		Locale:                  locale,
		TaskRemindersEnabled:    true,
		DailySummaryEnabled:     true,
		DailySummaryHour:        8,
		DailySummaryMinute:      30,
		AfternoonSummaryEnabled: false,
		AfternoonSummaryHour:    14,
		AfternoonSummaryMinute:  0,
		Created:                 now,
		Updated:                 now,
	}
	if d.Timezone == "" {
		d.Timezone = cfg.DefaultTimezone
	}
	if d.Locale == "" {
		d.Locale = "zh-Hans"
	}
	if has {
		d = existing
		d.UserID = u.ID
		if strings.TrimSpace(req.Platform) != "" {
			d.Platform = platform
		}
		if strings.TrimSpace(req.Environment) != "" {
			d.Environment = environment
		}
		if strings.TrimSpace(req.BundleID) != "" {
			d.BundleID = bundleID
		}
		if strings.TrimSpace(req.Timezone) != "" {
			d.Timezone = timezone
		}
		if strings.TrimSpace(req.Locale) != "" {
			d.Locale = locale
		}
	}
	if req.TaskRemindersEnabled != nil {
		d.TaskRemindersEnabled = *req.TaskRemindersEnabled
	}
	if req.DailySummaryEnabled != nil {
		d.DailySummaryEnabled = *req.DailySummaryEnabled
	}
	if req.DailySummaryHour != nil {
		d.DailySummaryHour = *req.DailySummaryHour
	}
	if req.DailySummaryMinute != nil {
		d.DailySummaryMinute = *req.DailySummaryMinute
	}
	if req.AfternoonSummaryEnabled != nil {
		d.AfternoonSummaryEnabled = *req.AfternoonSummaryEnabled
	}
	if req.AfternoonSummaryHour != nil {
		d.AfternoonSummaryHour = *req.AfternoonSummaryHour
	}
	if req.AfternoonSummaryMinute != nil {
		d.AfternoonSummaryMinute = *req.AfternoonSummaryMinute
	}

	saved, err := UpsertDevice(s, d)
	if err != nil {
		_ = s.Rollback()
		return err
	}
	if err := s.Commit(); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{
		"ok":           true,
		"apns_enabled": cfg.Enabled,
		"device":       saved,
	})
}

func maskDeviceToken(token string) string {
	if len(token) <= 10 {
		if len(token) <= 4 {
			return "***"
		}
		return token[:2] + "..." + token[len(token)-2:]
	}
	return token[:6] + "..." + token[len(token)-4:]
}

func listDevicesHandler(c *echo.Context) error {
	u, err := user.GetCurrentUser(c)
	if err != nil {
		return err
	}
	s := db.NewReadSession()
	defer s.Close()
	devices, err := ListDevicesByUser(s, u.ID)
	if err != nil {
		return err
	}
	out := make([]Device, 0, len(devices))
	for _, d := range devices {
		copied := *d
		copied.DeviceToken = maskDeviceToken(d.DeviceToken)
		out = append(out, copied)
	}
	return c.JSON(http.StatusOK, map[string]any{
		"ok":           true,
		"apns_enabled": LoadConfig().Enabled,
		"devices":      out,
	})
}

func deleteDeviceHandler(c *echo.Context) error {
	u, err := user.GetCurrentUser(c)
	if err != nil {
		return err
	}
	token := strings.ToLower(strings.TrimSpace(c.Param("token")))
	if token == "" {
		return c.JSON(http.StatusOK, map[string]any{"ok": true})
	}
	s := db.NewSession()
	defer s.Close()
	if _, err := DeleteDeviceForUser(s, u.ID, token); err != nil {
		_ = s.Rollback()
		return err
	}
	if err := s.Commit(); err != nil {
		return err
	}
	return c.JSON(http.StatusOK, map[string]any{"ok": true})
}
