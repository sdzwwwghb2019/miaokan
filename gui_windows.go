//go:build windows

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	webview2 "github.com/jchv/go-webview2"

	"litv/internal/app"
)

// webViewDataPath pins the WebView2 profile (browser cache, cookies,
// localStorage) to the OS cache area, %LOCALAPPDATA%\MeowWatch\
// WebView2. The library default instead drops a folder named after
// the exe straight into %APPDATA% — browser cache sitting in the
// config area, plus a brand-new folder for every renamed exe.
//
// A profile left at a legacy location is moved over on first run, so
// existing users keep their localStorage. Legacy spots, newest
// first: the v1.0.5-era pinned path (%LOCALAPPDATA%\LiteV\WebView2,
// pre-rename) and the library default (%APPDATA%\<exe name>). If a
// move fails (profile locked by another instance, cross-volume
// error), the legacy path is used for this launch and the move is
// retried next time — the profile is never abandoned mid-flight.
func webViewDataPath() string {
	cacheDir, err := os.UserCacheDir()
	if err != nil || cacheDir == "" {
		return "" // library default; better than not opening at all
	}
	newPath := filepath.Join(cacheDir, "MeowWatch", "WebView2")
	if _, err := os.Stat(newPath); err == nil {
		return newPath
	}
	candidates := []string{
		filepath.Join(cacheDir, "LiteV", "WebView2"),
		legacyWebViewProfilePath(),
	}
	for _, legacy := range candidates {
		if legacy == "" || legacy == newPath {
			continue
		}
		if _, err := os.Stat(legacy); err != nil {
			continue
		}
		return migrateProfileDir(legacy, newPath)
	}
	return newPath
}

// migrateProfileDir moves a legacy WebView2 profile to its new home:
// rename when possible, a staged copy otherwise. Returns the path to
// use for this launch (the legacy one when the move could not land).
func migrateProfileDir(legacy, newPath string) string {
	if err := os.MkdirAll(filepath.Dir(newPath), 0o755); err != nil {
		return legacy
	}
	if err := os.Rename(legacy, newPath); err == nil {
		return newPath
	}
	// Rename failed: copy via a staging sibling, then swap in.
	staging := newPath + ".migrating"
	_ = os.RemoveAll(staging)
	if err := copyDirTree(legacy, staging); err != nil {
		_ = os.RemoveAll(staging)
		return legacy
	}
	if err := os.Rename(staging, newPath); err != nil {
		_ = os.RemoveAll(staging)
		return legacy
	}
	_ = os.RemoveAll(legacy)
	return newPath
}

// legacyWebViewProfilePath is where go-webview2 puts the profile when
// no DataPath is given: %APPDATA%\<exe file name>.
func legacyWebViewProfilePath() string {
	appData := os.Getenv("AppData")
	if appData == "" {
		return ""
	}
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Join(appData, filepath.Base(exe))
}

func copyDirTree(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		_ = out.Close()
		return err
	})
}

