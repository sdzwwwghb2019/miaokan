package main

import (
	"os"
	"strings"
	"testing"
)

// Round 11: 首页自定义图片. The home page's display slot became a
// three-way choice — 热门推荐 (hot) / 自定义图片 (custom) / 不展示
// (none) — replacing the doubanHot checkbox. These pins cover the
// frontend wiring: the selector with Si's standing wipe-warning
// line, the settings picture manager (thumbnails + 删除 + n/6
// counter + upload input), the home banner renderer with its ~6s
// crossfade rotation, and the guarantee that the old checkbox is
// gone everywhere.
func TestHomePicsFrontend(t *testing.T) {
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

	// The three-way selector replaces the checkbox.
	if !strings.Contains(htmlText, `id="setHomeShow"`) {
		t.Error("settings page should carry the homeShow selector (id=setHomeShow)")
	}
	for _, opt := range []string{
		`<option value="hot">热门推荐</option>`,
		`<option value="custom">自定义图片</option>`,
		`<option value="none">不展示</option>`,
	} {
		if !strings.Contains(htmlText, opt) {
			t.Errorf("homeShow selector should offer %s", opt)
		}
	}
	// Si's rule is informed, not confirmed: a standing warning line
	// under the selector says switching away wipes the uploads.
	if !strings.Contains(htmlText, "切到其他展示方式，会把上传的图片都清掉哦") {
		t.Error("settings page should carry the standing wipe-warning line under the selector")
	}
	// The old checkbox is gone from both files.
	if strings.Contains(htmlText, "setDouban") || strings.Contains(jsText, "setDouban") {
		t.Error("the doubanHot checkbox (setDouban) should be fully removed")
	}
	if strings.Contains(jsText, "settings.doubanHot") {
		t.Error("app.js should no longer read settings.doubanHot")
	}

	// Settings picture manager: thumbnails, counter, upload input.
	for _, id := range []string{`id="homePicList"`, `id="homePicCount"`, `id="homePicFile"`, `id="homePicAddBtn"`} {
		if !strings.Contains(htmlText, id) {
			t.Errorf("settings page should carry the picture manager element %s", id)
		}
	}
	if !strings.Contains(jsText, "function renderHomePicSettings()") {
		t.Error("app.js should render the settings thumbnail list (renderHomePicSettings)")
	}
	if !strings.Contains(jsText, "/api/homepics/remove") {
		t.Error("thumbnail 删除 should post to /api/homepics/remove")
	}
	if !strings.Contains(jsText, "homePics.length + '/6'") {
		t.Error("the picture counter should render as n/6")
	}

	// Home banner: the pics block exists, renderHome runs the
	// renderer, and rotation ticks at ~6s with a crossfade.
	if !strings.Contains(htmlText, `id="picsBlock"`) || !strings.Contains(htmlText, `id="picsBanner"`) {
		t.Error("home view should carry the pics block/banner")
	}
	if !strings.Contains(jsText, "function renderPics()") {
		t.Error("app.js should have the home banner renderer (renderPics)")
	}
	homeAt := strings.Index(jsText, "function renderHome()")
	if homeAt < 0 || !strings.Contains(jsText[homeAt:], "renderPics();") {
		t.Error("renderHome should run renderPics on every render")
	}
	if !strings.Contains(jsText, "homeShowOf() !== 'custom'") {
		t.Error("renderPics should only show in custom mode (homeShowOf check)")
	}
	if !strings.Contains(jsText, "}, 6000);") {
		t.Error("banner rotation should tick every ~6s")
	}
	if !strings.Contains(jsText, "去设置里传几张喜欢的图，这里就是你的小天地") {
		t.Error("an empty custom list should show the gentle placeholder hint")
	}
	// The form flow: the selector is a draft form setting, applied
	// via readSettingsForm like the other 首页 controls.
	if !strings.Contains(jsText, "homeShow: $('#setHomeShow').value") {
		t.Error("readSettingsForm should gather homeShow from the selector")
	}

	// Styles for the banner and the thumbnails.
	for _, sel := range []string{".pics-banner", ".pics-banner img.active", ".pics-dot", ".pic-thumb", ".pic-del"} {
		if !strings.Contains(cssText, sel) {
			t.Errorf("style.css should carry %s", sel)
		}
	}
	if !strings.Contains(cssText, "transition: opacity 1.2s") {
		t.Error("banner images should crossfade (opacity transition)")
	}
}
