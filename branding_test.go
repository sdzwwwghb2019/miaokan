package main

import (
	"os"
	"strings"
	"testing"
)

// Round 12: 定名「喵看」+ 品牌资产。Pin the user-visible branding:
// window/page title, the brand block's wordmark with the cat tile
// (top bar then; the left sidebar's head since round 14), the
// settings about block, and the banner-crop upload hint. Internals
// (config dir %APPDATA%/LiteV, module name) deliberately keep the
// LiteV codename — nothing here should "fix" those.
func TestBranding(t *testing.T) {
	html, err := os.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	htmlText := string(html)
	if !strings.Contains(htmlText, "<title>喵看</title>") {
		t.Error("page title should be 喵看")
	}
	if !strings.Contains(htmlText, `class="logo-cat" src="catlogo.png"`) ||
		!strings.Contains(htmlText, "喵<span>看</span>") {
		t.Error("brand block should carry the cat tile plus the 喵看 wordmark (看 in accent)")
	}
	if strings.Contains(htmlText, "Lite<span>") {
		t.Error("old LiteV wordmark should be gone from the brand block")
	}
	if !strings.Contains(htmlText, `class="about-cat"`) ||
		!strings.Contains(htmlText, "一只爱看剧的猫") {
		t.Error("settings page should carry the about block with the cat and its tagline")
	}
	if !strings.Contains(htmlText, "横图效果最好") {
		t.Error("home-picture upload should hint that uploads are center-cropped to the banner width")
	}

	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	cssText := string(css)
	if !strings.Contains(cssText, ".logo-cat") || !strings.Contains(cssText, ".about-cat") {
		t.Error("style.css should style the cat tiles (.logo-cat / .about-cat)")
	}
	if !strings.Contains(cssText, "aspect-ratio: 21/9") ||
		!strings.Contains(cssText, "object-fit: cover") {
		t.Error("pics banner should keep its fixed 21/9 frame with cover fit")
	}
	if strings.Contains(cssText, "max-height: 380px") {
		t.Error("pics banner max-height cap breaks the exact 21:9 frame — it should stay removed")
	}

	if _, err := os.Stat("web/catlogo.png"); err != nil {
		t.Errorf("web/catlogo.png (embedded brand cat) missing: %v", err)
	}
	if _, err := os.Stat("assets/icon.ico"); err != nil {
		t.Errorf("assets/icon.ico (paw window icon) missing: %v", err)
	}
	if _, err := os.Stat("assets/catlogo-full.png"); err != nil {
		t.Errorf("assets/catlogo-full.png (full-res brand cat) missing: %v", err)
	}
}