// runApp opens the WebView2 window. When the user closes it, Run returns
// and main exits — the whole process (server included) goes away with it.
func runApp(url string) {
	w := webview2.NewWithOptions(webview2.WebViewOptions{Debug: false, DataPath: webViewDataPath()})
	if w == nil {
		// WebView2 runtime missing: say so in plain language before
		// exiting — a silent exit reads as "the app is broken".
		showMessageBox("喵看 打不开啦",
			"喵看 需要 WebView2 运行时才能打开窗口。你的电脑好像还没装——装好后再打开我就行啦。\n"+
				"下载地址：https://developer.microsoft.com/microsoft-edge/webview2/")
		return
	}
	defer w.Destroy()
	w.SetTitle("喵看")
	w.SetSize(1280, 800, webview2.HintNone)

	// Host-side true fullscreen for the player (implemented below):
	// the page's own fullscreen would only fill the app window, so JS
	// routes fullscreen requests to this binding.
	hwnd := uintptr(w.Window())
	fs := &fullscreenState{}
	_ = w.Bind("litevToggleFullscreen", func(enter bool) (bool, error) {
		return fs.toggle(hwnd, enter), nil
	})

	// Frameless integrated chrome (implemented below): the native
	// caption is removed and the page's own sidebar/header become the
	// title zone, with in-app min/max/close buttons wired to these
	// bindings. If subclassing fails, the window simply keeps its
	// native frame — nothing here may break startup.
	installFrameless(hwnd, fs)
	// Single instance: if the user launches the app again, the new
	// process signals us (see instance_windows.go) and exits; this
	// watcher surfaces our window, including from a boss-key hide.
	go watchInstanceShow(hwnd)
	_ = w.Bind("litevWinMinimize", func() {
		procShowWindow.Call(hwnd, swMinimize)
	})
	_ = w.Bind("litevWinToggleMaximize", func() bool {
		if isZoomed(hwnd) {
			procShowWindow.Call(hwnd, swRestore)
		} else {
			procShowWindow.Call(hwnd, swShowMaximized)
		}
		return isZoomed(hwnd)
	})
	_ = w.Bind("litevWinIsMaximized", func() bool {
		return isZoomed(hwnd)
	})
	_ = w.Bind("litevWinClose", func() {
		// The normal exit path: WM_CLOSE → the library destroys the
		// window → Run returns → the process (server included) exits.
		w.Destroy()
	})
	// 官方网站按钮（设置页关于块）：地址写死在宿主侧，页面只能触发
	// 不能改目标；用系统默认浏览器打开，不在 WebView 里跳转。
	_ = w.Bind("litevOpenOfficialSite", func() {
		openPtr, _ := syscall.UTF16PtrFromString("open")
		urlPtr, _ := syscall.UTF16PtrFromString("https://github.com/sdzwwwghb2019/miaokan")
		procShellExecute.Call(0, uintptr(unsafe.Pointer(openPtr)), uintptr(unsafe.Pointer(urlPtr)), 0, 0, swShow)
	})
	_ = w.Bind("litevWinDrag", func() {
		// Hand the drag to the OS exactly as if the user had grabbed
		// a real caption: the system move loop takes it from here
		// (including un-maximizing when a maximized window is dragged).
		procReleaseCapture.Call()
		procSendMessage.Call(hwnd, wmNcLButtonDown, htCaption, 0)
	})

	// The only frame coloring left after the caption's removal: the
	// DWM border/thumbnail edge still follows the app's dark/light
	// choice. Start dark (the app's default look); the page refines
	// it on load and on every appearance change.
	setImmersiveDarkMode(hwnd, true)
	_ = w.Bind("litevSetFrameDark", func(dark bool) {
		setImmersiveDarkMode(hwnd, dark)
	})

	// 摸鱼模式的老板键 (round 25, implemented below): the page reports
	// the stealth toggle through this binding, exactly like the frame
	// dark sync above — hotkey registered only while stealth is on, so
	// a normal user's Ctrl+` is never stolen. Turning stealth off while
	// the window is boss-hidden brings the window back first: nobody
	// gets locked out of their own app.
	bossKey.hwnd = hwnd
	bossKey.eval = func(js string) { w.Eval(js) }
	_ = w.Bind("litevSetStealth", func(on bool) {
		bossKey.on.Store(on)
		// Registration is state-tracked and idempotent: applySettings
		// re-reports the toggle on every settings change, and blindly
		// re-registering / unregistering on each report is exactly the
		// kind of churn that can leave the hotkey dead after the first
		// use. Only real transitions touch the OS.
		if on && bossKey.registered.CompareAndSwap(false, true) {
			r, _, _ := procRegisterHotKey.Call(hwnd, bossHotkeyID,
				modControlKey|modNoRepeat, vkOem3)
			if r == 0 {
				// Taken (another instance or app holds Ctrl+`):
				// don't claim registration — the next settings
				// change re-reports and retries.
				bossKey.registered.Store(false)
			}
		}
		if !on && bossKey.registered.CompareAndSwap(true, false) {
			procUnregisterHotKey.Call(hwnd, bossHotkeyID)
			if bossKey.hidden.Load() {
				procShowWindow.Call(hwnd, swShow)
				bossKey.hidden.Store(false)
			}
		}
	})

	// 配置导入/导出（round 15, implemented below): native save/open
	// dialogs pick the path; the zip itself comes from / goes to the
	// local server's backup endpoints, so the format logic stays in
	// internal/app and WebView2's own download behavior is never
	// involved. The headless build simply has no such bindings, and
	// the page says so when they're missing.
	_ = w.Bind("litevExportConfig", func() (string, error) {
		return exportConfigViaDialog(hwnd, url)
	})
	_ = w.Bind("litevImportConfig", func() (string, error) {
		return importConfigViaDialog(hwnd, url)
	})

	// 观看历史保存位置（v1.0.6）：原生文件夹选择框。取消返回 ""，
	// 页面保持原样；选中的路径回给页面，由页面走 /api/history/dir
	// 落盘（校验、合并、写测试都在后端，这里只负责弹窗）。
	_ = w.Bind("litevPickFolder", func() string {
		path, _ := pickFolderDialog(hwnd, "选一个存放观看历史的文件夹")
		return path
	})

	w.Navigate(url)
	w.Run()
}

// --- boss key （摸鱼模式， round 25) -------------------------------------------
//
// Ctrl+` (the grave key under Esc) is a GLOBAL hotkey, registered only
// while 摸鱼模式 is on — the page drives registration through the
// litevSetStealth binding, mirroring the frame-dark sync. WM_HOTKEY is
// intercepted in the frameless WndProc below. One press hides the
// window completely (no taskbar button) after pausing the video and
// closing any picture-in-picture window via Eval; the next press
// brings the window back, still paused — restoring must never blare
// sound at the wrong moment, so resuming is the user's own click.
const (
	wmHotkey      = 0x0312
	bossHotkeyID  = 1
	modControlKey = 0x0002
	modNoRepeat   = 0x4000
	vkOem3        = 0xC0 // VK_OEM_3: the `~ key
)

