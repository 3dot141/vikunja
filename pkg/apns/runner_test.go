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
	"path/filepath"
	"testing"

	"code.vikunja.io/api/pkg/apns"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStartSchedulerLogsMissingPrivateKeyAtStartup(t *testing.T) {
	missingPath := filepath.Join(t.TempDir(), "missing-AuthKey.p8")
	cfg := loadConfigWithEnv(t, map[string]string{
		"VIKUNJA_APNS_ENABLED":          "true",
		"VIKUNJA_APNS_TEAM_ID":          "TEAMID1234",
		"VIKUNJA_APNS_KEY_ID":           "KEYID12345",
		"VIKUNJA_APNS_PRIVATE_KEY_PATH": missingPath,
	})
	require.True(t, cfg.Enabled)

	readLog := captureStandardLog(t)
	stop := apns.StartScheduler(context.Background())
	stop()

	logs := readLog()
	assert.Contains(t, logs, "[APNs] startup key check failed")
	assert.Contains(t, logs, "read private key")
}
