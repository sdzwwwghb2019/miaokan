//go:build windows

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"time"
	"unsafe"

	"litv/internal/app"
)

// Single instance (v1.0.5, replacing multi-open). The claim is scoped
// to the exe file name: the shipped MeowWatch.exe blocks its own
// second launch, while differently-named test builds stay independent
// (they also swap-update only themselves). A named event lets a
// second launch ask the running instance to surface its window —
// which doubles as the way back when the boss key hid it.

var kernel32 = syscall.NewLazyDLL("kernel32.dll")

var (
	procCreateMutexW     = kernel32.NewProc("CreateMutexW")
	procCreateEventW     = kernel32.NewProc("CreateEventW")
	procOpenEventW       = kernel32.NewProc("OpenEventW")
	procSetEvent         = kernel32.NewProc("SetEvent")
	procWaitForSingleObj = kernel32.NewProc("WaitForSingleObject")
	procCloseHandle      = kernel32.NewProc("CloseHandle")
	procIsIconic         = user32.NewProc("IsIconic")
)

const errorAlreadyExists = 183

var (
	instanceMutexHandle uintptr // held for the process lifetime
	instanceShowEvent   uintptr // created by the primary instance
)

func instanceNames() (mutexName, eventName string) {
	base := "MeowWatch.exe"
	if exe, err := os.Executable(); err == nil && exe != "" {
		base = filepath.Base(exe)
	}
	return "LiteV-Instance-" + base, "LiteV-ShowWindow-" + base
}

// claimInstance reports whether this process is the one instance and
// may run. A normal second launch signals the running instance to
// show its window and returns false. A successor launched by the
// updater (app.RelaunchArg) waits for the old process to exit and
// release the claim; if the old process somehow never lets go, the
// successor proceeds anyway after the deadline — a duplicate is
// better than an update that never lands.
func claimInstance() bool {
	fromUpdate := false
	for _, a := range os.Args[1:] {
		if a == app.RelaunchArg {
			fromUpdate = true
		}
	}
	mutexName, eventName := instanceNames()
	deadline := time.Now().Add(15 * time.Second)
	for {
		namePtr, err := syscall.UTF16PtrFromString(mutexName)
		if err != nil {
			return true
		}
		h, _, callErr := procCreateMutexW.Call(0, 0, uintptr(unsafe.Pointer(namePtr)))
		if h == 0 {
			return true // cannot even ask; run rather than never open
		}
		if errno, ok := callErr.(syscall.Errno); !ok || errno != errorAlreadyExists {
			instanceMutexHandle = h
			if evPtr, err := syscall.UTF16PtrFromString(eventName); err == nil {
				if ev, _, _ := procCreateEventW.Call(0, 0, 0, uintptr(unsafe.Pointer(evPtr))); ev != 0 {
					instanceShowEvent = ev
				}
			}
			return true
		}
		procCloseHandle.Call(h)
		if fromUpdate && time.Now().Before(deadline) {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		if fromUpdate {
			return true
		}
		// Normal second launch: ask the running instance to surface.
		if evPtr, err := syscall.UTF16PtrFromString(eventName); err == nil {
			const eventModifyState = 0x0002
			if ev, _, _ := procOpenEventW.Call(eventModifyState, 0, uintptr(unsafe.Pointer(evPtr))); ev != 0 {
				procSetEvent.Call(ev)
				procCloseHandle.Call(ev)
			}
		}
		return false
	}
}

// watchInstanceShow waits for second-launch signals and surfaces the
// window. Runs on its own goroutine; the Win32 calls it makes are
// safe from a non-UI thread.
func watchInstanceShow(hwnd uintptr) {
	if instanceShowEvent == 0 {
		return
	}
	const infinite = 0xFFFFFFFF
	for {
		ret, _, _ := procWaitForSingleObj.Call(instanceShowEvent, infinite)
		if ret != 0 {
			return
		}
		revealMainWindow(hwnd)
	}
}

// revealMainWindow brings the app window back into view: unhide it
// when the boss key hid it, restore it when minimized, and in all
// cases pulse it to the front (a plain ShowWindow can leave it
// sitting behind other windows once focus has moved elsewhere).
func revealMainWindow(hwnd uintptr) {
	if bossKey.hidden.Load() {
		toggleBossKey()
		return
	}
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		procShowWindow.Call(hwnd, swRestore)
	} else {
		procShowWindow.Call(hwnd, swShow)
	}
	bringWindowToFront(hwnd)
}

// bringWindowToFront puts the window in front WITHOUT the topmost
// pulse trick — the pulse visibly flickered (Si, round 31 test:
// 多次点击 exe 只显示软件在最前即可，不要闪). Instead, attach the
// calling thread to the current foreground window's thread, which
// makes SetForegroundWindow honor the request from a background
// process, then detach.
var (
	procGetForegroundWindow      = user32.NewProc("GetForegroundWindow")
	procGetWindowThreadProcessId = user32.NewProc("GetWindowThreadProcessId")
	procAttachThreadInput        = user32.NewProc("AttachThreadInput")
	procBringWindowToTop         = user32.NewProc("BringWindowToTop")
	procGetCurrentThreadId       = kernel32.NewProc("GetCurrentThreadId")
)

func bringWindowToFront(hwnd uintptr) {
	fg, _, _ := procGetForegroundWindow.Call()
	if fg == hwnd {
		return
	}
	var fgThread uintptr
	if fg != 0 {
		fgThread, _, _ = procGetWindowThreadProcessId.Call(fg, 0)
	}
	cur, _, _ := procGetCurrentThreadId.Call()
	attached := false
	if fgThread != 0 && fgThread != cur {
		if ok, _, _ := procAttachThreadInput.Call(fgThread, cur, 1); ok != 0 {
			attached = true
		}
	}
	procBringWindowToTop.Call(hwnd)
	procSetForeground.Call(hwnd)
	if attached {
		procAttachThreadInput.Call(fgThread, cur, 0)
	}
}
