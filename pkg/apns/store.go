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
	"time"

	"xorm.io/xorm"
)

// GetDeviceByToken returns the registered device for token, if any.
func GetDeviceByToken(s *xorm.Session, token string) (*Device, bool, error) {
	d := &Device{}
	has, err := s.Where("device_token = ?", token).Get(d)
	if err != nil {
		return nil, false, err
	}
	return d, has, nil
}

// UpsertDevice inserts a new device or updates the existing row for its token.
// An existing row keeps its id and created timestamp; ownership is moved to
// d.UserID as requested by an authenticated registration.
func UpsertDevice(s *xorm.Session, d *Device) (*Device, error) {
	existing, has, err := GetDeviceByToken(s, d.DeviceToken)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	if !has {
		d.ID = 0
		if d.Created.IsZero() {
			d.Created = now
		}
		d.Updated = now
		if _, err := s.Insert(d); err != nil {
			return nil, err
		}
		return d, nil
	}

	existing.UserID = d.UserID
	existing.Platform = d.Platform
	existing.Environment = d.Environment
	existing.BundleID = d.BundleID
	existing.Timezone = d.Timezone
	existing.Locale = d.Locale
	existing.TaskRemindersEnabled = d.TaskRemindersEnabled
	existing.DailySummaryEnabled = d.DailySummaryEnabled
	existing.DailySummaryHour = d.DailySummaryHour
	existing.DailySummaryMinute = d.DailySummaryMinute
	existing.AfternoonSummaryEnabled = d.AfternoonSummaryEnabled
	existing.AfternoonSummaryHour = d.AfternoonSummaryHour
	existing.AfternoonSummaryMinute = d.AfternoonSummaryMinute
	existing.Updated = now
	if _, err := s.ID(existing.ID).AllCols().Update(existing); err != nil {
		return nil, err
	}
	return existing, nil
}

// ListDevicesByUser returns the devices registered for userID, ordered by id.
func ListDevicesByUser(s *xorm.Session, userID int64) ([]*Device, error) {
	devices := make([]*Device, 0)
	err := s.Where("user_id = ?", userID).OrderBy("id ASC").Find(&devices)
	if err != nil {
		return nil, err
	}
	return devices, nil
}

// ListAllDevices returns every registered device, ordered by id.
func ListAllDevices(s *xorm.Session) ([]*Device, error) {
	devices := make([]*Device, 0)
	err := s.OrderBy("id ASC").Find(&devices)
	if err != nil {
		return nil, err
	}
	return devices, nil
}

// UpdateDeviceEnvironment persists the APNs environment for a device token.
func UpdateDeviceEnvironment(s *xorm.Session, token, environment string) (int64, error) {
	return s.Where("device_token = ?", token).
		Cols("environment", "updated").
		Update(&Device{Environment: environment, Updated: time.Now().UTC()})
}

// DeleteDeviceForUser removes token only when it belongs to userID.
func DeleteDeviceForUser(s *xorm.Session, userID int64, token string) (int64, error) {
	return s.Where("user_id = ? AND device_token = ?", userID, token).Delete(&Device{})
}

// DeleteDeviceByToken removes a device regardless of owner (used for invalid tokens).
func DeleteDeviceByToken(s *xorm.Session, token string) (int64, error) {
	return s.Where("device_token = ?", token).Delete(&Device{})
}

// IsDelivered reports whether dedupKey already has a delivery record.
func IsDelivered(s *xorm.Session, dedupKey string) (bool, error) {
	return s.Where("dedup_key = ?", dedupKey).Exist(&Delivery{})
}

// MarkDelivered records dedupKey as delivered at the given time. Re-marking an
// existing key is a no-op.
func MarkDelivered(s *xorm.Session, dedupKey string, at time.Time) error {
	exists, err := IsDelivered(s, dedupKey)
	if err != nil || exists {
		return err
	}
	_, err = s.Insert(&Delivery{DedupKey: dedupKey, DeliveredAt: at.UTC()})
	if err != nil {
		// Another process may have inserted the same key concurrently.
		if nowExists, checkErr := IsDelivered(s, dedupKey); checkErr == nil && nowExists {
			return nil
		}
	}
	return err
}

// PruneDeliveries deletes delivery records older than before.
func PruneDeliveries(s *xorm.Session, before time.Time) (int64, error) {
	return s.Where("delivered_at < ?", before.UTC()).Delete(&Delivery{})
}
