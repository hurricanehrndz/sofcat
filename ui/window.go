package main

import (
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
)

// The window's size at launch without a screen to fit, and the largest it
// starts at on a big one.
const (
	defaultWidth  = 1100
	defaultHeight = 760
	maxWidth      = 1440
)

// initialSize is the window's size at launch on a screen whose work area
// (the screen less the menu bar, Dock or taskbar) is workW by workH: 3:2,
// as large as fits in 80% of the width and 85% of the height, at most
// 1440x960 and never under the minimum. With no work area it is the fixed
// default.
func initialSize(workW, workH, minW, minH int) (int, int) {
	if workW <= 0 || workH <= 0 {
		return defaultWidth, defaultHeight
	}
	width := min(workW*80/100, workH*85/100*3/2, maxWidth)
	return max(width, minW), max(width*2/3, minH)
}

// primaryWorkArea is the primary screen's work area, or 0x0 without one.
// macOS lists the screens in a listener of its own on the launch event,
// and Wails runs that beside ours, so this waits up to a second for the
// list. Past that the window opens at the default size; Windows lists the
// screens in application.New, before any of this runs.
func primaryWorkArea(app *application.App) (int, int) {
	deadline := time.Now().Add(time.Second)
	for {
		if screen := app.Screen.GetPrimary(); screen != nil {
			return screen.WorkArea.Width, screen.WorkArea.Height
		}
		if time.Now().After(deadline) {
			return 0, 0
		}
		time.Sleep(20 * time.Millisecond)
	}
}