type bossKeyState struct {
	hwnd       uintptr
	eval       func(string)
	on         atomic.Bool
	hidden     atomic.Bool
	registered atomic.Bool
}

var bossKey bossKeyState

func toggleBossKey() {
	if bossKey.hwnd == 0 || !bossKey.on.Load() {
		return
	}
	if bossKey.hidden.Load() {
		procShowWindow.Call(bossKey.hwnd, swShow)
		// 拉到最前，光 ShowWindow 不够：窗口藏起来之后焦点早被别的
		// 程序拿走了，恢复出来的窗口可能静静躺在别人身后，看着就像
		// "按了没反应"（Si v2 实测：第一次能藏，后面按了没动静——
		// 其实窗口在别的窗口背后反复藏/现）。bringWindowToFront 用
		// 线程贴附让 SetForegroundWindow 生效，不用置顶脉冲（会闪）。
		bringWindowToFront(bossKey.hwnd)
		bossKey.hidden.Store(false)
		return
	}
	if bossKey.eval != nil {
		bossKey.eval(`(function(){var v=document.getElementById('video');if(v&&!v.paused){v.pause();}if(document.pictureInPictureElement){document.exitPictureInPicture();}})()`)
	}
	procShowWindow.Call(bossKey.hwnd, swHide)
	bossKey.hidden.Store(true)
}

// --- true fullscreen (Win32) -------------------------------------------------
//
// Classic borderless-fullscreen recipe: on enter, save the window
// placement and style, strip WS_OVERLAPPEDWINDOW (caption, frame, …),
// and stretch the window over the whole monitor rect; on exit, put the
// style and placement back. State is kept here so repeated calls are
// idempotent. The binding callback runs on the UI thread, which is the
// right thread for these calls; the mutex only guards the saved state.

var user32 = syscall.NewLazyDLL("user32.dll")
var shell32 = syscall.NewLazyDLL("shell32.dll")

var procShellExecute = shell32.NewProc("ShellExecuteW")

var (
	procGetWindowPlacement = user32.NewProc("GetWindowPlacement")
	procSetWindowPlacement = user32.NewProc("SetWindowPlacement")
	procGetWindowLong      = user32.NewProc("GetWindowLongW")
	procSetWindowLong      = user32.NewProc("SetWindowLongW")
	procSetWindowPos       = user32.NewProc("SetWindowPos")
	procMonitorFromWindow  = user32.NewProc("MonitorFromWindow")
	procGetMonitorInfo     = user32.NewProc("GetMonitorInfoW")
	procShowWindow         = user32.NewProc("ShowWindow")
	procMessageBox         = user32.NewProc("MessageBoxW")
	procSetWindowLongPtr   = user32.NewProc("SetWindowLongPtrW")
	procCallWindowProc     = user32.NewProc("CallWindowProcW")
	procDefWindowProc      = user32.NewProc("DefWindowProcW")
	procGetWindowRect      = user32.NewProc("GetWindowRect")
	procIsZoomed           = user32.NewProc("IsZoomed")
	procReleaseCapture     = user32.NewProc("ReleaseCapture")
	procSendMessage        = user32.NewProc("SendMessageW")
	procRegisterHotKey     = user32.NewProc("RegisterHotKey")
	procUnregisterHotKey   = user32.NewProc("UnregisterHotKey")
	procSetForeground      = user32.NewProc("SetForegroundWindow")
	procGetSystemMetrics   = user32.NewProc("GetSystemMetrics")
)

const mbIconExclamation = 0x00000030 // MB_ICONEXCLAMATION

// showMessageBox pops a native message box. Best-effort only: if the
// proc can't be found or the strings can't be encoded, it quietly
// does nothing — it runs on the WebView2-missing exit path and must
// never take normal startup down with it.
func showMessageBox(title, text string) {
	defer func() { _ = recover() }()
	if err := procMessageBox.Find(); err != nil {
		return
	}
	t, err := syscall.UTF16PtrFromString(text)
	if err != nil {
		return
	}
	c, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return
	}
	procMessageBox.Call(0,
		uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(c)),
		uintptr(mbIconExclamation))
}

const (
	wsOverlappedWindow = 0x00CF0000 // WS_OVERLAPPED|CAPTION|SYSMENU|THICKFRAME|MINIMIZEBOX|MAXIMIZEBOX

	swpNoSize        = 0x0001
	swpNoMove        = 0x0002
	swpShowWindow    = 0x0040
	swpNoZOrder      = 0x0004
	swpNoOwnerZOrder = 0x0200
	swpFrameChanged  = 0x0020

	monitorDefaultToNearest = 2

	swRestore       = 9
	swShowMaximized = 3
	swMinimize      = 6
	swHide          = 0
	swShow          = 5

	hwndTop = 0 // HWND_TOP
)

// HWND_TOPMOST / HWND_NOTOPMOST are -1 / -2 as handles; variables for
// the same sign-extension reason as gwlpWndProc.
var (
	hwndTopmost   = int32(-1)
	hwndNoTopmost = int32(-2)
)

