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
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"code.vikunja.io/api/pkg/db"
	"code.vikunja.io/api/pkg/log"
	"code.vikunja.io/api/pkg/models"
	"code.vikunja.io/api/pkg/user"
)

var hiddenTaskMarker = regexp.MustCompile(`<!--\s*vicu-`)

// Reminder is the scheduler's minimal view of a task reminder.
type Reminder struct {
	Reminder       time.Time
	RelativeTo     string
	RelativePeriod int64
}

// Task is the scheduler's minimal task projection.
type Task struct {
	ID          int64
	Title       string
	Description string
	Done        bool
	Deleted     bool
	DueDate     *time.Time
	StartDate   *time.Time
	EndDate     *time.Time
	Reminders   []Reminder
}

// TaskSource supplies the accessible tasks for a user.
type TaskSource interface {
	ListTasks(ctx context.Context, userID int64) ([]Task, error)
}

// DBTaskSource reads a user's accessible tasks through Vikunja's TaskCollection.
type DBTaskSource struct{}

// ListTasks returns all tasks the user can access, excluding soft-deleted rows.
func (*DBTaskSource) ListTasks(ctx context.Context, userID int64) ([]Task, error) {
	s := db.NewReadSession()
	defer s.Close()
	db.SetSessionContext(ctx, s)

	u, err := user.GetUserByID(s, userID)
	if err != nil {
		return nil, err
	}
	tc := &models.TaskCollection{}
	result, _, _, err := tc.ReadAll(s, u, "", 0, -1)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}
	rawTasks, ok := result.([]*models.Task)
	if !ok {
		return nil, fmt.Errorf("apns: unexpected task collection result type %T", result)
	}
	out := make([]Task, 0, len(rawTasks))
	for _, raw := range rawTasks {
		if raw == nil || !raw.DeletedAt.IsZero() {
			continue
		}
		t := Task{
			ID:          raw.ID,
			Title:       raw.Title,
			Description: raw.Description,
			Done:        raw.Done,
			Deleted:     !raw.DeletedAt.IsZero(),
			DueDate:     validTimePtr(raw.DueDate),
			StartDate:   validTimePtr(raw.StartDate),
			EndDate:     validTimePtr(raw.EndDate),
		}
		for _, rem := range raw.Reminders {
			if rem == nil {
				continue
			}
			t.Reminders = append(t.Reminders, Reminder{
				Reminder:       rem.Reminder,
				RelativeTo:     string(rem.RelativeTo),
				RelativePeriod: rem.RelativePeriod,
			})
		}
		out = append(out, t)
	}
	return out, nil
}

func validTimePtr(t time.Time) *time.Time {
	if t.IsZero() || t.Year() < 1970 {
		return nil
	}
	return &t
}

func validTime(t time.Time) bool {
	return !t.IsZero() && t.Year() >= 1970
}

// Scheduler polls registered devices and delivers due task reminders and daily
// summaries through APNs. Deduplication keys include the user, device token
// hash, task and trigger timestamp (or summary date and slot), so rescheduling
// triggers again while repeated ticks and restarts do not resend.
type Scheduler struct {
	APNs            *Client
	Source          TaskSource
	PollInterval    time.Duration
	Lookback        time.Duration
	Grace           time.Duration
	DefaultTimezone *time.Location
	Now             func() time.Time

	tickMu    sync.Mutex
	lastPrune time.Time
}

// NewScheduler constructs a scheduler with defaults filled in.
func NewScheduler(cfg Config, client *Client, source TaskSource) *Scheduler {
	poll := cfg.PollInterval
	if poll <= 0 {
		poll = DefaultPollInterval
	}
	lookback := cfg.TriggerLookback
	if lookback < 0 {
		lookback = DefaultTriggerLookback
	}
	grace := cfg.TriggerGrace
	if grace < 0 {
		grace = DefaultTriggerGrace
	}
	defaultLoc := loadLocationOrUTC(cfg.DefaultTimezone, DefaultTimezone)
	return &Scheduler{
		APNs:            client,
		Source:          source,
		PollInterval:    poll,
		Lookback:        lookback,
		Grace:           grace,
		DefaultTimezone: defaultLoc,
		Now:             time.Now,
	}
}

