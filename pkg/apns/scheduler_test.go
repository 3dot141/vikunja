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
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"testing"
	"time"

	"code.vikunja.io/api/pkg/apns"
	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func sha256Hex(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func newScheduler(t *testing.T, mock *mockAPNs, keyPath string, cfg apns.Config) *apns.Scheduler {
	t.Helper()
	client := newTestClient(t, mock, keyPath, time.Now)
	return apns.NewScheduler(cfg, client, &apns.DBTaskSource{})
}

func TestSchedulerExplicitReminderDedupRestartAndReschedule(t *testing.T) {
	cleanAPNsTables(t)
	mock := newMockAPNs(t)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(mock)
	cfg.DefaultTimezone = "UTC"
	saveDevice(t, testDevice(testUserID, testTokenA))

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	task := insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "寄快递"
		task.DueDate = now.Add(time.Hour)
	})
	addReminder(t, task.ID, now, "", 0)

	sched := newScheduler(t, mock, keyPath, cfg)
	require.NoError(t, sched.Tick(context.Background(), now))

	reqs := mock.requestsCopy()
	require.Len(t, reqs, 1)
	assert.Equal(t, 2, reqs[0].ProtoMajor)
	assert.Equal(t, "/3/device/"+testTokenA, reqs[0].Path)
	body := decodedBody(t, reqs[0].Body)
	assert.Equal(t, "task_reminder", body["kind"])
	assert.Equal(t, float64(task.ID), body["task_id"])
	assert.Equal(t, float64(task.ID), body["taskId"])
	assert.Equal(t, "寄快递", body["title"])
	assert.Equal(t, now.UTC().Format(time.RFC3339), body["scheduled_at"])
	aps := body["aps"].(map[string]any)
	alert := aps["alert"].(map[string]any)
	assert.Equal(t, "寄快递", alert["title"])
	assert.Equal(t, "到期时间 11:00", alert["body"])
	assert.Equal(t, "reminders", aps["thread-id"])
	assert.Equal(t, "time-sensitive", aps["interruption-level"])

	key := fmt.Sprintf("task:%d:%s:%d:%d", testUserID, sha256Hex(testTokenA), task.ID, now.Unix())
	read := db.NewReadSession()
	delivered, err := apns.IsDelivered(read, key)
	read.Close()
	require.NoError(t, err)
	assert.True(t, delivered)
	assert.EqualValues(t, 1, deliveryCount(t))

	// Repeated ticks and a new scheduler instance do not resend.
	require.NoError(t, sched.Tick(context.Background(), now))
	require.NoError(t, newScheduler(t, mock, keyPath, cfg).Tick(context.Background(), now))
	assert.Len(t, mock.requestsCopy(), 1)

	// Rescheduling changes the target timestamp key and fires again.
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	newAt := now.Add(10 * time.Second)
	_, err = engine.Exec("UPDATE task_reminders SET reminder = ? WHERE task_id = ?", newAt, task.ID)
	require.NoError(t, err)
	require.NoError(t, sched.Tick(context.Background(), now))
	reqs = mock.requestsCopy()
	require.Len(t, reqs, 2)
	body = decodedBody(t, reqs[1].Body)
	assert.Equal(t, newAt.UTC().Format(time.RFC3339), body["scheduled_at"])
	assert.EqualValues(t, 2, deliveryCount(t))
}

func TestSchedulerRelativeReminder(t *testing.T) {
	cleanAPNsTables(t)
	mock := newMockAPNs(t)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(mock)
	cfg.DefaultTimezone = "UTC"
	saveDevice(t, testDevice(testUserID, testTokenA))

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	due := now.Add(2 * time.Hour)
	task := insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Relative"
		task.DueDate = due
	})
	addReminder(t, task.ID, due, "due_date", -2*3600)

	require.NoError(t, newScheduler(t, mock, keyPath, cfg).Tick(context.Background(), now))
	reqs := mock.requestsCopy()
	require.Len(t, reqs, 1)
	body := decodedBody(t, reqs[0].Body)
	assert.Equal(t, "task_reminder", body["kind"])
	assert.Equal(t, now.UTC().Format(time.RFC3339), body["scheduled_at"])
	alert := body["aps"].(map[string]any)["alert"].(map[string]any)
	assert.Equal(t, "到期时间 12:00", alert["body"])
}