// gwlStyle is GWL_STYLE (-16). It stays a variable so that converting
// it to uintptr sign-extends at runtime instead of overflowing as a
// negative constant.
var gwlStyle = int32(-16)

type winPoint struct{ x, y int32 }

type winRect struct{ left, top, right, bottom int32 }

// windowPlacement mirrors Win32 WINDOWPLACEMENT (44 bytes).
type windowPlacement struct {
	length           uint32
	flags            uint32
	showCmd          uint32
	ptMinPosition    winPoint
	ptMaxPosition    winPoint
	rcNormalPosition winRect
}

// monitorInfo mirrors Win32 MONITORINFO (40 bytes).
type monitorInfo struct {
	cbSize    uint32
	rcMonitor winRect
	rcWork    winRect
	dwFlags   uint32
}

type fullscreenState struct {
	mu        sync.Mutex
	placement windowPlacement
	style     int32
	// active is atomic, NOT guarded by mu: toggle holds mu across
	// SetWindowPos/ShowWindow calls, and those synchronously dispatch
	// window messages to the frameless WndProc on the same thread,
	// which reads this flag via isActive. A mutex-guarded flag would
	// self-deadlock the UI thread on the first fullscreen entry
	// (found the hard way — the window froze solid). Never "simplify"
	// this back to a plain bool under mu.
	active atomic.Bool
}

// toggle switches fullscreen on/off and reports the resulting state.
// Calling it with the state we're already in is a no-op.
func (s *fullscreenState) toggle(hwnd uintptr, enter bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if enter == s.active.Load() {
		return s.active.Load()
	}
	if enter {
		return s.enterLocked(hwnd)
	}
	return s.exitLocked(hwnd)
}

// isActive reports whether host fullscreen currently owns the window
// geometry (the frameless hit-testing steps aside while it does).
// Lock-free on purpose — see the comment on the active field.
func (s *fullscreenState) isActive() bool {
	return s.active.Load()
}

func (s *fullscreenState) enterLocked(hwnd uintptr) bool {
	s.placement = windowPlacement{length: uint32(unsafe.Sizeof(windowPlacement{}))}
	if r, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&s.placement))); r == 0 {
		return false
	}
	style, _, _ := procGetWindowLong.Call(hwnd, uintptr(gwlStyle))

	hmon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	mi := monitorInfo{cbSize: uint32(unsafe.Sizeof(monitorInfo{}))}
	if r, _, _ := procGetMonitorInfo.Call(hmon, uintptr(unsafe.Pointer(&mi))); r == 0 {
		return false
	}

	s.style = int32(style)
	// A maximized window ignores SetWindowPos sizing; restore it first
	// (the saved placement still remembers it was maximized, and exit
	// will put that back).
	if s.placement.showCmd == swShowMaximized {
		procShowWindow.Call(hwnd, swRestore)
	}
	newStyle := s.style &^ wsOverlappedWindow
	procSetWindowLong.Call(hwnd, uintptr(gwlStyle), uintptr(int32(newStyle)))
	// Mark active BEFORE SetWindowPos: the messages it dispatches
	// re-enter the frameless WndProc, which must already see
	// fullscreen as owning the geometry and step aside.
	s.active.Store(true)
	procSetWindowPos.Call(hwnd, hwndTop,
		uintptr(int32(mi.rcMonitor.left)), uintptr(int32(mi.rcMonitor.top)),
		uintptr(int32(mi.rcMonitor.right-mi.rcMonitor.left)),
		uintptr(int32(mi.rcMonitor.bottom-mi.rcMonitor.top)),
		swpNoOwnerZOrder|swpFrameChanged)
	return true
}

func (s *fullscreenState) exitLocked(hwnd uintptr) bool {
	procSetWindowLong.Call(hwnd, uintptr(gwlStyle), uintptr(int32(s.style)))
	s.placement.length = uint32(unsafe.Sizeof(windowPlacement{}))
	procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&s.placement)))
	// Placement is restored; hand the frame back to the frameless
	// handlers BEFORE the frame-changed nudge below, so its
	// WM_NCCALCSIZE strips the caption again.
	s.active.Store(false)
	// Placement restore moves/resizes the window; this extra call just
	// makes sure the frame is redrawn with the restored style.
	procSetWindowPos.Call(hwnd, hwndTop, 0, 0, 0, 0,
		swpNoMove|swpNoSize|swpNoZOrder|swpNoOwnerZOrder|swpFrameChanged)
	return false
}

// --- DWM immersive dark mode ---------------------------------------------------
//
// The round-6 caption-color sync (DWMWA_CAPTION_COLOR / TEXT_COLOR,
// fed by a page-reported-colors binding) is gone: with the native
// caption removed in round 14 there is nothing left for it to paint. What DWM still owns
// is the thin window border and the taskbar-thumbnail frame, whose
// light/dark rendering follows DWMWA_USE_IMMERSIVE_DARK_MODE — so the
// page now reports just its dark/light choice (binding
// litevSetFrameDark). Best-effort as before: any failure leaves the
// default rendering and never gets in the way of window creation.

