package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Round 6: theme switching must re-skin the whole window, Kazumi-style
// — not just repaint the buttons. These checks pin the mechanism:
// app.js ships at least eight preset palettes, and style.css DERIVES
// its surfaces from var(--accent) via color-mix in both the dark and
// light blocks (so presets and the custom color all flow through the
// same derivation), with a gradient wash of the accent on the app's
// chrome surface (the top bar in round 6; since round 14 the wash
// lives on the left sidebar, same mechanism, new home).
func TestThemePresetsAndDerivation(t *testing.T) {
	js, err := os.ReadFile("web/app.js")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)const THEMES = \{(.*?)\};`).FindSubmatch(js)
	if m == nil {
		t.Fatal("THEMES table not found in app.js")
	}
	if n := strings.Count(string(m[1]), "'#"); n < 8 {
		t.Errorf("theme presets = %d, want at least 8", n)
	}

	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, theme := range []string{"dark", "light"} {
		block := regexp.MustCompile(`(?s)html\[data-theme="` + theme + `"\] \{(.*?)\n\}`).
			FindSubmatch(css)
		if block == nil {
			t.Fatalf("%s theme block not found in style.css", theme)
		}
		body := string(block[1])
		for _, v := range []string{"--bg:", "--panel:", "--input-bg:"} {
			idx := strings.Index(body, v)
			if idx < 0 {
				t.Errorf("%s block does not define %s", theme, v)
				continue
			}
			decl := body[idx:]
			if !strings.Contains(decl[:strings.Index(decl, ";")], "color-mix(in srgb, var(--accent)") {
				t.Errorf("%s %s is not derived from var(--accent): %s", theme, v, decl[:strings.Index(decl, ";")])
			}
		}
	}
	sidebar := regexp.MustCompile(`(?s)#sidebar \{(.*?)\n\}`).FindSubmatch(css)
	if sidebar == nil || !strings.Contains(string(sidebar[1]), "linear-gradient") ||
		!strings.Contains(string(sidebar[1]), "var(--accent)") {
		t.Error("sidebar should carry a gradient wash of the theme color")
	}
}