func TestSchedulerDueDateFallbackAndExclusions(t *testing.T) {
	cleanAPNsTables(t)
	mock := newMockAPNs(t)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(mock)
	cfg.DefaultTimezone = "UTC"
	saveDevice(t, testDevice(testUserID, testTokenA))

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	normal := insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Concrete due"
		task.DueDate = now
	})
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Done task"
		task.Done = true
		task.DueDate = now
	})
	trashed := insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Trashed task"
		task.DueDate = now
	})
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	_, err = engine.Exec("UPDATE tasks SET deleted_at = ? WHERE id = ?", now, trashed.ID)
	require.NoError(t, err)
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Hidden task"
		task.Description = `visible <!-- vicu-cal:daily -->`
		task.DueDate = now
	})
	deviceOff := saveDevice(t, &apns.Device{
		UserID:                 testUserID,
		DeviceToken:            testTokenB,
		Platform:               "ios",
		Environment:            "sandbox",
		BundleID:               apns.DefaultBundleID,
		Timezone:               "UTC",
		Locale:                 "zh-Hans",
		TaskRemindersEnabled:   false,
		DailySummaryEnabled:    false,
		DailySummaryHour:       8,
		DailySummaryMinute:     30,
		AfternoonSummaryHour:   14,
		AfternoonSummaryMinute: 0,
	})
	_ = deviceOff

	require.NoError(t, newScheduler(t, mock, keyPath, cfg).Tick(context.Background(), now))
	reqs := mock.requestsCopy()
	require.Len(t, reqs, 1)
	body := decodedBody(t, reqs[0].Body)
	assert.Equal(t, float64(normal.ID), body["task_id"])
	assert.Equal(t, "Concrete due", body["title"])
	alert := body["aps"].(map[string]any)["alert"].(map[string]any)
	assert.Equal(t, "到期时间 10:00", alert["body"])
}

func TestSchedulerExcludesDateOnlyDueDates(t *testing.T) {
	cleanAPNsTables(t)
	mock := newMockAPNs(t)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(mock)
	cfg.DefaultTimezone = "UTC"
	cfg.TriggerLookback = 24 * time.Hour
	saveDevice(t, testDevice(testUserID, testTokenA))

	now := time.Date(2026, 12, 16, 23, 59, 59, 0, time.UTC)
	concrete := insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Concrete 10:00"
		task.DueDate = time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	})
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "All day midnight"
		task.DueDate = time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	})
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "All day end"
		task.DueDate = time.Date(2026, 12, 16, 23, 59, 59, 0, time.UTC)
	})

	require.NoError(t, newScheduler(t, mock, keyPath, cfg).Tick(context.Background(), now))
	reqs := mock.requestsCopy()
	require.Len(t, reqs, 1)
	body := decodedBody(t, reqs[0].Body)
	assert.Equal(t, float64(concrete.ID), body["task_id"])
}

func TestSchedulerDeletesInvalidDevices(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		reason string
	}{
		{"410 unregistered", http.StatusGone, "Unregistered"},
		{"400 bad device token", http.StatusBadRequest, "BadDeviceToken"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cleanAPNsTables(t)
			mock := newMockAPNs(t)
			mock.setResponder(func(capturedAPNsRequest) (int, string) {
				return tc.status, tc.reason
			})
			_, keyPath := newTestKey(t)
			cfg := newTestSchedulerConfig(mock)
			cfg.DefaultTimezone = "UTC"
			saveDevice(t, testDevice(testUserID, testTokenA))

			now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
			insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
				task.Title = "Token gets invalidated"
				task.DueDate = now
			})

			require.NoError(t, newScheduler(t, mock, keyPath, cfg).Tick(context.Background(), now))
			expectedRequests := 1
			if tc.reason == "BadDeviceToken" {
				expectedRequests = 2
			}
			require.Len(t, mock.requestsCopy(), expectedRequests)
			_, has := findDevice(t, testTokenA)
			assert.False(t, has, "invalid device must be removed from apns_devices")
		})
	}
}