var dwmapi = syscall.NewLazyDLL("dwmapi.dll")

var procDwmSetWindowAttribute = dwmapi.NewProc("DwmSetWindowAttribute")

const dwmwaUseImmersiveDarkMode = 20

func dwmSetAttr(hwnd uintptr, attr uint32, value uint32) bool {
	if err := procDwmSetWindowAttribute.Find(); err != nil {
		return false
	}
	r, _, _ := procDwmSetWindowAttribute.Call(hwnd,
		uintptr(attr), uintptr(unsafe.Pointer(&value)), uintptr(unsafe.Sizeof(value)))
	return r == 0 // S_OK
}

func setImmersiveDarkMode(hwnd uintptr, dark bool) {
	v := uint32(0)
	if dark {
		v = 1
	}
	dwmSetAttr(hwnd, dwmwaUseImmersiveDarkMode, v)
}

// --- frameless integrated chrome ----------------------------------------------
//
// Round 14: the native title bar goes away entirely (Si's call — its
// icon would not follow the exe's paw icon, and a pasted-on caption
// breaks the app's own look). The window keeps WS_THICKFRAME, so DWM
// still draws its border and shadow and the sizing frame still exists;
// a subclassed WndProc then does the two jobs the caption used to do:
//
//   - WM_NCCALCSIZE claims the caption's strip for the client area
//     (top edge flush with the window top) while leaving the sizing
//     frame in place on the other three edges; maximized windows are
//     inset on all sides so nothing slides under the screen edge.
//   - WM_NCHITTEST returns the sizing codes for the window edges —
//     including a grab strip inside the client area along the top,
//     where the caption used to provide it.
//
// Dragging and double-click-maximize are driven from the page instead
// (mousedown on the chrome's empty areas → litevWinDrag, which posts
// a synthetic WM_NCLBUTTONDOWN/HTCAPTION; a double click → the
// toggle-maximize binding), because those gestures start on web
// content, where hit-testing never sees them.
//
// Safety rules, in order: the callback recovers from any panic by
// delegating to the original proc; any message not explicitly handled
// goes to the original proc untouched; while host fullscreen owns the
// geometry (it strips the window style itself) both handlers step
// aside; and if subclassing cannot be installed at all, the window
// simply keeps its native frame.

const (
	wmNcCalcSize    = 0x0083
	wmNcHitTest     = 0x0084
	wmNcLButtonDown = 0x00A1

	htClient      = 1
	htCaption     = 2
	htLeft        = 10
	htRight       = 11
	htTop         = 12
	htTopLeft     = 13
	htTopRight    = 14
	htBottom      = 15
	htBottomLeft  = 16
	htBottomRight = 17

	smCxSizeFrame    = 32
	smCySizeFrame    = 33
	smCxPaddedBorder = 92
)

// gwlpWndProc is GWLP_WNDPROC (-4); a variable for the same
// sign-extension reason as gwlStyle.
var gwlpWndProc = int32(-4)

type framelessState struct {
	origProc uintptr
	fs       *fullscreenState
}

// frameless is the single window's subclass state (nil until installed).
var frameless *framelessState

// The callback must outlive the window and be created exactly once.
var framelessCallback = syscall.NewCallback(framelessWndProc)

func installFrameless(hwnd uintptr, fs *fullscreenState) {
	if err := procSetWindowLongPtr.Find(); err != nil {
		return
	}
	prev, _, _ := procSetWindowLongPtr.Call(hwnd, uintptr(gwlpWndProc), framelessCallback)
	if prev == 0 {
		return // could not subclass — the native frame stays, untouched
	}
	frameless = &framelessState{origProc: prev, fs: fs}
	// Re-apply the current window rect (same place, same size) with a
	// frame-changed nudge: WM_NCCALCSIZE runs so the caption disappears
	// immediately, and the WM_SIZE that follows lets the WebView2
	// child refill the taller client area from the first frame.
	var wr winRect
	if r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr))); r != 0 {
		procSetWindowPos.Call(hwnd, 0,
			uintptr(wr.left), uintptr(wr.top),
			uintptr(wr.right-wr.left), uintptr(wr.bottom-wr.top),
			swpNoZOrder|swpFrameChanged)
	}
}

func (s *framelessState) callOrig(hwnd, msg, wParam, lParam uintptr) uintptr {
	r, _, _ := procCallWindowProc.Call(s.origProc, hwnd, msg, wParam, lParam)
	return r
}

