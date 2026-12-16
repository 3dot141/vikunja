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

package migration

import (
	"testing"
	"time"

	"code.vikunja.io/api/pkg/apns"
	"code.vikunja.io/api/pkg/db"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCreateAPNSTables20261216223000(t *testing.T) {
	x, err := db.CreateTestEngine()
	require.NoError(t, err)
	require.NoError(t, x.DropTables(apns.GetTables()...))
	t.Cleanup(func() {
		_ = x.DropTables(apns.GetTables()...)
	})

	require.NoError(t, createAPNSTables20261216223000(x))
	// Migrations must be idempotent when re-run on an existing schema.
	require.NoError(t, createAPNSTables20261216223000(x))

	for _, table := range []string{"apns_devices", "apns_deliveries"} {
		exists, err := x.IsTableExist(table)
		require.NoError(t, err)
		assert.True(t, exists, table)
	}

	now := time.Now().UTC()
	device := &apns.Device{
		UserID:                  1,
		DeviceToken:             "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Platform:                "ios",
		Environment:             "production",
		BundleID:                "com.yes365.atask",
		Timezone:                "Asia/Shanghai",
		Locale:                  "zh-Hans",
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
	_, err = x.Insert(device)
	require.NoError(t, err)
	assert.NotZero(t, device.ID)

	_, err = x.Insert(&apns.Delivery{DedupKey: "task:1:abc:2:3", DeliveredAt: now})
	require.NoError(t, err)
	count, err := x.Table("apns_deliveries").Count()
	require.NoError(t, err)
	assert.EqualValues(t, 1, count)
}