func loadLocationOrUTC(name, fallback string) *time.Location {
	if name = strings.TrimSpace(name); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	if fallback != "" {
		if loc, err := time.LoadLocation(fallback); err == nil {
			return loc
		}
	}
	return time.UTC
}

// Run executes an initial tick and then polls until ctx is canceled.
func (s *Scheduler) Run(ctx context.Context) {
	if s == nil {
		return
	}
	s.tickAndLog(ctx, s.Now())
	ticker := time.NewTicker(s.PollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			s.tickAndLog(ctx, s.Now())
		}
	}
}

func (s *Scheduler) tickAndLog(ctx context.Context, now time.Time) {
	if err := s.Tick(ctx, now); err != nil && ctx.Err() == nil {
		log.Errorf("[APNs] scheduler tick failed: %s", err)
	}
}

type taskTrigger struct {
	task Task
	at   time.Time
}

// Tick runs one deterministic scheduling pass at now.
func (s *Scheduler) Tick(ctx context.Context, now time.Time) error {
	if s == nil || s.APNs == nil || s.Source == nil {
		return nil
	}
	s.tickMu.Lock()
	defer s.tickMu.Unlock()

	if s.Now == nil {
		s.Now = time.Now
	}
	if s.DefaultTimezone == nil {
		s.DefaultTimezone = time.UTC
	}

	read := db.NewReadSession()
	devices, err := ListAllDevices(read)
	read.Close()
	if err != nil {
		return fmt.Errorf("apns: list devices: %w", err)
	}
	if len(devices) == 0 {
		return nil
	}

	if s.lastPrune.IsZero() || now.Sub(s.lastPrune) >= time.Hour {
		if err := s.pruneDeliveries(now); err != nil {
			log.Warningf("[APNs] could not prune old deliveries: %s", err)
		} else {
			s.lastPrune = now
		}
	}

	byUser := make(map[int64][]*Device)
	for _, d := range devices {
		byUser[d.UserID] = append(byUser[d.UserID], d)
	}
	userIDs := make([]int64, 0, len(byUser))
	for id := range byUser {
		userIDs = append(userIDs, id)
	}
	sort.Slice(userIDs, func(i, j int) bool { return userIDs[i] < userIDs[j] })

	start := now.Add(-s.Lookback)
	end := now.Add(s.Grace)
	var errs []error
	for _, userID := range userIDs {
		if ctx.Err() != nil {
			break
		}
		userDevices := byUser[userID]
		tasks, err := s.Source.ListTasks(ctx, userID)
		if err != nil {
			log.Errorf("[APNs] could not list tasks for user %d: %s", userID, err)
			errs = append(errs, err)
			continue
		}
		removed := make(map[string]bool)
		triggers := s.collectTaskTriggers(tasks, userDevices, start, end)
		for _, tr := range triggers {
			if ctx.Err() != nil {
				break
			}
			s.deliverTaskReminder(ctx, userID, tr, userDevices, removed, now)
		}
		s.deliverSummaries(ctx, userID, tasks, userDevices, removed, now, start, end)
	}
	return errors.Join(errs...)
}

func (s *Scheduler) pruneDeliveries(now time.Time) error {
	sess := db.NewSession()
	defer sess.Close()
	if _, err := PruneDeliveries(sess, now.Add(-deliveryRetention)); err != nil {
		return err
	}
	return sess.Commit()
}