// The lParam arrives as unsafe.Pointer (a legal callback argument
// type) so the NCCALCSIZE_PARAMS cast below is pointer-to-pointer.
func framelessWndProc(hwnd, msg, wParam uintptr, lParam unsafe.Pointer) (ret uintptr) {
	st := frameless
	if st == nil || st.origProc == 0 {
		r, _, _ := procDefWindowProc.Call(hwnd, msg, wParam, uintptr(lParam))
		return r
	}
	// Any surprise in the handlers below degrades to the original
	// proc — a broken hit-test must never freeze the window.
	defer func() {
		if recover() != nil {
			ret = st.callOrig(hwnd, msg, wParam, uintptr(lParam))
		}
	}()
	if msg == wmHotkey && wParam == bossHotkeyID {
		toggleBossKey()
		return 0
	}
	if st.fs == nil || !st.fs.isActive() {
		switch msg {
		case wmNcCalcSize:
			if wParam != 0 && framelessCalcSize(hwnd, lParam) {
				return 0
			}
		case wmNcHitTest:
			if code, ok := framelessHitTest(hwnd, uintptr(lParam)); ok {
				return code
			}
		}
	}
	return st.callOrig(hwnd, msg, wParam, uintptr(lParam))
}

// ncCalcSizeParams mirrors Win32 NCCALCSIZE_PARAMS (only rgrc[0] —
// the proposed window rect in, the client rect out — is touched).
type ncCalcSizeParams struct {
	rgrc  [3]winRect
	lppos uintptr // *WINDOWPOS, unused
}

// frameMetrics returns the sizing-frame thickness (frame + padded
// border), with a floor so the grab zones stay usable on any DPI.
func frameMetrics() (int32, int32) {
	fx, _, _ := procGetSystemMetrics.Call(smCxSizeFrame)
	fy, _, _ := procGetSystemMetrics.Call(smCySizeFrame)
	pad, _, _ := procGetSystemMetrics.Call(smCxPaddedBorder)
	x, y := int32(fx)+int32(pad), int32(fy)+int32(pad)
	if x < 5 {
		x = 5
	}
	if y < 5 {
		y = 5
	}
	return x, y
}

func isZoomed(hwnd uintptr) bool {
	r, _, _ := procIsZoomed.Call(hwnd)
	return r != 0
}

// framelessCalcSize rewrites the proposed client rect: no caption on
// top, sizing frame kept on left/right/bottom. A maximized window's
// rect overhangs the screen by the frame thickness on every side, so
// it is inset all round instead. Reports whether it took over.
func framelessCalcSize(hwnd uintptr, lParam unsafe.Pointer) bool {
	if lParam == nil {
		return false
	}
	params := (*ncCalcSizeParams)(lParam)
	r := &params.rgrc[0]
	fx, fy := frameMetrics()
	if isZoomed(hwnd) {
		r.left += fx
		r.right -= fx
		r.top += fy
		r.bottom -= fy
		return true
	}
	r.left += fx
	r.right -= fx
	r.bottom -= fy
	// r.top stays at the window's top edge — the caption is gone.
	return true
}

// framelessHitTest answers WM_NCHITTEST for points on the window's
// edges. The left/right/bottom points sit in the surviving non-client
// frame (where the original proc would answer the same codes); the
// top strip lies inside the client area, where the original proc
// would say HTCLIENT — that is the one answer this handler exists to
// override. Anything not on an edge is left to the original proc.
func framelessHitTest(hwnd uintptr, lParam uintptr) (uintptr, bool) {
	if isZoomed(hwnd) {
		return 0, false // a maximized window does not resize
	}
	var wr winRect
	if r, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&wr))); r == 0 {
		return 0, false
	}
	x := int32(int16(lParam & 0xffff))
	y := int32(int16((lParam >> 16) & 0xffff))
	fx, fy := frameMetrics()
	onLeft := x-wr.left < fx
	onRight := wr.right-x <= fx
	onTop := y-wr.top < fy
	onBottom := wr.bottom-y <= fy
	switch {
	case onTop && onLeft:
		return htTopLeft, true
	case onTop && onRight:
		return htTopRight, true
	case onBottom && onLeft:
		return htBottomLeft, true
	case onBottom && onRight:
		return htBottomRight, true
	case onLeft:
		return htLeft, true
	case onRight:
		return htRight, true
	case onTop:
		return htTop, true
	case onBottom:
		return htBottom, true
	}
	return 0, false
}

// --- 配置导入/导出：原生文件框（round 15） --------------------------------------
//
// The page's 配置备份 buttons call the litevExportConfig /
// litevImportConfig bindings. The bindings only move bytes between a
// path the user picks in a native comdlg32 dialog and the local
// server's backup endpoints — all format logic (zip layout, strict
// validation, the load pipeline) lives in internal/app, so it stays
// testable headless, and WebView2's own download behavior is never
// relied on.
//
// Failure policy (Si's design): a cancelled dialog is silent — the
// binding returns ("", nil) and the page does nothing. If the dialog
// machinery itself fails, export falls back to writing the zip into
// the config dir and saying where via a message box; import has no
// fallback and reports through a message box instead. Anything else
// that goes wrong comes back as a binding error, which the page
// toasts in the app's voice.

var comdlg32 = syscall.NewLazyDLL("comdlg32.dll")

var (
	procGetSaveFileName      = comdlg32.NewProc("GetSaveFileNameW")
	procGetOpenFileName      = comdlg32.NewProc("GetOpenFileNameW")
	procCommDlgExtendedError = comdlg32.NewProc("CommDlgExtendedError")
)

