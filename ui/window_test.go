package main

import "testing"

// The window should open comfortably on the screen it lands on: big
// enough to use on a laptop, not swamping a large monitor, and never under
// the minimum the layout needs, even on a small, scaled-up screen.
func TestInitialSize(t *testing.T) {
	tests := []struct {
		name         string
		workW, workH int
		minW, minH   int
		wantW, wantH int
	}{
		{"13-inch MacBook Air", 1470, 830, 960, 640, 1057, 704},
		{"1440x900 Mac", 1440, 820, 960, 640, 1045, 696},
		{"1080p Windows at 100%", 1920, 1040, 720, 440, 1326, 884},
		{"1440p and larger stop at the cap", 2560, 1400, 720, 440, 1440, 960},
		{"1366x768 at 100%", 1366, 728, 720, 440, 927, 618},
		{"1366x768 at 150% keeps the minimum", 910, 478, 720, 440, 720, 440},
		{"a small Mac screen keeps the Mac minimum", 1280, 700, 960, 640, 960, 640},
		{"no screen found", 0, 0, 720, 440, defaultWidth, defaultHeight},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			w, h := initialSize(tt.workW, tt.workH, tt.minW, tt.minH)
			if w != tt.wantW || h != tt.wantH {
				t.Fatalf("initialSize(%d, %d) = %dx%d, want %dx%d", tt.workW, tt.workH, w, h, tt.wantW, tt.wantH)
			}
			if w < tt.minW || h < tt.minH {
				t.Fatalf("%dx%d is under the minimum %dx%d", w, h, tt.minW, tt.minH)
			}
		})
	}
}