func (s *Scheduler) collectTaskTriggers(tasks []Task, devices []*Device, start, end time.Time) []taskTrigger {
	out := make([]taskTrigger, 0)
	for _, tk := range tasks {
		if tk.Done || tk.Deleted || isHiddenTask(tk.Description) {
			continue
		}
		if len(tk.Reminders) > 0 {
			seenAt := make(map[int64]bool)
			for _, rem := range tk.Reminders {
				at, ok := resolveReminderTime(tk, rem)
				if !ok || !inWindow(at, start, end) {
					continue
				}
				sec := at.UTC().Unix()
				if seenAt[sec] {
					continue
				}
				seenAt[sec] = true
				out = append(out, taskTrigger{task: tk, at: at})
			}
			continue
		}
		// Compatibility with `vj add --at`: a concrete due_date without
		// explicit reminders triggers at that exact due instant. Date-only
		// (23:59:59 / 00:00:00) all-day deadlines are excluded.
		if tk.DueDate == nil || !validTime(*tk.DueDate) {
			continue
		}
		if isAllDayDue(*tk.DueDate, devices, s.DefaultTimezone) {
			continue
		}
		if !inWindow(*tk.DueDate, start, end) {
			continue
		}
		out = append(out, taskTrigger{task: tk, at: *tk.DueDate})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].at.Equal(out[j].at) {
			return out[i].at.Before(out[j].at)
		}
		return out[i].task.ID < out[j].task.ID
	})
	return out
}

func isHiddenTask(description string) bool {
	return hiddenTaskMarker.MatchString(description)
}

func inWindow(at, start, end time.Time) bool {
	return !at.Before(start) && !at.After(end)
}

func isDateOnly(t time.Time) bool {
	return (t.Hour() == 23 && t.Minute() == 59 && t.Second() == 59) ||
		(t.Hour() == 0 && t.Minute() == 0 && t.Second() == 0)
}

func isAllDayDue(due time.Time, devices []*Device, defaultLoc *time.Location) bool {
	zones := map[string]*time.Location{}
	if defaultLoc != nil {
		zones[defaultLoc.String()] = defaultLoc
	}
	for _, d := range devices {
		name := strings.TrimSpace(d.Timezone)
		if name == "" {
			continue
		}
		if loc, err := time.LoadLocation(name); err == nil {
			zones[name] = loc
		}
	}
	for _, loc := range zones {
		if isDateOnly(due.In(loc)) {
			return true
		}
	}
	return false
}

// resolveReminderTime mirrors Vikunja's relative reminder resolution, falling
// back to the stored absolute reminder timestamp.
func resolveReminderTime(tk Task, rem Reminder) (time.Time, bool) {
	var base *time.Time
	switch strings.ToLower(strings.TrimSpace(rem.RelativeTo)) {
	case "due_date":
		base = tk.DueDate
	case "start_date":
		base = tk.StartDate
	case "end_date":
		base = tk.EndDate
	}
	if base != nil && validTime(*base) {
		if at, ok := addRelativeSeconds(*base, rem.RelativePeriod); ok {
			return at, true
		}
	}
	if validTime(rem.Reminder) {
		return rem.Reminder, true
	}
	return time.Time{}, false
}

func addRelativeSeconds(base time.Time, seconds int64) (time.Time, bool) {
	// time.Duration holds roughly ±292 years in nanoseconds.
	const maxSeconds = int64((1<<63 - 1) / int64(time.Second))
	const minSeconds = -maxSeconds
	if seconds > maxSeconds || seconds < minSeconds {
		return time.Time{}, false
	}
	return base.Add(time.Duration(seconds) * time.Second), true
}

func deviceTokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

func normalizeEnvironment(environment string) string {
	if strings.EqualFold(strings.TrimSpace(environment), "production") {
		return "production"
	}
	return "sandbox"
}

func oppositeEnvironment(environment string) string {
	if normalizeEnvironment(environment) == "production" {
		return "sandbox"
	}
	return "production"
}

func isBadDeviceToken(err error) bool {
	var apnsErr *Error
	return errors.As(err, &apnsErr) &&
		apnsErr.StatusCode == http.StatusBadRequest &&
		strings.EqualFold(apnsErr.Reason, "BadDeviceToken")
}

func taskDedupKey(userID int64, deviceToken string, taskID int64, at time.Time) string {
	return fmt.Sprintf("task:%d:%s:%d:%d", userID, deviceTokenHash(deviceToken), taskID, at.UTC().Unix())
}

