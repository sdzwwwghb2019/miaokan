package app

import "testing"

// Round 22: 播放氛围光 (ambient glow) defaults ON, but the stored
// field is a plain bool — prepareConfig must probe the raw JSON to
// tell "key absent" (pre-round-22 config → ON) from "explicitly
// off" (user's choice → respected). Same pattern as doubanHot.
func TestAmbientGlowDefaultMigration(t *testing.T) {
	// Key absent: glow turns on and the config is marked changed.
	cfg := &Config{SeedVersion: currentSeedVersion}
	if !prepareConfig(cfg, []byte(`{"settings":{"themeColor":"violet"}}`)) {
		t.Error("absent ambientGlow key should mark the config changed")
	}
	if !cfg.Settings.AmbientGlow {
		t.Error("absent ambientGlow key should default to ON")
	}

	// Explicitly off: respected, untouched.
	cfg2 := &Config{SeedVersion: currentSeedVersion}
	cfg2.Settings.AmbientGlow = false
	prepareConfig(cfg2, []byte(`{"settings":{"ambientGlow":false}}`))
	if cfg2.Settings.AmbientGlow {
		t.Error("explicit ambientGlow=false must be respected")
	}

	// Explicitly on: stays on.
	cfg3 := &Config{SeedVersion: currentSeedVersion}
	cfg3.Settings.AmbientGlow = true
	prepareConfig(cfg3, []byte(`{"settings":{"ambientGlow":true}}`))
	if !cfg3.Settings.AmbientGlow {
		t.Error("explicit ambientGlow=true must stay on")
	}
}