func TestSchedulerAutoCorrectsEnvironmentOnBadDeviceToken(t *testing.T) {
	cleanAPNsTables(t)
	sandbox := newMockAPNs(t)
	production := newMockAPNs(t)
	sandbox.setResponder(func(capturedAPNsRequest) (int, string) {
		return http.StatusBadRequest, "BadDeviceToken"
	})
	production.setResponder(func(capturedAPNsRequest) (int, string) {
		return http.StatusOK, ""
	})
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(sandbox)
	cfg.DefaultTimezone = "UTC"
	cfg.SandboxHost = sandbox.url
	cfg.ProductionHost = production.url
	saveDevice(t, testDevice(testUserID, testTokenA))

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	task := insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Environment correction"
		task.DueDate = now
	})

	readLog := captureStandardLog(t)
	client := newTestClientWithEnvironments(t, sandbox, production, keyPath)
	sched := apns.NewScheduler(cfg, client, &apns.DBTaskSource{})
	require.NoError(t, sched.Tick(context.Background(), now))

	require.Len(t, sandbox.requestsCopy(), 1, "first send uses the recorded sandbox environment")
	require.Len(t, production.requestsCopy(), 1, "BadDeviceToken retries once on the opposite environment")
	body := decodedBody(t, production.requestsCopy()[0].Body)
	assert.Equal(t, "task_reminder", body["kind"])

	device, has := findDevice(t, testTokenA)
	require.True(t, has, "device must not be deleted when the opposite environment succeeds")
	assert.Equal(t, "production", device.Environment)
	assert.EqualValues(t, 1, deliveryCount(t))

	logs := readLog()
	assert.Contains(t, logs, "[APNs] auto-corrected device environment")
	assert.Contains(t, logs, "from=sandbox to=production")
	assert.Contains(t, logs, "[APNs] push delivered")
	assert.Contains(t, logs, "kind=task_reminder")
	assert.Contains(t, logs, fmt.Sprintf("task_id=%d", task.ID))
	assert.Contains(t, logs, "environment=production")
	assert.Contains(t, logs, "apns_id=test-apns-id")
	assert.NotContains(t, logs, testTokenA, "logs must redact the device token")

	// The corrected environment is persisted, so later ticks use production
	// directly and deduplication prevents another send for the same trigger.
	require.NoError(t, sched.Tick(context.Background(), now))
	assert.Len(t, sandbox.requestsCopy(), 1)
	assert.Len(t, production.requestsCopy(), 1)
}

func TestSchedulerDeletesDeviceWhenBothEnvironmentsRejectBadDeviceToken(t *testing.T) {
	cleanAPNsTables(t)
	sandbox := newMockAPNs(t)
	production := newMockAPNs(t)
	reject := func(capturedAPNsRequest) (int, string) {
		return http.StatusBadRequest, "BadDeviceToken"
	}
	sandbox.setResponder(reject)
	production.setResponder(reject)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(sandbox)
	cfg.DefaultTimezone = "UTC"
	cfg.SandboxHost = sandbox.url
	cfg.ProductionHost = production.url
	saveDevice(t, testDevice(testUserID, testTokenA))

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Both environments reject token"
		task.DueDate = now
	})

	client := newTestClientWithEnvironments(t, sandbox, production, keyPath)
	sched := apns.NewScheduler(cfg, client, &apns.DBTaskSource{})
	require.NoError(t, sched.Tick(context.Background(), now))

	require.Len(t, sandbox.requestsCopy(), 1)
	require.Len(t, production.requestsCopy(), 1)
	_, has := findDevice(t, testTokenA)
	assert.False(t, has, "device is deleted only after the opposite environment also rejects the token")
	assert.EqualValues(t, 0, deliveryCount(t))
}

func TestSchedulerDailySummaryChineseAndZeroTodoSkip(t *testing.T) {
	cleanAPNsTables(t)
	mock := newMockAPNs(t)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(mock)
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	device := testDevice(testUserID, testTokenA)
	device.Timezone = "Asia/Shanghai"
	device.Locale = "zh-Hans"
	device.TaskRemindersEnabled = false
	device.DailySummaryEnabled = true
	device.DailySummaryHour = 8
	device.DailySummaryMinute = 30
	saveDevice(t, device)

	now := time.Date(2026, 12, 16, 0, 30, 0, 0, time.UTC) // 08:30 Asia/Shanghai
	sched := newScheduler(t, mock, keyPath, cfg)
	require.NoError(t, sched.Tick(context.Background(), now))
	assert.Empty(t, mock.requestsCopy(), "zero pending tasks must not send an empty summary")
	assert.EqualValues(t, 0, deliveryCount(t))

	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Overdue"
		task.DueDate = time.Date(2026, 12, 15, 12, 0, 0, 0, loc)
	})
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Today"
		task.DueDate = time.Date(2026, 12, 16, 10, 0, 0, 0, loc)
	})
	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Tomorrow"
		task.DueDate = time.Date(2026, 12, 17, 9, 0, 0, 0, loc)
	})

	require.NoError(t, sched.Tick(context.Background(), now))
	reqs := mock.requestsCopy()
	require.Len(t, reqs, 1)
	body := decodedBody(t, reqs[0].Body)
	assert.Equal(t, "daily_summary", body["kind"])
	assert.Equal(t, "2026-12-16", body["date"])
	assert.Equal(t, "morning", body["slot"])
	assert.Equal(t, "2026-12-16T00:30:00Z", body["scheduled_at"])
	aps := body["aps"].(map[string]any)
	assert.Equal(t, "summary", aps["thread-id"])
	alert := aps["alert"].(map[string]any)
	assert.Equal(t, "每日摘要", alert["title"])
	assert.Equal(t, "1 项逾期 · 1 项今日 · 1 项明日", alert["subtitle"])
	assert.Equal(t, "• Overdue\n• Today\n• Tomorrow", alert["body"])

	key := fmt.Sprintf("summary:%d:%s:2026-12-16:morning", testUserID, sha256Hex(testTokenA))
	read := db.NewReadSession()
	delivered, err := apns.IsDelivered(read, key)
	read.Close()
	require.NoError(t, err)
	assert.True(t, delivered)

	require.NoError(t, sched.Tick(context.Background(), now))
	assert.Len(t, mock.requestsCopy(), 1, "same summary slot must not resend")
}

