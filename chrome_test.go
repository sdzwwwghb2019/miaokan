package main

import (
	"os"
	"strings"
	"testing"
)

// Round 14: Kazumi-style integrated chrome + layout tidy. The native
// title bar is gone (frameless subclass in gui_windows.go); the app
// chrome is a slim left sidebar — brand block, icon+label nav in OUR
// order, the care heart at its foot — plus a slim header strip over
// the content carrying the search box and our own window controls.
// Only the structural pattern is borrowed: theme system, brand, nav
// set/order and copy are all still 喵看's own. These pins cover the
// DOM locations everything else hangs off, the JS↔host bindings for
// the window controls and dragging, the frameless markers in the
// Windows GUI layer, and the removal of the round-6 caption-color
// path (dead once the caption itself was gone).
func TestIntegratedChrome(t *testing.T) {
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(html)
	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	jsText := string(js)
	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	cssText := string(css)
	gui, err := os.ReadFile("gui_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	guiText := string(gui)

	// No native-caption-era markup survives.
	if strings.Contains(htmlText, `id="topbar"`) {
		t.Error("the old top bar (id=topbar) should be gone — the sidebar + header strip replace it")
	}

	// Sidebar: brand block at its head, then the five nav items in
	// our order, each an icon+label row.
	sideAt := strings.Index(htmlText, `id="sidebar"`)
	sideEnd := strings.Index(htmlText, "</aside>")
	if sideAt < 0 || sideEnd < sideAt {
		t.Fatal("page should carry the left sidebar (id=sidebar)")
	}
	sidebar := htmlText[sideAt:sideEnd]
	if !strings.Contains(sidebar, `id="logoHome"`) ||
		!strings.Contains(sidebar, `id="mainNav"`) {
		t.Error("sidebar should open with the brand block and carry the main nav")
	}
	prev := -1
	for _, nav := range []string{"home", "browse", "favorites", "history", "sources", "settings"} {
		at := strings.Index(sidebar, `data-nav="`+nav+`"`)
		if at < 0 {
			t.Errorf("sidebar nav should include %s", nav)
			continue
		}
		if at < prev {
			t.Errorf("sidebar nav order broken at %s （首页/分类/收藏/历史/源管理/设置）", nav)
		}
		prev = at
	}
	if n := strings.Count(sidebar, `class="nav-ico"`); n != 6 {
		t.Errorf("each nav item should carry an icon (nav-ico), got %d of 6", n)
	}
	for _, label := range []string{"首页", "分类", "收藏", "历史", "源管理", "设置"} {
		if !strings.Contains(sidebar, `<span class="nav-label">`+label+`</span>`) {
			t.Errorf("nav item should carry the label %s", label)
		}
	}
	if !strings.Contains(sidebar, `id="careBtn"`) {
		t.Error("the care heart should live in the sidebar")
	}

	// Header strip: search form and the three window controls.
	headAt := strings.Index(htmlText, `id="titlebar"`)
	headEnd := strings.Index(htmlText, "</header>")
	if headAt < 0 || headEnd < headAt {
		t.Fatal("content should open with the header strip (id=titlebar)")
	}
	header := htmlText[headAt:headEnd]
	if !strings.Contains(header, `id="searchForm"`) {
		t.Error("header strip should carry the search form")
	}
	for _, id := range []string{`id="winMinBtn"`, `id="winMaxBtn"`, `id="winCloseBtn"`} {
		if !strings.Contains(header, id) {
			t.Errorf("header strip should carry the window control %s", id)
		}
	}

	// JS wiring: the window controls and the drag regions call the
	// host bindings; the maximize glyph follows the reported state.
	for _, bind := range []string{
		"litevWinMinimize", "litevWinToggleMaximize", "litevWinIsMaximized",
		"litevWinClose", "litevWinDrag", "litevSetFrameDark",
	} {
		if !strings.Contains(jsText, bind) {
			t.Errorf("app.js should call the host binding %s", bind)
		}
	}
	if !strings.Contains(jsText, "bindWinDrag($('#titlebar'))") ||
		!strings.Contains(jsText, "bindWinDrag($('#sidebar'))") {
		t.Error("both chrome strips should be drag regions (bindWinDrag)")
	}
	if !strings.Contains(jsText, "classList.toggle('play-view', name === 'play')") {
		t.Error("showView should fold the sidebar to icon-only in the player view")
	}
	// The round-6 caption-color path is dead code now — out, both sides.
	if strings.Contains(jsText, "syncFrameColors") || strings.Contains(jsText, "litevSetFrameColors") {
		t.Error("app.js should no longer carry the caption-color sync (syncFrameColors)")
	}

	// Windows layer: the frameless subclass and its two handlers are
	// installed; the caption-color machinery is removed.
	for _, marker := range []string{
		"installFrameless", "SetWindowLongPtrW", "gwlpWndProc",
		"wmNcCalcSize", "wmNcHitTest", "framelessWndProc",
		"litevWinDrag", "litevWinClose", "litevSetFrameDark",
	} {
		if !strings.Contains(guiText, marker) {
			t.Errorf("gui_windows.go should carry the frameless marker %s", marker)
		}
	}
	if strings.Contains(guiText, "litevSetFrameColors") || strings.Contains(guiText, "setFrameColors") {
		t.Error("gui_windows.go should no longer carry the caption-color sync (setFrameColors)")
	}

	// CSS: fullscreen hides the new chrome with everything else; the
	// close button hovers red; the player view collapses the sidebar.
	if !strings.Contains(cssText, "body.fs-mode #sidebar") ||
		!strings.Contains(cssText, "body.fs-mode #titlebar") {
		t.Error("fullscreen mode should hide the sidebar and the header strip")
	}
	if !strings.Contains(cssText, ".win-close:hover") ||
		!strings.Contains(cssText, "#e81123") {
		t.Error("the close button should hover red (#e81123, Windows habit)")
	}
	if !strings.Contains(cssText, "#shell.play-view #sidebar") ||
		!strings.Contains(cssText, ".nav-label") {
		t.Error("the player view should collapse the sidebar to icon-only")
	}
	if strings.Contains(cssText, "#topbar") {
		t.Error("style.css should not reference the removed top bar")
	}
}
