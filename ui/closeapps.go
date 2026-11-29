package main

import (
	"context"
	"time"

	"github.com/hurricanehrndz/sofcat/pkg/status"
)

// maxCloseApps bounds one CloseBlockingApps call; an item's blocking_apps
// list is a handful of names.
const maxCloseApps = 32

// Seams for tests.
var (
	closeApps         = status.CloseBlockingApps
	runningApps       = status.RunningBlockingApps
	closePollInterval = 500 * time.Millisecond
	closeTimeout      = 10 * time.Second
)

// closeAndWait asks apps to close, then polls until none is running or
// closeTimeout passes, and returns those still running, never nil. The check
// is machine-wide, as the service's gate is, so an app another user has open
// is reported as still running.
func closeAndWait(ctx context.Context, apps []string) ([]string, error) {
	if err := closeApps(apps); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(closeTimeout)
	for {
		running, err := runningApps(apps)
		if err != nil {
			return nil, err
		}
		if len(running) == 0 {
			return []string{}, nil
		}
		if !time.Now().Before(deadline) {
			return running, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(closePollInterval):
		}
	}
}