func summaryDedupKey(userID int64, deviceToken, date, slot string) string {
	return fmt.Sprintf("summary:%d:%s:%s:%s", userID, deviceTokenHash(deviceToken), date, slot)
}

func (s *Scheduler) isDelivered(key string) (bool, error) {
	sess := db.NewReadSession()
	defer sess.Close()
	return IsDelivered(sess, key)
}

func (s *Scheduler) markDelivered(key string, at time.Time) error {
	sess := db.NewSession()
	defer sess.Close()
	if err := MarkDelivered(sess, key, at); err != nil {
		return err
	}
	return sess.Commit()
}

func deviceLocaleEN(d *Device) bool {
	locale := strings.ToLower(strings.TrimSpace(d.Locale))
	return locale == "en" || strings.HasPrefix(locale, "en-")
}

func (s *Scheduler) locationForDevice(d *Device) *time.Location {
	if name := strings.TrimSpace(d.Timezone); name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	if s.DefaultTimezone != nil {
		return s.DefaultTimezone
	}
	return time.UTC
}

func (s *Scheduler) deliverTaskReminder(ctx context.Context, userID int64, tr taskTrigger, devices []*Device, removed map[string]bool, now time.Time) {
	tk := tr.task
	at := tr.at
	for _, d := range devices {
		if !d.TaskRemindersEnabled || removed[d.DeviceToken] {
			continue
		}
		key := taskDedupKey(userID, d.DeviceToken, tk.ID, at)
		delivered, err := s.isDelivered(key)
		if err != nil {
			log.Errorf("[APNs] could not check task delivery state: %s", err)
			continue
		}
		if delivered {
			continue
		}
		payload := buildTaskReminderPayload(tk, at, d, s.locationForDevice(d))
		res, err := s.send(ctx, d, payload)
		if err != nil {
			if IsInvalidDevice(err) {
				removed[d.DeviceToken] = true
			}
			logSendError("task_reminder", tk.ID, d, err)
			continue
		}
		logSendSuccess("task_reminder", tk.ID, "", d, res)
		if err := s.markDelivered(key, now); err != nil {
			log.Errorf("[APNs] could not mark task delivery: %s", err)
		}
	}
}

func buildTaskReminderPayload(tk Task, at time.Time, d *Device, loc *time.Location) Payload {
	isEN := deviceLocaleEN(d)
	title := strings.TrimSpace(tk.Title)
	if title == "" {
		if isEN {
			title = "Task Reminder"
		} else {
			title = "任务提醒"
		}
	}
	body := "任务到期提醒"
	if isEN {
		body = "Task reminder"
	}
	if tk.DueDate != nil && validTime(*tk.DueDate) {
		dueLocal := tk.DueDate.In(loc)
		if !isDateOnly(dueLocal) {
			if isEN {
				body = fmt.Sprintf("Due at %s", dueLocal.Format("15:04"))
			} else {
				body = fmt.Sprintf("到期时间 %s", dueLocal.Format("15:04"))
			}
		}
	}
	payload := NewAlertPayload("task_reminder", title, "", body, "reminders")
	payload.TaskID = tk.ID
	payload.TaskIDAlias = tk.ID
	payload.Title = title
	payload.ScheduledAt = at.UTC().Format(time.RFC3339)
	return payload
}

type summaryCounts struct {
	Overdue     int
	DueToday    int
	DueTomorrow int
	Titles      []string
}

func (c summaryCounts) total() int {
	return c.Overdue + c.DueToday + c.DueTomorrow
}