const (
	ofnOverwritePrompt = 0x00000002
	ofnHideReadOnly    = 0x00000004
	ofnNoChangeDir     = 0x00000008
	ofnPathMustExist   = 0x00000800
	ofnFileMustExist   = 0x00001000
	ofnExplorer        = 0x00080000
)

// openFileNameW mirrors Win32 OPENFILENAMEW (the 64-bit layout).
type openFileNameW struct {
	lStructSize       uint32
	hwndOwner         uintptr
	hInstance         uintptr
	lpstrFilter       *uint16
	lpstrCustomFilter *uint16
	nMaxCustFilter    uint32
	nFilterIndex      uint32
	lpstrFile         *uint16
	nMaxFile          uint32
	lpstrFileTitle    *uint16
	nMaxFileTitle     uint32
	lpstrInitialDir   *uint16
	lpstrTitle        *uint16
	flags             uint32
	nFileOffset       uint16
	nFileExtension    uint16
	lpstrDefExt       *uint16
	lCustData         uintptr
	lpfnHook          uintptr
	lpTemplateName    *uint16
	pvReserved        uintptr
	dwReserved        uint32
	flagsEx           uint32
}

// dialogFilter builds the double-NUL-terminated UTF-16 filter string
// comdlg expects from label/pattern pairs.
func dialogFilter(pairs ...string) []uint16 {
	var out []uint16
	for _, p := range pairs {
		u, err := syscall.UTF16FromString(p) // each part brings its own NUL
		if err != nil {
			continue
		}
		out = append(out, u...)
	}
	return append(out, 0)
}

func commDlgExtendedError() uintptr {
	if err := procCommDlgExtendedError.Find(); err != nil {
		return 0
	}
	r, _, _ := procCommDlgExtendedError.Call()
	return r
}

// showFileDialog runs one comdlg32 file dialog. It returns the picked
// path; ok=false means the user cancelled (not an error); err != nil
// means the dialog machinery itself failed, which the callers handle
// per the fallback policy above.
func showFileDialog(hwnd uintptr, save bool, title string, filter []uint16, defName, defExt string) (path string, ok bool, err error) {
	proc := procGetOpenFileName
	if save {
		proc = procGetSaveFileName
	}
	if ferr := proc.Find(); ferr != nil {
		return "", false, ferr
	}
	titlePtr, ferr := syscall.UTF16PtrFromString(title)
	if ferr != nil {
		return "", false, ferr
	}
	var extPtr *uint16
	if defExt != "" {
		if extPtr, ferr = syscall.UTF16PtrFromString(defExt); ferr != nil {
			return "", false, ferr
		}
	}
	buf := make([]uint16, 4096)
	if defName != "" {
		if name16, ferr := syscall.UTF16FromString(defName); ferr == nil {
			copy(buf, name16)
		}
	}
	flags := uintptr(ofnExplorer | ofnHideReadOnly | ofnNoChangeDir | ofnPathMustExist)
	if save {
		flags |= ofnOverwritePrompt
	} else {
		flags |= ofnFileMustExist
	}
	ofn := openFileNameW{
		hwndOwner:   hwnd,
		lpstrFilter: &filter[0],
		lpstrFile:   &buf[0],
		nMaxFile:    uint32(len(buf)),
		lpstrTitle:  titlePtr,
		lpstrDefExt: extPtr,
		flags:       uint32(flags),
	}
	ofn.lStructSize = uint32(unsafe.Sizeof(ofn))
	r, _, _ := proc.Call(uintptr(unsafe.Pointer(&ofn)))
	if r == 0 {
		if commDlgExtendedError() != 0 {
			return "", false, errors.New("file dialog failed")
		}
		return "", false, nil // user cancelled — stay silent
	}
	return syscall.UTF16ToString(buf), true, nil
}

// --- 文件夹选择框（v1.0.6，观看历史保存位置） ----------------------------------
//
// SHBrowseForFolder is the plain-function way to ask for a folder —
// no COM vtable plumbing, just two shell32 calls, in the same spirit
// as the comdlg32 file dialogs above. The dialog is the classic tree
// picker (with an edit box and the newer resizable style); dated
// looks, but it only ever appears when the user goes to move their
// history folder.

var (
	procSHBrowseForFolder   = shell32.NewProc("SHBrowseForFolderW")
	procSHGetPathFromIDList = shell32.NewProc("SHGetPathFromIDListW")
)

const (
	bifReturnOnlyFSDirs = 0x0001
	bifNewDialogStyle   = 0x0040
	bifEditBox          = 0x0010
)

// browseInfoW mirrors Win32 BROWSEINFOW (64-bit layout).
type browseInfoW struct {
	hwndOwner      uintptr
	pidlRoot       uintptr
	pszDisplayName *uint16
	lpszTitle      *uint16
	ulFlags        uint32
	lpfn           uintptr
	lParam         uintptr
	iImage         int32
	_pad           int32
}

