package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// Round 15: 配置导入/导出. Export packs the live config into a zip
// (config.json + backup-info.json); import validates strictly,
// parks the current config in config.backup-before-import.json and
// runs the imported config through the same load pipeline as
// startup. (Backups from before 2026-12-08 may also carry homepics
// files — the feature is gone and the entries are ignored.)

func openStoreIn(t *testing.T, xdg string) *Store {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", xdg)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func zipEntries(t *testing.T, data []byte) map[string][]byte {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("exported bytes are not a zip: %v", err)
	}
	out := map[string][]byte{}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		if _, err := buf.ReadFrom(rc); err != nil {
			t.Fatal(err)
		}
		rc.Close()
		out[f.Name] = buf.Bytes()
	}
	return out
}

// Export → wipe (a fresh store elsewhere) → import: the imported
// state must equal the exported state.
func TestBackupRoundTrip(t *testing.T) {
	a := openStoreIn(t, t.TempDir())
	if err := a.AddCustomSourceChecked("我的源", "https://me.example.com/api.php/provide/vod/", "vod"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ToggleFavorite(FavItem{
		SourceURL: "https://me.example.com/api.php/provide/vod/", Source: "我的源",
		VodID: "42", Name: "测试片", AddedAt: 123,
	}); err != nil {
		t.Fatal(err)
	}
	st := a.Snapshot().Settings
	st.ThemeColor = "rose"
	st.HomeShow = "none"
	if err := a.UpdateSettings(st); err != nil {
		t.Fatal(err)
	}

	zipData, zipName, err := a.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(zipName, "喵看配置备份-") || !strings.HasSuffix(zipName, ".zip") {
		t.Errorf("suggested name = %q, want 喵看配置备份-<date>.zip", zipName)
	}
	entries := zipEntries(t, zipData)
	var info backupInfo
	if err := json.Unmarshal(entries["backup-info.json"], &info); err != nil {
		t.Fatalf("backup-info.json does not parse: %v", err)
	}
	if info.App != "喵看" || info.Format != backupFormatVersion || info.ExportedAt == "" {
		t.Errorf("backup info = %+v, want app 喵看 / format %d / a timestamp", info, backupFormatVersion)
	}
	if len(entries["config.json"]) == 0 {
		t.Error("zip should carry config.json")
	}

	b := openStoreIn(t, t.TempDir())
	if err := b.ImportBackup(zipData); err != nil {
		t.Fatal(err)
	}
	ja, err := json.Marshal(a.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(ja, jb) {
		t.Errorf("state after round trip differs:\nexported: %s\nimported: %s", ja, jb)
	}
}

// Garbage of every flavour is refused, and the live config — and the
// pre-import backup slot — stay exactly as they were.
func TestImportBackupRefusesGarbage(t *testing.T) {
	a := openStoreIn(t, t.TempDir())
	if err := a.AddCustomSourceChecked("我的源", "https://me.example.com/api.php/provide/vod/", "vod"); err != nil {
		t.Fatal(err)
	}
	before, err := json.Marshal(a.Snapshot())
	if err != nil {
		t.Fatal(err)
	}

	zipWithoutConfig := func() []byte {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("readme.txt")
		_, _ = w.Write([]byte("hello"))
		_ = zw.Close()
		return buf.Bytes()
	}()
	zipFromTheFuture := func() []byte {
		good, err := json.Marshal(a.Snapshot())
		if err != nil {
			t.Fatal(err)
		}
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, _ := zw.Create("backup-info.json")
		_, _ = w.Write([]byte(`{"app":"喵看","format":99,"exportedAt":"2030-01-01T00:00:00Z"}`))
		w, _ = zw.Create("config.json")
		_, _ = w.Write(good)
		_ = zw.Close()
		return buf.Bytes()
	}()

	cases := map[string][]byte{
		"plain text":          []byte("hello, not a backup"),
		"json without config": []byte(`{"foo": 1}`),
		"json array":          []byte(`[1, 2, 3]`),
		"settings not object": []byte(`{"settings": 42, "sources": []}`),
		"settings only":       []byte(`{"settings": {"dark": true}}`),
		"truncated json":      []byte(`{"settings": {"dark": true}, "sources": [`),
		"zip without config":  zipWithoutConfig,
		"zip from the future": zipFromTheFuture,
	}
	for name, data := range cases {
		if err := a.ImportBackup(data); err == nil {
			t.Errorf("%s: import should have been refused", name)
		}
	}
	after, err := json.Marshal(a.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("a refused import must not touch the live config")
	}
	if _, err := os.Stat(filepath.Join(a.dir, preImportBackupName)); !os.IsNotExist(err) {
		t.Error("a refused import must not even write the pre-import backup")
	}
}

// A bare config.json imports too — and the config that was live
// before the import is parked in the pre-import backup file.
func TestImportBareJSONAndPreImportBackup(t *testing.T) {
	a := openStoreIn(t, t.TempDir())
	if err := a.AddCustomSourceChecked("旧源X", "https://old.example.com/api.php/provide/vod/", "vod"); err != nil {
		t.Fatal(err)
	}

	incoming := &Config{
		SeedVersion:   currentSeedVersion,
		Subscriptions: []Subscription{},
		Sources: []Source{
			{Name: "新源Y", URL: "https://new.example.com/api.php/provide/vod/", Kind: "vod", Enabled: true, Custom: true},
		},
		Settings:  defaultSettings(),
		Favorites: []FavItem{},
	}
	raw, err := json.Marshal(incoming)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ImportBackup(raw); err != nil {
		t.Fatal(err)
	}

	if _, ok := a.FindSource("https://new.example.com/api.php/provide/vod/"); !ok {
		t.Error("imported source 新源Y missing")
	}
	if _, ok := a.FindSource("https://old.example.com/api.php/provide/vod/"); ok {
		t.Error("pre-import source 旧源X should be gone")
	}

	parked, err := os.ReadFile(filepath.Join(a.dir, preImportBackupName))
	if err != nil {
		t.Fatalf("pre-import backup not written: %v", err)
	}
	var parkedCfg Config
	if err := json.Unmarshal(parked, &parkedCfg); err != nil {
		t.Fatalf("pre-import backup does not parse: %v", err)
	}
	foundOld := false
	for _, s := range parkedCfg.Sources {
		// Source names are mw1:-encrypted on disk; decrypt to compare.
		name, _ := decryptSourceAddr(s.Name)
		if name == "旧源X" {
			foundOld = true
		}
	}
	if !foundOld {
		t.Error("pre-import backup should hold the state from before the import （旧源X）")
	}
}

// An old-format backup (seed version 1, live entries and all) comes
// out of the import fully migrated — the same pipeline as startup.
func TestImportOldFormatComesOutMigrated(t *testing.T) {
	old := &Config{
		SeedVersion:   1,
		Subscriptions: legacyDefaultSubs(),
		Settings:      defaultSettings(),
		Favorites:     []FavItem{},
	}
	old.Sources = append(old.Sources, seedVODSources()...)
	old.Sources = append(old.Sources, legacyLive(true)...)
	old.Sources = append(old.Sources,
		Source{Name: "精选直播", URL: curatedLiveURL, Kind: "live", Enabled: true, SubID: "default-live"},
	)
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}

	a := openStoreIn(t, t.TempDir())
	if err := a.ImportBackup(raw); err != nil {
		t.Fatal(err)
	}
	snap := a.Snapshot()
	if snap.SeedVersion != currentSeedVersion {
		t.Fatalf("imported old config not migrated, version=%d", snap.SeedVersion)
	}
	if n := countKind(&snap, "live"); n != 0 {
		t.Errorf("live sources survived the import migration: %d", n)
	}
	for _, sub := range snap.Subscriptions {
		if sub.Kind == "live" {
			t.Errorf("live subscription survived the import migration: %+v", sub)
		}
	}
	if n := countKind(&snap, "vod"); n != len(siVODURLs) {
		t.Errorf("vod sources after import migration = %d, want %d", n, len(siVODURLs))
	}
}

// The HTTP endpoints carry the same flow (this is what the Windows
// dialog bindings talk to).
func TestBackupEndpoints(t *testing.T) {
	a := openStoreIn(t, t.TempDir())
	srv := NewServer(a, fstest.MapFS{})

	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/backup/export", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/backup/export = %d (%s)", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/zip" {
		t.Errorf("export content type = %q, want application/zip", ct)
	}
	zipData := rec.Body.Bytes()
	if entries := zipEntries(t, zipData); len(entries["config.json"]) == 0 {
		t.Error("exported zip should carry config.json")
	}

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/backup/import", strings.NewReader("not a backup"))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("POST garbage import = %d, want 400", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/backup/import", bytes.NewReader(zipData))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) {
		t.Errorf("POST exported zip back = %d (%s), want 200 ok", rec.Code, rec.Body.String())
	}
}

