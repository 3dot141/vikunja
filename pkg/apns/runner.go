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
	"sync"

	"code.vikunja.io/api/pkg/log"
)

// StartScheduler starts the APNs background scheduler when APNs is enabled.
// The returned function cancels the scheduler and waits for it to stop; it is
// safe to call multiple times and is a no-op when APNs is disabled.
func StartScheduler(ctx context.Context) func() {
	cfg := LoadConfig()
	if !cfg.Enabled {
		log.Debug("[APNs] push delivery disabled")
		return func() {}
	}
	client, err := NewClient(ClientConfig{
		TeamID:         cfg.TeamID,
		KeyID:          cfg.KeyID,
		PrivateKeyPath: cfg.PrivateKeyPath,
		BundleID:       cfg.BundleID,
		SandboxHost:    cfg.SandboxHost,
		ProductionHost: cfg.ProductionHost,
	})
	if err != nil {
		log.Errorf("[APNs] could not initialize client, push delivery disabled: %s", err)
		return func() {}
	}
	if _, err := client.ProviderJWT(); err != nil {
		log.Errorf("[APNs] startup key check failed: %s", err)
		return func() {}
	}
	scheduler := NewScheduler(cfg, client, &DBTaskSource{})
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		scheduler.Run(runCtx)
	}()
	log.Infof("[APNs] scheduler started (poll=%s lookback=%s grace=%s)", cfg.PollInterval, cfg.TriggerLookback, cfg.TriggerGrace)

	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}
