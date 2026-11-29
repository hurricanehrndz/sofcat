package status

import (
	"errors"
	"reflect"
	"testing"
)

// TestMatchBlockingApps verifies the case-insensitive, ".exe"-optional matching
// contract on both sides (spec R6): "Notepad", "notepad.exe", and "NOTEPAD.EXE"
// all match a running "notepad.exe".
func TestMatchBlockingApps(t *testing.T) {
	running := []string{"notepad.exe", "explorer.exe"}

	cases := []struct {
		name string
		apps []string
		want []string
	}{
		{"bare name", []string{"Notepad"}, []string{"Notepad"}},
		{"with .exe", []string{"notepad.exe"}, []string{"notepad.exe"}},
		{"upper .exe", []string{"NOTEPAD.EXE"}, []string{"NOTEPAD.EXE"}},
		{"not running", []string{"firefox"}, nil},
		{"mixed", []string{"firefox", "Notepad"}, []string{"Notepad"}},
		{"empty", nil, nil},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := matchBlockingApps(tc.apps, running)
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("matchBlockingApps(%v) = %v, want %v", tc.apps, got, tc.want)
			}
		})
	}
}

// TestClosablePIDs verifies only the caller's own session's instances of a
// blocking app are picked for closing: a user must never close another
// signed-in user's app, and a process whose session is unknown is left alone.
func TestClosablePIDs(t *testing.T) {
	procs := []process{
		{pid: 10, exe: "notepad.exe"},  // own session
		{pid: 11, exe: "NOTEPAD.EXE"},  // another user's session
		{pid: 12, exe: "explorer.exe"}, // own session, not blocking
		{pid: 13, exe: "notepad.exe"},  // session unreadable
	}
	sessions := map[uint32]uint32{10: 1, 11: 2, 12: 1}
	sessionOf := func(pid uint32) (uint32, error) {
		s, ok := sessions[pid]
		if !ok {
			return 0, errors.New("access denied")
		}
		return s, nil
	}

	got := closablePIDs([]string{"Notepad"}, procs, 1, sessionOf)
	if want := map[uint32]struct{}{10: {}}; !reflect.DeepEqual(got, want) {
		t.Errorf("closablePIDs = %v, want %v", got, want)
	}
}
