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
// (module name, storage keys) keep the LiteV codename — nothing here
// should "fix" those. (The config dir itself was renamed to
// %APPDATA%/MeowWatch in v1.0.6, with automatic migration.)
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
	if strings.Contains(htmlText, "homePicBox") ||
		strings.Contains(htmlText, `<option value="custom">`) {
		t.Error("the custom home-pictures feature was removed (2026-12-08) — its upload UI should be gone from the settings page")
	}

	css, err := os.ReadFile("web/style.css")
	if err != nil {
		t.Fatal(err)
	}
	cssText := string(css)
	if !strings.Contains(cssText, ".logo-cat") || !strings.Contains(cssText, ".about-cat") {
		t.Error("style.css should style the cat tiles (.logo-cat / .about-cat)")
	}
	if strings.Contains(cssText, ".pics-banner") || strings.Contains(cssText, ".pic-thumb") {
		t.Error("style.css should not carry the removed home-pictures styles (.pics-banner / .pic-thumb)")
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