func TestSchedulerSummarySlotsAndEnglishCopy(t *testing.T) {
	cleanAPNsTables(t)
	mock := newMockAPNs(t)
	_, keyPath := newTestKey(t)
	cfg := newTestSchedulerConfig(mock)
	loc, err := time.LoadLocation("Asia/Shanghai")
	require.NoError(t, err)

	device := testDevice(testUserID, testTokenA)
	device.Timezone = "Asia/Shanghai"
	device.Locale = "en"
	device.TaskRemindersEnabled = false
	device.DailySummaryEnabled = true
	device.DailySummaryHour = 8
	device.DailySummaryMinute = 30
	device.AfternoonSummaryEnabled = true
	device.AfternoonSummaryHour = 14
	device.AfternoonSummaryMinute = 0
	saveDevice(t, device)

	insertScheduledTask(t, testUserID, testProjectID, func(task *models.Task) {
		task.Title = "Today task"
		task.DueDate = time.Date(2026, 12, 16, 10, 0, 0, 0, loc)
	})

	sched := newScheduler(t, mock, keyPath, cfg)
	morning := time.Date(2026, 12, 16, 0, 30, 0, 0, time.UTC)
	afternoon := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	require.NoError(t, sched.Tick(context.Background(), morning))
	require.NoError(t, sched.Tick(context.Background(), afternoon))
	require.NoError(t, sched.Tick(context.Background(), morning))
	require.NoError(t, sched.Tick(context.Background(), afternoon))
	reqs := mock.requestsCopy()
	require.Len(t, reqs, 2)

	morningBody := decodedBody(t, reqs[0].Body)
	assert.Equal(t, "morning", morningBody["slot"])
	assert.Equal(t, "2026-12-16", morningBody["date"])
	assert.Equal(t, "2026-12-16T00:30:00Z", morningBody["scheduled_at"])
	morningAlert := morningBody["aps"].(map[string]any)["alert"].(map[string]any)
	assert.Equal(t, "Daily Summary", morningAlert["title"])
	assert.Equal(t, "1 today", morningAlert["subtitle"])
	assert.Equal(t, "• Today task", morningAlert["body"])

	afternoonBody := decodedBody(t, reqs[1].Body)
	assert.Equal(t, "afternoon", afternoonBody["slot"])
	assert.Equal(t, "2026-12-16T06:00:00Z", afternoonBody["scheduled_at"])
	afternoonAlert := afternoonBody["aps"].(map[string]any)["alert"].(map[string]any)
	assert.Equal(t, "Afternoon Summary", afternoonAlert["title"])
	assert.Equal(t, "1 today", afternoonAlert["subtitle"])
	assert.EqualValues(t, 2, deliveryCount(t))
}

func TestPruneDeliveries(t *testing.T) {
	cleanAPNsTables(t)
	engine, err := db.CreateTestEngine()
	require.NoError(t, err)
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	_, err = engine.Insert(
		&apns.Delivery{DedupKey: "old", DeliveredAt: now.Add(-31 * 24 * time.Hour)},
		&apns.Delivery{DedupKey: "new", DeliveredAt: now.Add(-29 * 24 * time.Hour)},
	)
	require.NoError(t, err)

	s := db.NewSession()
	deleted, err := apns.PruneDeliveries(s, now.Add(-30*24*time.Hour))
	require.NoError(t, err)
	require.NoError(t, s.Commit())
	s.Close()
	assert.EqualValues(t, 1, deleted)

	read := db.NewReadSession()
	oldDelivered, err := apns.IsDelivered(read, "old")
	require.NoError(t, err)
	newDelivered, err := apns.IsDelivered(read, "new")
	read.Close()
	require.NoError(t, err)
	assert.False(t, oldDelivered)
	assert.True(t, newDelivered)
}
