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
	"code.vikunja.io/api/pkg/apns"

	"src.techknowlogick.com/xormigrate"
	"xorm.io/xorm"
)

func createAPNSTables20261216223000(tx *xorm.Engine) error {
	return tx.Sync2(apns.GetTables()...) //nolint:forbidigo // brand-new tables, nothing to drop
}

func init() {
	migrations = append(migrations, &xormigrate.Migration{
		ID:          "20261216223000",
		Description: "Create APNs device registration and delivery deduplication tables",
		Migrate:     createAPNSTables20261216223000,
		Rollback: func(tx *xorm.Engine) error {
			return tx.DropTables(apns.GetTables()...)
		},
	})
}