func computeSummaryForDay(tasks []Task, day time.Time, loc *time.Location) summaryCounts {
	startOfDay := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
	startOfTomorrow := startOfDay.AddDate(0, 0, 1)
	startOfDayAfter := startOfDay.AddDate(0, 0, 2)

	var overdueTitles, todayTitles, tomorrowTitles []string
	var counts summaryCounts
	for _, tk := range tasks {
		if tk.Done || tk.Deleted || isHiddenTask(tk.Description) || tk.DueDate == nil || !validTime(*tk.DueDate) {
			continue
		}
		due := tk.DueDate.In(loc)
		switch {
		case due.Before(startOfDay):
			counts.Overdue++
			overdueTitles = append(overdueTitles, tk.Title)
		case due.Before(startOfTomorrow):
			counts.DueToday++
			todayTitles = append(todayTitles, tk.Title)
		case due.Before(startOfDayAfter):
			counts.DueTomorrow++
			tomorrowTitles = append(tomorrowTitles, tk.Title)
		}
	}
	counts.Titles = append(counts.Titles, overdueTitles...)
	counts.Titles = append(counts.Titles, todayTitles...)
	counts.Titles = append(counts.Titles, tomorrowTitles...)
	return counts
}

func formatSummaryHeadline(c summaryCounts, isEN bool) string {
	var parts []string
	if c.Overdue > 0 {
		if isEN {
			parts = append(parts, fmt.Sprintf("%d overdue", c.Overdue))
		} else {
			parts = append(parts, fmt.Sprintf("%d 项逾期", c.Overdue))
		}
	}
	if c.DueToday > 0 {
		if isEN {
			parts = append(parts, fmt.Sprintf("%d today", c.DueToday))
		} else {
			parts = append(parts, fmt.Sprintf("%d 项今日", c.DueToday))
		}
	}
	if c.DueTomorrow > 0 {
		if isEN {
			parts = append(parts, fmt.Sprintf("%d tomorrow", c.DueTomorrow))
		} else {
			parts = append(parts, fmt.Sprintf("%d 项明日", c.DueTomorrow))
		}
	}
	if isEN {
		return strings.Join(parts, ", ")
	}
	return strings.Join(parts, " · ")
}

func formatSummaryBody(c summaryCounts, isEN bool) string {
	const maxLines = 4
	lines := make([]string, 0, maxLines)
	for i, t := range c.Titles {
		if i >= maxLines {
			break
		}
		lines = append(lines, "• "+t)
	}
	if len(c.Titles) > maxLines {
		rem := len(c.Titles) - maxLines
		if isEN {
			lines = append(lines, fmt.Sprintf("+%d more", rem))
		} else {
			lines = append(lines, fmt.Sprintf("另有 %d 项待办", rem))
		}
	}
	if len(lines) == 0 {
		if isEN {
			return "Open Atask to see your tasks."
		}
		return "打开 Atask 查看待办事项。"
	}
	return strings.Join(lines, "\n")
}

func (s *Scheduler) deliverSummaries(ctx context.Context, userID int64, tasks []Task, devices []*Device, removed map[string]bool, now, start, end time.Time) {
	for _, d := range devices {
		if removed[d.DeviceToken] {
			continue
		}
		loc := s.locationForDevice(d)
		nowLocal := now.In(loc)
		type slot struct {
			name    string
			enabled bool
			hour    int
			minute  int
		}
		slots := []slot{
			{"morning", d.DailySummaryEnabled, d.DailySummaryHour, d.DailySummaryMinute},
			{"afternoon", d.AfternoonSummaryEnabled, d.AfternoonSummaryHour, d.AfternoonSummaryMinute},
		}
		for _, sl := range slots {
			if !sl.enabled || sl.hour < 0 || sl.hour > 23 || sl.minute < 0 || sl.minute > 59 {
				continue
			}
			trigger := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), sl.hour, sl.minute, 0, 0, loc)
			if !inWindow(trigger, start, end) {
				continue
			}
			dateStr := trigger.Format("2006-01-02")
			key := summaryDedupKey(userID, d.DeviceToken, dateStr, sl.name)
			delivered, err := s.isDelivered(key)
			if err != nil {
				log.Errorf("[APNs] could not check summary delivery state: %s", err)
				continue
			}
			if delivered {
				continue
			}
			counts := computeSummaryForDay(tasks, trigger, loc)
			if counts.total() == 0 {
				continue
			}
			isEN := deviceLocaleEN(d)
			title := "每日摘要"
			if sl.name == "afternoon" {
				title = "午间摘要"
			}
			if isEN {
				if sl.name == "afternoon" {
					title = "Afternoon Summary"
				} else {
					title = "Daily Summary"
				}
			}
			payload := NewAlertPayload("daily_summary", title, formatSummaryHeadline(counts, isEN), formatSummaryBody(counts, isEN), "summary")
			payload.Date = dateStr
			payload.Slot = sl.name
			payload.ScheduledAt = trigger.UTC().Format(time.RFC3339)
			res, err := s.send(ctx, d, payload)
			if err != nil {
				if IsInvalidDevice(err) {
					removed[d.DeviceToken] = true
				}
				logSendError("daily_summary", 0, d, err)
				continue
			}
			logSendSuccess("daily_summary", 0, dateStr, d, res)
			if err := s.markDelivered(key, now); err != nil {
				log.Errorf("[APNs] could not mark summary delivery: %s", err)
			}
		}
	}
}

