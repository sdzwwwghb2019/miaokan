package main

import (
	"os"
	"strings"
	"testing"
)

// Round 10: the settings page grew an「应用并生效」button. The bug it
// fixes (Si's report): structural settings — 首页热门展示 above all —
// were only read at boot, so unchecking the box changed nothing until
// the app restarted. The shape pinned here: form-class controls
// （播放默认、首页） edit a draft and only mark the page dirty; the
// Apply button gathers the whole form, persists it through the
// existing settings API, and re-applies globally — crucially
// re-rendering the home view so boot-read structures rebuild on the
// spot. Theme/dark/care controls keep live-applying via saveSettings.
// The home render path must read the home-display setting at render
// time (never a boot-cached copy) — that is what makes the re-render
// sufficient. (Round 11: the setting is the three-way homeShow; the
// check now pins renderHot consulting homeShowOf().)
func TestSettingsApplyButton(t *testing.T) {
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(html)
	if !strings.Contains(htmlText, `id="applySettingsBtn"`) ||
		!strings.Contains(htmlText, "应用并生效") {
		t.Error("settings page should carry the apply button (id=applySettingsBtn, 应用并生效）")
	}
	if !strings.Contains(htmlText, `id="applySettingsHint"`) {
		t.Error("settings page should carry the dirty-state hint next to the apply button")
	}

	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	jsText := string(js)

	// Dirty tracking: form edits light the button up.
	if !strings.Contains(jsText, "function markSettingsDirty()") ||
		!strings.Contains(jsText, "classList.add('dirty')") ||
		!strings.Contains(jsText, "function clearSettingsDirty()") {
		t.Error("app.js should track settings dirtiness and highlight the apply button (.dirty)")
	}
	for _, ctl := range []string{"#setRate", "#setAutoNext", "#setSkip", "#setHomeView", "#setHomeShow"} {
		if !strings.Contains(jsText, "$('"+ctl+"').addEventListener('change', markSettingsDirty)") &&
			!strings.Contains(jsText, "$('"+ctl+"').addEventListener('input', markSettingsDirty)") {
			t.Errorf("form control %s should mark the page dirty on edit", ctl)
		}
	}
	// Draft model: within the settings-page section, the form
	// controls must NOT persist on their own any more — Apply is the
	// single persist point for them. (The player page's own rate /
	// auto-next controls live outside this section and keep their
	// direct save — they act on the live player immediately.)
	secAt := strings.Index(jsText, "/* ---------- settings page ---------- */")
	bootAt := strings.Index(jsText, "/* ---------- boot ---------- */")
	if secAt < 0 || bootAt < 0 || bootAt < secAt {
		t.Fatal("settings page section not found in app.js")
	}
	section := jsText[secAt:bootAt]
	for _, direct := range []string{
		"saveSettings({ homeShow:", "saveSettings({ homeView:",
		"saveSettings({ playRate:", "saveSettings({ autoNext:",
		"saveSettings({ skipIntro:",
	} {
		if strings.Contains(section, direct) {
			t.Errorf("settings-page section should not persist form settings directly (%q) — Apply owns that now", direct)
		}
	}

	// Apply flow: gather the form, persist via saveSettings, rebuild
	// the home view, follow a changed homeView, confirm with the toast.
	applyAt := strings.Index(jsText, "$('#applySettingsBtn').addEventListener('click'")
	if applyAt < 0 {
		t.Fatal("apply button should have a click handler")
	}
	applyBody := jsText[applyAt:]
	if !strings.Contains(applyBody, "saveSettings(readSettingsForm())") {
		t.Error("apply should persist the gathered form via saveSettings(readSettingsForm())")
	}
	if !strings.Contains(applyBody, "renderHome();") {
		t.Error("apply should re-render the home view so structural settings rebuild immediately")
	}
	if !strings.Contains(applyBody, "clearSettingsDirty()") {
		t.Error("apply should clear the dirty state after applying")
	}
	if !strings.Contains(applyBody, "toast('好啦，已经生效')") {
		t.Error("apply should confirm with the toast「好啦，已经生效」")
	}

	// The home render path reads the home-display setting at render
	// time — renderHot checks homeShowOf() itself, and
	// renderHome always runs it. (No boot-cached copy anywhere.)
	hotAt := strings.Index(jsText, "function renderHot()")
	if hotAt < 0 {
		t.Fatal("renderHot not found")
	}
	if !strings.Contains(jsText[hotAt:], "homeShowOf() !== 'hot'") {
		t.Error("renderHot should consult homeShowOf() at render time")
	}
	homeAt := strings.Index(jsText, "function renderHome()")
	if homeAt < 0 || !strings.Contains(jsText[homeAt:], "renderHot();") {
		t.Error("renderHome should run renderHot on every render")
	}

	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	cssText := string(css)
	// The settings action bar itself must stay a plain in-flow block.
	// (Scoped to its own rule: the mobile player video legitimately
	// uses position:sticky to stay pinned while episodes scroll.)
	saAt := strings.Index(cssText, ".settings-actions {")
	if saAt < 0 {
		t.Error("style.css should carry the settings action bar (.settings-actions)")
	} else if end := strings.Index(cssText[saAt:], "}"); end < 0 ||
		strings.Contains(cssText[saAt:saAt+end], "position: sticky") {
		t.Error("the settings action bar (.settings-actions) must not be sticky (Si 2026-12-08: the sticky bar followed the scroll and covered buttons below it)")
	}
	if !strings.Contains(cssText, "#applySettingsBtn.dirty") {
		t.Error("style.css should highlight the apply button in its .dirty state")
	}
}
