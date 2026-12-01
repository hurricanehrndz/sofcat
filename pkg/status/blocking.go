package status

import (
	"path/filepath"
	"strings"
)

// matchBlockingApps returns the subset of apps whose normalized image name is
// currently running. Both sides are lowercased and a trailing ".exe" is
// stripped, so "Notepad", "notepad.exe", and "NOTEPAD.EXE" all match a running
// "notepad.exe" (spec R6). Kept build-tag-free so it is testable on any OS; the
// Windows-only file supplies the real process snapshot.
func matchBlockingApps(apps, running []string) []string {
	runningSet := make(map[string]struct{}, len(running))
	for _, name := range running {
		runningSet[normalizeApp(name)] = struct{}{}
	}
	var blocking []string
	for _, app := range apps {
		if _, ok := runningSet[normalizeApp(app)]; ok {
			blocking = append(blocking, app)
		}
	}
	return blocking
}

func normalizeApp(name string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".exe")
}

// process is one entry of a process snapshot: its ID and image name.
type process struct {
	pid uint32
	exe string
}

// isBlockingApp reports whether the image name exe, a bare name or a full
// path, is one of apps, matched as matchBlockingApps does.
func isBlockingApp(apps []string, exe string) bool {
	return len(matchBlockingApps(apps, []string{filepath.Base(exe)})) > 0
}

// closablePIDs returns the IDs of the processes in procs that run one of apps
// in session, the caller's own: a user may close their own apps, never another
// session's. A process whose session cannot be read is left out.
func closablePIDs(apps []string, procs []process, session uint32, sessionOf func(uint32) (uint32, error)) map[uint32]struct{} {
	pids := make(map[uint32]struct{})
	for _, p := range procs {
		if !isBlockingApp(apps, p.exe) {
			continue
		}
		if s, err := sessionOf(p.pid); err == nil && s == session {
			pids[p.pid] = struct{}{}
		}
	}
	return pids
}