func (s *Scheduler) send(ctx context.Context, d *Device, payload Payload) (*SendResult, error) {
	current := normalizeEnvironment(d.Environment)
	d.Environment = current
	res, err := s.APNs.SendWithResult(ctx, *d, payload)
	if err == nil {
		return res, nil
	}
	if isBadDeviceToken(err) {
		alternate := oppositeEnvironment(current)
		retryDevice := *d
		retryDevice.Environment = alternate
		retryRes, retryErr := s.APNs.SendWithResult(ctx, retryDevice, payload)
		if retryErr == nil {
			d.Environment = alternate
			if updateErr := s.updateDeviceEnvironment(d.DeviceToken, alternate); updateErr != nil {
				log.Errorf("[APNs] could not persist auto-corrected environment device=%s: %s", maskDeviceToken(d.DeviceToken), updateErr)
			}
			log.Infof("[APNs] auto-corrected device environment device=%s from=%s to=%s", maskDeviceToken(d.DeviceToken), current, alternate)
			return retryRes, nil
		}
		if IsInvalidDevice(retryErr) {
			return nil, s.deleteInvalidDevice(d, retryErr)
		}
		return nil, retryErr
	}
	if IsInvalidDevice(err) {
		return nil, s.deleteInvalidDevice(d, err)
	}
	return nil, err
}

func (s *Scheduler) updateDeviceEnvironment(token, environment string) error {
	sess := db.NewSession()
	defer sess.Close()
	if _, err := UpdateDeviceEnvironment(sess, token, environment); err != nil {
		return err
	}
	return sess.Commit()
}

func (s *Scheduler) deleteInvalidDevice(d *Device, cause error) error {
	sess := db.NewSession()
	defer sess.Close()
	if _, delErr := DeleteDeviceByToken(sess, d.DeviceToken); delErr != nil {
		return fmt.Errorf("%w (delete invalid device: %v)", cause, delErr)
	}
	if delErr := sess.Commit(); delErr != nil {
		return fmt.Errorf("%w (commit invalid device deletion: %v)", cause, delErr)
	}
	return cause
}

func logSendSuccess(kind string, taskID int64, date string, d *Device, res *SendResult) {
	apnsID := ""
	if res != nil {
		apnsID = res.APNsID
	}
	log.Infof("[APNs] push delivered kind=%s task_id=%d date=%s environment=%s apns_id=%s device_token=%s",
		kind, taskID, date, d.Environment, apnsID, maskDeviceToken(d.DeviceToken))
}

func logSendError(kind string, taskID int64, d *Device, err error) {
	if IsInvalidDevice(err) {
		log.Warningf("[APNs] removed invalid device kind=%s platform=%s environment=%s task_id=%d error=%s", kind, d.Platform, d.Environment, taskID, err)
		return
	}
	log.Errorf("[APNs] send failed kind=%s platform=%s environment=%s task_id=%d error=%s", kind, d.Platform, d.Environment, taskID, err)
}
