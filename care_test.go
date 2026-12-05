package main

import (
	"os"
	"strings"
	"testing"
)

// Round 7: 关怀模式 (care mode) — bigger type, ≥44px tap targets and a
// contrast bump for muted text, layered over any theme combination.
// Round 9: the mode grew three tiers （轻度/中度/重度） and the 设置
// on/off checkbox was REMOVED (it didn't reflect heart-set state) —
// the heart is now the single on/off control (top bar then; the left
// sidebar since round 14), and 设置 hosts only the level picker.
// These checks pin the wiring: applySettings flips .care plus the
// tier class on <html> from settings.careMode / settings.careLevel,
// the level picker persists through saveSettings, and style.css
// carries all three tier override blocks including per-theme
// --muted overrides.
func TestCareModeWiring(t *testing.T) {
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(html)
	if strings.Contains(htmlText, `id="careChk"`) {
		t.Error("settings page must NOT carry the old 关怀模式 checkbox (id=careChk) — the heart is the only switch")
	}
	if !strings.Contains(htmlText, `id="careLevels"`) ||
		!strings.Contains(htmlText, `data-level="light"`) ||
		!strings.Contains(htmlText, `data-level="medium"`) ||
		!strings.Contains(htmlText, `data-level="heavy"`) {
		t.Error("settings page should carry the 关怀模式 level selector (id=careLevels, three tiers)")
	}
	if !strings.Contains(htmlText, "开关在左边栏的爱心上") {
		t.Error("care panel should point at the sidebar heart as the on/off switch")
	}
	if !strings.Contains(htmlText, `id="careLevelHint"`) {
		t.Error("care panel should carry the per-level hint line (id=careLevelHint)")
	}

	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	jsText := string(js)
	if !strings.Contains(jsText, "classList.toggle('care', !!settings.careMode)") {
		t.Error("applySettings should toggle the .care class from settings.careMode")
	}
	for _, cls := range []string{"care-light", "care-medium", "care-heavy"} {
		if !strings.Contains(jsText, "classList.toggle('"+cls+"'") {
			t.Errorf("applySettings should toggle the .%s tier class", cls)
		}
	}
	if strings.Contains(jsText, "careChk") {
		t.Error("app.js should no longer reference the removed settings checkbox (careChk)")
	}
	if !strings.Contains(jsText, "saveSettings({ careLevel: b.dataset.level })") {
		t.Error("level picker should persist via saveSettings({careLevel})")
	}
	for _, hint := range []string{
		"字稍大一点，看着更轻松",
		"字变大、按钮变大，看剧不费眼",
		"字最大、按钮最大，怎么点都点不偏",
	} {
		if !strings.Contains(jsText, hint) {
			t.Errorf("per-level hints should include %q", hint)
		}
	}

	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	cssText := string(css)
	tiers := []struct {
		cls      string
		bodySize string
	}{
		{"care-light", "font-size: 16px"},
		{"care-medium", "font-size: 17.5px"},
		{"care-heavy", "font-size: 20px"},
	}
	for _, tier := range tiers {
		at := strings.Index(cssText, "html."+tier.cls+" body")
		if at < 0 {
			t.Fatalf("style.css should define the html.%s override block", tier.cls)
		}
		block := cssText[at:]
		if !strings.Contains(block, tier.bodySize) {
			t.Errorf("%s tier body should be %s", tier.cls, tier.bodySize)
		}
		if !strings.Contains(block, "min-height: 44px") && tier.cls != "care-heavy" {
			t.Errorf("%s tier should keep tap targets at min-height: 44px", tier.cls)
		}
		for _, theme := range []string{"dark", "light"} {
			if !strings.Contains(cssText, `html.`+tier.cls+`[data-theme="`+theme+`"]`) {
				t.Errorf("%s tier should override --muted for the %s theme", tier.cls, theme)
			}
		}
	}
	heavyAt := strings.Index(cssText, "html.care-heavy body")
	if heavyAt < 0 || !strings.Contains(cssText[heavyAt:], "min-height: 48px") {
		t.Error("heavy tier should raise tap targets to min-height: 48px")
	}
	if !strings.Contains(cssText, "html.care-heavy .grid") ||
		!strings.Contains(cssText, "minmax(190px, 1fr)") {
		t.Error("heavy tier should widen the poster grid minimum to ~190px")
	}
	if !strings.Contains(cssText, ".seg button.active") {
		t.Error("style.css should style the segmented level picker (.seg)")
	}
}