// pickFolderDialog shows the folder picker. ok=false means the user
// cancelled (not an error) or the machinery failed — the page treats
// both the same: nothing changes.
func pickFolderDialog(hwnd uintptr, title string) (path string, ok bool) {
	defer func() {
		if recover() != nil {
			path, ok = "", false
		}
	}()
	if err := procSHBrowseForFolder.Find(); err != nil {
		return "", false
	}
	if err := procSHGetPathFromIDList.Find(); err != nil {
		return "", false
	}
	titlePtr, err := syscall.UTF16PtrFromString(title)
	if err != nil {
		return "", false
	}
	nameBuf := make([]uint16, 260)
	bi := browseInfoW{
		hwndOwner:      hwnd,
		pszDisplayName: &nameBuf[0],
		lpszTitle:      titlePtr,
		ulFlags:        bifReturnOnlyFSDirs | bifNewDialogStyle | bifEditBox,
	}
	pidl, _, _ := procSHBrowseForFolder.Call(uintptr(unsafe.Pointer(&bi)))
	if pidl == 0 {
		return "", false // cancelled
	}
	pathBuf := make([]uint16, 260)
	r, _, _ := procSHGetPathFromIDList.Call(pidl, uintptr(unsafe.Pointer(&pathBuf[0])))
	if r == 0 {
		return "", false
	}
	return syscall.UTF16ToString(pathBuf), true
}

// fetchBackupZip pulls the export zip from the local server.
func fetchBackupZip(baseURL string) ([]byte, error) {
	resp, err := http.Get(baseURL + "/api/backup/export")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New("export endpoint did not answer")
	}
	return io.ReadAll(io.LimitReader(resp.Body, 256<<20))
}

// exportConfigViaDialog backs the litevExportConfig binding. It
// returns a line for the page to toast ("" = say nothing: cancelled,
// or the fallback message box already explained everything).
func exportConfigViaDialog(hwnd uintptr, baseURL string) (msg string, err error) {
	defer func() {
		if recover() != nil {
			msg, err = "", errors.New("导出失败啦，再试一次吧")
		}
	}()
	name := app.BackupFileName(time.Now())
	filter := dialogFilter("喵看配置备份 (*.zip)", "*.zip")
	path, ok, dlgErr := showFileDialog(hwnd, true, "把配置备份存到哪儿", filter, name, "zip")
	if dlgErr != nil {
		// 文件选择框打不开：退而求其次，把备份存进配置目录并弹窗告知。
		data, ferr := fetchBackupZip(baseURL)
		if ferr != nil {
			return "", errors.New("导出失败啦，再试一次吧")
		}
		dir, derr := app.ConfigDir()
		if derr != nil {
			return "", errors.New("导出失败啦，再试一次吧")
		}
		dst := filepath.Join(dir, name)
		if werr := os.WriteFile(dst, data, 0o644); werr != nil {
			return "", errors.New("导出失败啦，再试一次吧")
		}
		showMessageBox("配置备份好啦", "文件选择框没打开，备份先存到这里啦：\n"+dst)
		return "", nil
	}
	if !ok {
		return "", nil // cancelled — no toast spam
	}
	data, ferr := fetchBackupZip(baseURL)
	if ferr != nil {
		return "", errors.New("导出失败啦，再试一次吧")
	}
	if werr := os.WriteFile(path, data, 0o644); werr != nil {
		return "", errors.New("备份存不下来，换个地方试试吧")
	}
	return "导出好啦，收好哦", nil
}

// importConfigViaDialog backs the litevImportConfig binding. It
// returns "imported" on success (the page then re-initializes its
// whole state and toasts), "" when the user cancelled or a message
// box already reported a dialog failure, and an error carrying the
// server's friendly refusal when the picked file is not a valid
// backup.
func importConfigViaDialog(hwnd uintptr, baseURL string) (result string, err error) {
	defer func() {
		if recover() != nil {
			result, err = "", errors.New("导入失败啦，再试一次吧")
		}
	}()
	filter := dialogFilter(
		"喵看配置备份 (*.zip;*.json)", "*.zip;*.json",
		"ZIP 备份 (*.zip)", "*.zip",
		"JSON 配置 (*.json)", "*.json",
		"所有文件 (*.*)", "*.*",
	)
	path, ok, dlgErr := showFileDialog(hwnd, false, "选一份喵看的配置备份", filter, "", "")
	if dlgErr != nil {
		// 没有退路：弹窗说明白，不假装导过。
		showMessageBox("导入没成", "文件选择框打不开，这次没法导入，待会儿再试试吧")
		return "", nil
	}
	if !ok {
		return "", nil // cancelled — no toast spam
	}
	data, rerr := os.ReadFile(path)
	if rerr != nil {
		return "", errors.New("这个文件读不出来，换一个试试吧")
	}
	resp, perr := http.Post(baseURL+"/api/backup/import", "application/octet-stream", bytes.NewReader(data))
	if perr != nil {
		return "", errors.New("导入失败啦，再试一次吧")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var out struct {
			Error string `json:"error"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&out)
		if out.Error != "" {
			return "", errors.New(out.Error)
		}
		return "", errors.New("导入失败啦，再试一次吧")
	}
	return "imported", nil
}
