package app

import (
	"path/filepath"
	"testing"
)

// Round 26: 摸鱼模式是开发模式的子功能。开发模式关着、摸鱼却开着的
// 状态不许存在——老板键会没有面板可关地偷偷待命。两条写入路径
// （实时保存 UpdateSettings、启动/导入的 prepareConfig）都要收掉它。

func TestPrepareConfigForcesStealthOffWithoutDevMode(t *testing.T) {
	// devMode off (absent) + stealthMode on → forced off, marked changed.
	cfg := &Config{SeedVersion: currentSeedVersion}
	cfg.Settings.StealthMode = true
	if !prepareConfig(cfg, []byte(`{"settings":{"stealthMode":true}}`)) {
		t.Error("forcing stealthMode off should mark the config changed")
	}
	if cfg.Settings.StealthMode {
		t.Error("stealthMode must be forced off when devMode is off")
	}

	// devMode on + stealthMode on → untouched.
	cfg2 := &Config{SeedVersion: currentSeedVersion}
	cfg2.Settings.DevMode = true
	cfg2.Settings.StealthMode = true
	prepareConfig(cfg2, []byte(`{"settings":{"devMode":true,"stealthMode":true}}`))
	if !cfg2.Settings.StealthMode {
		t.Error("stealthMode must stay on when devMode is on")
	}
}

func TestUpdateSettingsForcesStealthOffWithoutDevMode(t *testing.T) {
	s := &Store{cfg: seededConfig(), path: filepath.Join(t.TempDir(), "config.json")}

	st := s.Snapshot().Settings
	st.DevMode = false
	st.StealthMode = true
	if err := s.UpdateSettings(st); err != nil {
		t.Fatal(err)
	}
	if s.Snapshot().Settings.StealthMode {
		t.Error("UpdateSettings must force stealthMode off when devMode is off")
	}

	st.DevMode = true
	st.StealthMode = true
	if err := s.UpdateSettings(st); err != nil {
		t.Fatal(err)
	}
	if !s.Snapshot().Settings.StealthMode {
		t.Error("stealthMode must stay on when devMode is on")
	}

	// Closing devMode while stealth is on takes stealth down with it.
	st.DevMode = false
	if err := s.UpdateSettings(st); err != nil {
		t.Fatal(err)
	}
	got := s.Snapshot().Settings
	if got.DevMode || got.StealthMode {
		t.Error("closing devMode must close stealthMode too")
	}
}