// If persisting the imported config fails, the import rolls back:
// the config that was live before it is still the live one
// afterwards.
func TestImportBackupFailureRollsBack(t *testing.T) {
	a := openStoreIn(t, t.TempDir())
	if err := a.AddCustomSourceChecked("旧源X", "https://old.example.com/api.php/provide/vod/", "vod"); err != nil {
		t.Fatal(err)
	}
	b := openStoreIn(t, t.TempDir())
	if err := b.AddCustomSourceChecked("新源Y", "https://new.example.com/api.php/provide/vod/", "vod"); err != nil {
		t.Fatal(err)
	}
	zipData, _, err := b.ExportBackup()
	if err != nil {
		t.Fatal(err)
	}

	// Sabotage the persist step: config.json becomes a directory, so
	// saveLocked cannot replace it and the import must roll back.
	if err := os.Remove(a.path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a.path, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.ImportBackup(zipData); err == nil {
		t.Fatal("import should fail when the config cannot be persisted")
	}
	if _, ok := a.FindSource("https://old.example.com/api.php/provide/vod/"); !ok {
		t.Error("failed import should leave the old config live （旧源X）")
	}
	if _, ok := a.FindSource("https://new.example.com/api.php/provide/vod/"); ok {
		t.Error("failed import should not leave the new config live （新源Y）")
	}
}
