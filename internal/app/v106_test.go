package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// v1.0.6: the config dir was renamed LiteV → MeowWatch (Si wants
// clear distance from the codename). A legacy folder holding a live
// config is moved over on OpenStore, contents intact.
func TestConfigDirRenameMigration(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	legacy := filepath.Join(dir, "LiteV")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := seededConfig()
	cfg.Settings.ThemeColor = "rose"
	data, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(legacy, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Snapshot().Settings.ThemeColor; got != "rose" {
		t.Errorf("theme after migration = %q, want rose", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "MeowWatch", "config.json")); err != nil {
		t.Errorf("config should live in MeowWatch dir now: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Error("legacy LiteV dir should be gone after a successful move")
	}
}

// v1.0.6: one mistyped field must not condemn the whole config.
func TestDecodeConfigTolerant(t *testing.T) {
	raw := []byte(`{
		"seedVersion": 4,
		"settings": {"themeColor": "rose", "playRate": "fast", "dark": false, "skipIntro": 30},
		"sources": [
			{"name": "好源", "url": "https://a.example.com/api", "kind": "vod", "enabled": true},
			{"name": 123, "url": "https://b.example.com/api", "kind": "vod", "enabled": true},
			{"name": "坏源", "url": "https://c.example.com/api", "kind": "vod", "enabled": "yes"}
		],
		"favorites": [{"sourceUrl": "https://a.example.com/api", "vodId": "7", "name": "片"}],
		"subscriptions": "oops"
	}`)
	cfg, err := decodeConfigTolerant(raw)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Settings.ThemeColor != "rose" {
		t.Errorf("themeColor = %q, want rose (good fields survive)", cfg.Settings.ThemeColor)
	}
	if cfg.Settings.PlayRate != 1 {
		t.Errorf("playRate = %v, want default 1 (bad field dropped)", cfg.Settings.PlayRate)
	}
	if cfg.Settings.SkipIntro != 30 {
		t.Errorf("skipIntro = %v, want 30", cfg.Settings.SkipIntro)
	}
	if cfg.Settings.Dark != false {
		t.Error("dark=false should survive")
	}
	if len(cfg.Sources) != 1 || cfg.Sources[0].Name != "好源" {
		t.Errorf("sources = %+v, want only the fully-valid entry", cfg.Sources)
	}
	if len(cfg.Favorites) != 1 {
		t.Errorf("favorites = %d, want 1", len(cfg.Favorites))
	}
	if len(cfg.Subscriptions) != 0 {
		t.Errorf("subscriptions = %d, want 0 (bad type dropped)", len(cfg.Subscriptions))
	}
	if _, err := decodeConfigTolerant([]byte(`{not json`)); err == nil {
		t.Error("non-object JSON should still be an error")
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	s, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// v1.0.6: history upsert, ordering, cap and dir relocation.
func TestHistoryRecordAndMove(t *testing.T) {
	s := openTestStore(t)
	mk := func(id string, pos int, ts int64) HistoryEntry {
		return HistoryEntry{SourceURL: "https://s.example.com/api", VodID: id,
			Name: "片" + id, Line: 0, Ep: 1, Pos: pos, UpdatedAt: ts}
	}
	if _, err := s.RecordHistory(mk("1", 100, 1000)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordHistory(mk("2", 50, 2000)); err != nil {
		t.Fatal(err)
	}
	// Re-watching 1 moves it to the front with the new position.
	entries, err := s.RecordHistory(mk("1", 300, 3000))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || entries[0].VodID != "1" || entries[0].Pos != 300 {
		t.Fatalf("entries = %+v, want 片1 first at pos 300", entries)
	}
	// The file is real and reloadable.
	if _, err := os.Stat(filepath.Join(s.dir, historyFileName)); err != nil {
		t.Errorf("history file should exist in config dir: %v", err)
	}

	// Relocate: the picked folder gains a MeowWatch_history folder
	// holding the file; the old file is cut, not copied.
	picked := filepath.Join(t.TempDir(), "my-history")
	wantDir := filepath.Join(picked, historyFolderName)
	gotDir, entries, err := s.SetHistoryDir(picked)
	if err != nil {
		t.Fatal(err)
	}
	if gotDir != wantDir || len(entries) != 2 {
		t.Errorf("after move: dir=%q entries=%d, want dir %q", gotDir, len(entries), wantDir)
	}
	if _, err := os.Stat(filepath.Join(wantDir, historyFileName)); err != nil {
		t.Errorf("history file should exist in MeowWatch_history: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.dir, historyFileName)); !os.IsNotExist(err) {
		t.Error("old history file should be cut away after the move")
	}
	if s.Snapshot().Settings.HistoryDir != wantDir {
		t.Error("historyDir setting should persist the effective folder")
	}
	// Back to default.
	if _, _, err := s.SetHistoryDir(""); err != nil {
		t.Fatal(err)
	}
	if d, isDef := s.HistoryDir(); !isDef || d != s.dir {
		t.Errorf("after reset: dir=%q isDefault=%v", d, isDef)
	}
	if len(s.HistoryEntries()) != 2 {
		t.Error("entries should survive the round trip")
	}
	// Remove + clear.
	if _, err := s.RemoveHistory("https://s.example.com/api", "1"); err != nil {
		t.Fatal(err)
	}
	if len(s.HistoryEntries()) != 1 {
		t.Error("remove failed")
	}
	if err := s.ClearHistory(); err != nil {
		t.Fatal(err)
	}
	if len(s.HistoryEntries()) != 0 {
		t.Error("clear failed")
	}
}

func TestHistoryCap(t *testing.T) {
	s := openTestStore(t)
	for i := 0; i < historyCap+10; i++ {
		_, err := s.RecordHistory(HistoryEntry{
			SourceURL: "https://s.example.com/api", VodID: "id-" + strconv.Itoa(i),
			Name: "x", UpdatedAt: int64(i),
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := len(s.HistoryEntries()); got != historyCap {
		t.Errorf("history len = %d, want cap %d", got, historyCap)
	}
}
