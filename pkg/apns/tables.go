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

import "time"

const deliveryRetention = 30 * 24 * time.Hour

// Device is a registered APNs device and its notification preferences.
type Device struct {
	ID                      int64     `xorm:"bigint autoincr not null unique pk" json:"id"`
	UserID                  int64     `xorm:"bigint not null index" json:"user_id"`
	DeviceToken             string    `xorm:"varchar(255) not null unique" json:"device_token"`
	Platform                string    `xorm:"varchar(32) not null" json:"platform"`
	Environment             string    `xorm:"varchar(32) not null" json:"environment"`
	BundleID                string    `xorm:"varchar(255) null" json:"bundle_id"`
	Timezone                string    `xorm:"varchar(128) null" json:"timezone"`
	Locale                  string    `xorm:"varchar(32) null" json:"locale"`
	TaskRemindersEnabled    bool      `xorm:"bool not null default true" json:"task_reminders_enabled"`
	DailySummaryEnabled     bool      `xorm:"bool not null default true" json:"daily_summary_enabled"`
	DailySummaryHour        int       `xorm:"int not null default 8" json:"daily_summary_hour"`
	DailySummaryMinute      int       `xorm:"int not null default 30" json:"daily_summary_minute"`
	AfternoonSummaryEnabled bool      `xorm:"bool not null default false" json:"afternoon_summary_enabled"`
	AfternoonSummaryHour    int       `xorm:"int not null default 14" json:"afternoon_summary_hour"`
	AfternoonSummaryMinute  int       `xorm:"int not null default 0" json:"afternoon_summary_minute"`
	Created                 time.Time `xorm:"created not null" json:"created"`
	Updated                 time.Time `xorm:"updated not null" json:"updated"`
}

// TableName returns the table name for registered devices.
func (*Device) TableName() string {
	return "apns_devices"
}

// Delivery records one successfully delivered deduplication key.
type Delivery struct {
	DedupKey    string    `xorm:"varchar(255) not null pk" json:"dedup_key"`
	DeliveredAt time.Time `xorm:"datetime not null index 'delivered_at'" json:"delivered_at"`
}

// TableName returns the table name for delivery records.
func (*Delivery) TableName() string {
	return "apns_deliveries"
}

// GetTables returns the APNs table entities to sync/create.
func GetTables() []any {
	return []any{&Device{}, &Delivery{}}
}
