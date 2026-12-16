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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"code.vikunja.io/api/pkg/apns"
	"code.vikunja.io/api/pkg/modules/auth"
	"code.vikunja.io/api/pkg/routes"
	"code.vikunja.io/api/pkg/user"

	"github.com/labstack/echo/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func apiRequest(e *echo.Echo, method, path, body, bearer string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := httptest.NewRecorder()
	e.ServeHTTP(rec, req)
	return rec
}

func jwtForUser(t *testing.T, userID int64, username string) string {
	t.Helper()
	tok, err := auth.NewUserJWTAuthtoken(&user.User{ID: userID, Username: username}, fmt.Sprintf("test-session-%d", userID))
	require.NoError(t, err)
	return tok
}

func newAPIEcho() *echo.Echo {
	e := routes.NewEcho()
	routes.RegisterRoutes(e)
	return e
}

type deviceResponse struct {
	Ok          bool        `json:"ok"`
	APNsEnabled bool        `json:"apns_enabled"`
	Device      apns.Device `json:"device"`
}

func TestPushDevicesAPIJWTUpsertListReassignDelete(t *testing.T) {
	cleanAPNsTables(t)
	t.Setenv("VIKUNJA_APNS_ENABLED", "false")
	e := newAPIEcho()
	user1JWT := jwtForUser(t, 1, "user1")
	user2JWT := jwtForUser(t, 2, "user2")

	fullBody := `{
		"device_token": "` + testTokenA + `",
		"platform": "ios",
		"environment": "production",
		"bundle_id": "com.yes365.atask",
		"timezone": "Asia/Shanghai",
		"locale": "zh-Hans",
		"task_reminders_enabled": true,
		"daily_summary_enabled": true,
		"daily_summary_hour": 8,
		"daily_summary_minute": 30,
		"afternoon_summary_enabled": false,
		"afternoon_summary_hour": 14,
		"afternoon_summary_minute": 0
	}`
	rec := apiRequest(e, http.MethodPost, apns.DevicesPath, fullBody, user1JWT)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var created deviceResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.True(t, created.Ok)
	assert.False(t, created.APNsEnabled)
	assert.Equal(t, int64(1), created.Device.UserID)
	assert.Equal(t, testTokenA, created.Device.DeviceToken)
	assert.Equal(t, "ios", created.Device.Platform)
	assert.Equal(t, "production", created.Device.Environment)
	assert.Equal(t, "Asia/Shanghai", created.Device.Timezone)
	assert.True(t, created.Device.TaskRemindersEnabled)
	assert.True(t, created.Device.DailySummaryEnabled)
	assert.Equal(t, 8, created.Device.DailySummaryHour)
	assert.Equal(t, 30, created.Device.DailySummaryMinute)

	rec = apiRequest(e, http.MethodGet, apns.DevicesPath, "", user1JWT)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		Ok          bool          `json:"ok"`
		APNsEnabled bool          `json:"apns_enabled"`
		Devices     []apns.Device `json:"devices"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.True(t, listed.Ok)
	assert.False(t, listed.APNsEnabled)
	require.Len(t, listed.Devices, 1)
	assert.Equal(t, maskForTest(testTokenA), listed.Devices[0].DeviceToken)
	assert.NotContains(t, rec.Body.String(), testTokenA, "list response must mask the device token")

	// Partial update preserves omitted fields and keeps a single row.
	rec = apiRequest(e, http.MethodPost, apns.DevicesPath,
		`{"device_token":"`+testTokenA+`","daily_summary_hour":9,"task_reminders_enabled":false}`, user1JWT)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var updated deviceResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &updated))
	assert.Equal(t, created.Device.ID, updated.Device.ID)
	assert.Equal(t, "production", updated.Device.Environment, "omitted fields keep prior values")
	assert.Equal(t, "Asia/Shanghai", updated.Device.Timezone)
	assert.Equal(t, 9, updated.Device.DailySummaryHour)
	assert.False(t, updated.Device.TaskRemindersEnabled)
	assert.True(t, updated.Device.DailySummaryEnabled)

	// Same token registered by another user is reassigned to the authenticated user.
	rec = apiRequest(e, http.MethodPost, apns.DevicesPath,
		`{"device_token":"`+testTokenA+`","environment":"production"}`, user2JWT)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var moved deviceResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &moved))
	assert.Equal(t, int64(2), moved.Device.UserID)
	assert.Equal(t, created.Device.ID, moved.Device.ID)

	rec = apiRequest(e, http.MethodGet, apns.DevicesPath, "", user1JWT)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.Empty(t, listed.Devices)
	rec = apiRequest(e, http.MethodGet, apns.DevicesPath, "", user2JWT)
	require.Equal(t, http.StatusOK, rec.Code)
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	require.Len(t, listed.Devices, 1)

	// Cross-user delete is a no-op; owner delete removes the device idempotently.
	rec = apiRequest(e, http.MethodDelete, apns.DevicesPath+"/"+testTokenA, "", user1JWT)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"ok":true}`, rec.Body.String())
	_, has := findDevice(t, testTokenA)
	assert.True(t, has, "other user's delete must not remove the device")

	rec = apiRequest(e, http.MethodDelete, apns.DevicesPath+"/"+testTokenA, "", user2JWT)
	require.Equal(t, http.StatusOK, rec.Code)
	_, has = findDevice(t, testTokenA)
	assert.False(t, has)
	rec = apiRequest(e, http.MethodDelete, apns.DevicesPath+"/"+testTokenA, "", user2JWT)
	require.Equal(t, http.StatusOK, rec.Code)

	// Missing authentication is rejected.
	rec = apiRequest(e, http.MethodGet, apns.DevicesPath, "", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	rec = apiRequest(e, http.MethodPost, apns.DevicesPath, fullBody, "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
	rec = apiRequest(e, http.MethodDelete, apns.DevicesPath+"/"+testTokenA, "", "")
	assert.Equal(t, http.StatusUnauthorized, rec.Code)
}

func TestPushDevicesAPITokenAccessAndOwnership(t *testing.T) {
	cleanAPNsTables(t)
	t.Setenv("VIKUNJA_APNS_ENABLED", "false")
	e := newAPIEcho()

	body := `{"device_token":"` + testTokenB + `","environment":"production","timezone":"Asia/Shanghai"}`
	rec := apiRequest(e, http.MethodPost, apns.DevicesPath, body, apiTokenUser1)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var created deviceResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.Equal(t, int64(1), created.Device.UserID)

	rec = apiRequest(e, http.MethodGet, apns.DevicesPath, "", apiTokenUser1)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	assert.Contains(t, rec.Body.String(), maskForTest(testTokenB))

	// A token owned by user2 cannot delete user1's device.
	rec = apiRequest(e, http.MethodDelete, apns.DevicesPath+"/"+testTokenB, "", apiTokenUser2)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	_, has := findDevice(t, testTokenB)
	assert.True(t, has)

	rec = apiRequest(e, http.MethodDelete, apns.DevicesPath+"/"+testTokenB, "", apiTokenUser1)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	_, has = findDevice(t, testTokenB)
	assert.False(t, has)
}

func TestPushDevicesAPIReportsAPNsEnabledFlag(t *testing.T) {
	cleanAPNsTables(t)
	t.Setenv("VIKUNJA_APNS_ENABLED", "")
	t.Setenv("VIKUNJA_APNS_TEAM_ID", "C6422MSGP6")
	t.Setenv("VIKUNJA_APNS_KEY_ID", "8M3FU8U5G2")
	t.Setenv("VIKUNJA_APNS_PRIVATE_KEY_PATH", "/run/secrets/apns/AuthKey.p8")
	e := newAPIEcho()
	jwt := jwtForUser(t, 1, "user1")

	rec := apiRequest(e, http.MethodPost, apns.DevicesPath,
		`{"device_token":"`+testTokenC+`","environment":"production"}`, jwt)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var created deviceResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.True(t, created.APNsEnabled)

	rec = apiRequest(e, http.MethodGet, apns.DevicesPath, "", jwt)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var listed struct {
		APNsEnabled bool `json:"apns_enabled"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &listed))
	assert.True(t, listed.APNsEnabled)
}

func TestPushDevicesAPIValidationAndDefaults(t *testing.T) {
	cleanAPNsTables(t)
	t.Setenv("VIKUNJA_APNS_ENABLED", "false")
	e := newAPIEcho()
	jwt := jwtForUser(t, 1, "user1")

	invalidBodies := []string{
		`{`,
		`{}`,
		`{"device_token":""}`,
		`{"device_token":"zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz"}`,
		`{"device_token":"abcd"}`,
		`{"device_token":"` + strings.Repeat("a", 63) + `"}`,
		`{"device_token":"` + testTokenA + `","platform":"watchos"}`,
		`{"device_token":"` + testTokenA + `","environment":"staging"}`,
		`{"device_token":"` + testTokenA + `","timezone":"Mars/Phobos"}`,
		`{"device_token":"` + testTokenA + `","daily_summary_hour":24}`,
		`{"device_token":"` + testTokenA + `","daily_summary_minute":60}`,
		`{"device_token":"` + testTokenA + `","afternoon_summary_hour":-1}`,
		`{"device_token":"` + testTokenA + `","afternoon_summary_minute":60}`,
	}
	for _, body := range invalidBodies {
		rec := apiRequest(e, http.MethodPost, apns.DevicesPath, body, jwt)
		assert.Equal(t, http.StatusBadRequest, rec.Code, "body: %s response: %s", body, rec.Body.String())
	}

	// Uppercase hex is normalized to lowercase, and omitted optional fields get defaults.
	rec := apiRequest(e, http.MethodPost, apns.DevicesPath,
		`{"device_token":"`+strings.ToUpper(testTokenC)+`","environment":"production"}`, jwt)
	require.Equal(t, http.StatusOK, rec.Code, "body: %s", rec.Body.String())
	var created deviceResponse
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &created))
	assert.Equal(t, testTokenC, created.Device.DeviceToken)
	assert.Equal(t, "ios", created.Device.Platform)
	assert.Equal(t, "production", created.Device.Environment)
	assert.Equal(t, apns.DefaultBundleID, created.Device.BundleID)
	assert.Equal(t, "Asia/Shanghai", created.Device.Timezone)
	assert.Equal(t, "zh-Hans", created.Device.Locale)
	assert.True(t, created.Device.TaskRemindersEnabled)
	assert.True(t, created.Device.DailySummaryEnabled)
	assert.Equal(t, 8, created.Device.DailySummaryHour)
	assert.Equal(t, 30, created.Device.DailySummaryMinute)
	assert.False(t, created.Device.AfternoonSummaryEnabled)
	assert.Equal(t, 14, created.Device.AfternoonSummaryHour)
	assert.Equal(t, 0, created.Device.AfternoonSummaryMinute)
}
