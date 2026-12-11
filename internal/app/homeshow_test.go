package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 首页展示 homeShow: "hot" | "none", replacing the doubanHot
// boolean (round 11). The migration must map every legacy shape:
// true → "hot", false → "none", key absent → "hot" (the checkbox
// defaulted to checked), and a config that already carries homeShow
// keeps it. The third mode, "custom" (user-uploaded pictures), was
// removed on 2026-12-08; a stored "custom" migrates to "hot".
func TestHomeShowMigration(t *testing.T) {
	cases := []struct {
		name     string
		settings string // raw JSON for the "settings" object
		want     string
	}{
		{"doubanHot true", `{"doubanHot":true}`, "hot"},
		{"doubanHot false", `{"doubanHot":false}`, "none"},
		{"doubanHot absent", `{"themeColor":"violet"}`, "hot"},
		{"homeShow custom (removed mode)", `{"homeShow":"custom","doubanHot":false}`, "hot"},
		{"homeShow invalid, doubanHot false", `{"homeShow":"banana","doubanHot":false}`, "none"},
		{"homeShow invalid, doubanHot absent", `{"homeShow":"banana"}`, "hot"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			cfgDir := filepath.Join(dir, "MeowWatch")
			if err := os.MkdirAll(cfgDir, 0o755); err != nil {
				t.Fatal(err)
			}
			raw := `{"seedVersion":4,"subscriptions":[],"sources":[],"favorites":[],"settings":` + tc.settings + `}`
			if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}
			st, err := OpenStore()
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Snapshot().Settings.HomeShow; got != tc.want {
				t.Fatalf("homeShow = %q, want %q", got, tc.want)
			}
			// A migrated value is persisted, and the legacy key is gone.
			saved, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(saved), "doubanHot") {
				t.Errorf("saved config should no longer carry doubanHot: %s", saved)
			}
			if !strings.Contains(string(saved), `"homeShow": "`+tc.want+`"`) {
				t.Errorf("saved config should carry homeShow=%q: %s", tc.want, saved)
			}
		})
	}
}

// The removed custom-pictures feature leaves nothing behind: a
// config dir still carrying the old picture directories (and an old
// config with a homePics list) opens clean — directories deleted,
// homeShow normalized, and the homePics key gone from the next save.
func TestStaleHomePicsDirsRemovedOnOpen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfgDir := filepath.Join(dir, "MeowWatch")
	for _, name := range []string{"homepics", "homepics.importing", "homepics.before-import"} {
		d := filepath.Join(cfgDir, name)
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, "hp-x.jpg"), []byte("junk"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw := `{"seedVersion":4,"subscriptions":[],"sources":[],"favorites":[],"homePics":["hp-x.jpg"],"settings":{"homeShow":"custom"}}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Snapshot().Settings.HomeShow; got != "hot" {
		t.Errorf("homeShow = %q, want hot (custom removed)", got)
	}
	for _, name := range []string{"homepics", "homepics.importing", "homepics.before-import"} {
		if _, err := os.Stat(filepath.Join(cfgDir, name)); !os.IsNotExist(err) {
			t.Errorf("stale directory should be removed: %s", name)
		}
	}
	saved, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(saved), "homePics") {
		t.Errorf("saved config should no longer carry homePics: %s", saved)
	}
}