// Round 8: the heart is a quick toggle for the same careMode
// setting — since round 14 it lives at the foot of the left sidebar
// (before that, in the stretch right of the top-bar nav) and flips
// the mode through saveSettings({careMode}); since round 9 it is the
// ONLY on/off control (the settings checkbox is gone). Its visual
// state is driven by aria-pressed, which applySettings re-derives
// from settings.careMode on every settings change. Red heart when
// off, pink filled heart when on — fixed semantic colors, never the
// theme accent.
// Round 9: the hover tooltip explains the mode and is state-aware —
// off invites a click to turn it on; on names the current tier and
// invites a click to turn it off. applySettings rewrites the title
// on every settings change.
func TestCareHeartButton(t *testing.T) {
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(html)
	sideAt := strings.Index(htmlText, `id="sidebar"`)
	navEnd := strings.Index(htmlText, "</nav>")
	heartAt := strings.Index(htmlText, `id="careBtn"`)
	sideEnd := strings.Index(htmlText, "</aside>")
	if sideAt < 0 || heartAt < sideAt || navEnd < 0 || heartAt < navEnd || sideEnd < 0 || heartAt > sideEnd {
		t.Error("heart button (id=careBtn) should live in the sidebar, below the nav")
	}
	if !strings.Contains(htmlText, `title="关怀模式：让字和按钮变大，看剧不费眼（点一下开启）"`) ||
		!strings.Contains(htmlText, `aria-pressed="false"`) ||
		!strings.Contains(htmlText, "<svg") {
		t.Error("heart button should be an inline SVG with the off-state explainer tooltip and aria-pressed")
	}

	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	jsText := string(js)
	if !strings.Contains(jsText, "$('#careBtn')") ||
		!strings.Contains(jsText, "saveSettings({ careMode: !settings.careMode })") {
		t.Error("heart click should toggle via saveSettings({ careMode: !settings.careMode })")
	}
	if !strings.Contains(jsText, "setAttribute('aria-pressed', settings.careMode ? 'true' : 'false')") {
		t.Error("applySettings should drive the heart's aria-pressed from settings.careMode")
	}
	if !strings.Contains(jsText, "careBtn.title = settings.careMode") ||
		!strings.Contains(jsText, "关怀模式已开启（") ||
		!strings.Contains(jsText, "CARE_LEVEL_NAMES[lvl]") ||
		!strings.Contains(jsText, "（点一下关闭）") ||
		!strings.Contains(jsText, "（点一下开启）") {
		t.Error("applySettings should rewrite the heart tooltip state-aware, naming the current tier when on")
	}

	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	cssText := string(css)
	if !strings.Contains(cssText, ".care-btn") ||
		!strings.Contains(cssText, "#e5484d") {
		t.Error("care button should style the off-state heart red (#e5484d family)")
	}
	if !strings.Contains(cssText, `.care-btn[aria-pressed="true"]`) ||
		!strings.Contains(cssText, "#ff7aa2") {
		t.Error("care button should style the on-state heart pink (#ff7aa2 family)")
	}
	if !strings.Contains(cssText, "html.care-medium .care-btn") ||
		!strings.Contains(cssText, "html.care-heavy .care-btn") {
		t.Error("care tiers should keep the heart row a ≥44px-tall target")
	}
}
