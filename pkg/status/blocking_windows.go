//go:build windows
// +build windows

package status

import (
	"errors"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const wmClose = 0x0010

var (
	procPostMessageW = windows.NewLazySystemDLL("user32.dll").NewProc("PostMessageW")

	// closeMu guards closeTargets and closeApps, which the one EnumWindows
	// callback reads: a callback made per call would use up the runtime's
	// fixed callback slots.
	closeMu      sync.Mutex
	closeTargets map[uint32]struct{}
	closeApps    []string
	closeWindow  = windows.NewCallback(func(hwnd windows.HWND, _ uintptr) uintptr {
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err == nil && windows.IsWindowVisible(hwnd) {
			// The image is checked again: the snapshot's PID may since have
			// been reused by another program.
			if _, ok := closeTargets[pid]; ok && isBlockingApp(closeApps, processImage(pid)) {
				// A post to an elevated app's window fails (UIPI); the app
				// stays running and the caller reports it as such.
				_, _, _ = procPostMessageW.Call(uintptr(hwnd), wmClose, 0, 0)
			}
		}
		return 1 // continue enumerating
	})
)

// RunningBlockingApps returns the subset of apps currently running, matched by
// process image name (case-insensitive, trailing ".exe" optional on both
// sides — spec R6). It takes a single Toolhelp32 process snapshot per call.
//
// ponytail: one snapshot per gated item — a run gating N items takes N
// snapshots. Upgrade path: cache one snapshot per run and pass it in if this
// ever shows up in a profile.
func RunningBlockingApps(apps []string) ([]string, error) {
	if len(apps) == 0 {
		return nil, nil
	}
	procs, err := processes()
	if err != nil {
		return nil, err
	}
	running := make([]string, 0, len(procs))
	for _, p := range procs {
		running = append(running, p.exe)
	}
	return matchBlockingApps(apps, running), nil
}

// CloseBlockingApps asks the caller's own session's instances of apps to
// close, as their window's close button would: it posts WM_CLOSE to each of
// their visible top-level windows and returns without waiting. It never
// terminates a process, so an app may ask to save or decline to close.
func CloseBlockingApps(apps []string) error {
	if len(apps) == 0 {
		return nil
	}
	procs, err := processes()
	if err != nil {
		return err
	}
	var session uint32
	if err := windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session); err != nil {
		return err
	}
	pids := closablePIDs(apps, procs, session, func(pid uint32) (uint32, error) {
		var s uint32
		err := windows.ProcessIdToSessionId(pid, &s)
		return s, err
	})
	if len(pids) == 0 {
		return nil
	}
	closeMu.Lock()
	defer closeMu.Unlock()
	closeTargets, closeApps = pids, apps
	defer func() { closeTargets, closeApps = nil, nil }()
	return windows.EnumWindows(closeWindow, nil)
}

// processes takes one Toolhelp32 snapshot of the running processes.
func processes() ([]process, error) {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()

	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))

	var procs []process
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		procs = append(procs, process{pid: entry.ProcessID, exe: windows.UTF16ToString(entry.ExeFile[:])})
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, err
	}
	return procs, nil
}

// processImage is pid's full image path, or "" when it cannot be read.
func processImage(pid uint32) string {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, pid)
	if err != nil {
		return ""
	}
	defer func() { _ = windows.CloseHandle(h) }()
	var buf [windows.MAX_LONG_PATH]uint16
	size := uint32(windows.MAX_LONG_PATH)
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return ""
	}
	return windows.UTF16ToString(buf[:size])
}
