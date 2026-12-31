package app

// Regression tests for the v1.1 audit fixes: silent default-
// subscription refresh, RestoreDefault Custom flag, history /
// favorites encryption + display-name masking, cross-subscription
// deduplication, Android update platform gate, health decay.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func openAuditStore(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("LITV_CONFIG_DIR", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	return st, dir
}

// 1. Silent startup refresh: due after 24h, throttled inside it,
// failure keeps sources and does not stamp the throttle.
func TestAutoRefreshDefaultSubscription(t *testing.T) {
	st, _ := openAuditStore(t)
	now := time.Now()
	// Fresh seed counts as just-refreshed: not due.
	if _, due := st.DefaultSubscriptionDue(now); due {
		t.Fatal("fresh install should not be due for silent refresh")
	}
	// Age the stamp past 24h.
	if err := st.mutate(func(cfg *Config) {
		cfg.DefaultSubRefreshedAt = now.Add(-25 * time.Hour).Unix()
	}); err != nil {
		t.Fatal(err)
	}
	fetchCalls := 0
	srv := &Server{store: st, fetchSub: func(ctx context.Context, subURL, kind string) (string, []Source, error) {
		fetchCalls++
		return "官方默认订阅（点播）", []Source{
			{Name: "新默认", URL: "https://fresh.example/vod/", Kind: "vod", Enabled: true},
		}, nil
	}}
	if !srv.autoRefreshDefaultSubscription(context.Background(), now) {
		t.Fatal("due refresh did not run")
	}
	if fetchCalls != 1 {
		t.Fatalf("fetchCalls = %d, want 1", fetchCalls)
	}
	if _, ok := st.FindSource("https://fresh.example/vod/"); !ok {
		t.Fatal("refreshed source not installed")
	}
	// Inside the 24h window now: no second fetch.
	if srv.autoRefreshDefaultSubscription(context.Background(), now.Add(time.Hour)) {
		t.Fatal("refresh ran again inside 24h throttle")
	}
	if fetchCalls != 1 {
		t.Fatalf("fetchCalls = %d after throttled call, want 1", fetchCalls)
	}

	// Failure: sources kept, stamp untouched so next launch retries.
	if err := st.mutate(func(cfg *Config) { cfg.DefaultSubRefreshedAt = 0 }); err != nil {
		t.Fatal(err)
	}
	srv.fetchSub = func(ctx context.Context, subURL, kind string) (string, []Source, error) {
		return "", nil, errors.New("network down")
	}
	if srv.autoRefreshDefaultSubscription(context.Background(), now) {
		t.Fatal("failed refresh reported success")
	}
	if _, ok := st.FindSource("https://fresh.example/vod/"); !ok {
		t.Fatal("failed refresh lost existing sources")
	}
	if st.Snapshot().DefaultSubRefreshedAt != 0 {
		t.Fatal("failed refresh stamped the throttle")
	}
}

// 3. RestoreDefault must clear Custom on a hand-added duplicate of a
// default source, or the next refresh drops it entirely.
func TestRestoreDefaultClearsCustomAndSurvivesRefresh(t *testing.T) {
	st, _ := openAuditStore(t)
	seed := seedVODSources()[0]
	// Simulate: user hand-added the same address (Custom, no sub),
	// default entry gone.
	if err := st.mutate(func(cfg *Config) {
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) == NormalizeSourceURL(seed.URL) {
				cfg.Sources[i].Custom = true
				cfg.Sources[i].SubID = ""
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.RestoreDefault(); err != nil {
		t.Fatal(err)
	}
	got, ok := st.FindSource(seed.URL)
	if !ok || got.Custom || got.SubID != "default-vod" {
		t.Fatalf("after RestoreDefault: %+v ok=%v, want Custom=false SubID=default-vod", got, ok)
	}
	// Refresh with the seed list: the source must still be there.
	sub := Subscription{ID: "default-vod", Name: "官方默认订阅（点播）", URL: DefaultVODSubscriptionURL, Kind: "vod", IsDefault: true}
	fresh := make([]Source, 0, 8)
	for _, s := range seedVODSources() {
		fresh = append(fresh, Source{Name: s.Name, URL: s.URL, Kind: "vod", Enabled: true})
	}
	if err := st.AddSubscription(sub, fresh); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.FindSource(seed.URL); !ok {
		t.Fatal("default source vanished on refresh after RestoreDefault")
	}

	// Legacy broken state already on disk (Custom=true AND
	// SubID=default-vod) must also survive a refresh.
	if err := st.mutate(func(cfg *Config) {
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) == NormalizeSourceURL(seed.URL) {
				cfg.Sources[i].Custom = true
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddSubscription(sub, fresh); err != nil {
		t.Fatal(err)
	}
	if _, ok := st.FindSource(seed.URL); !ok {
		t.Fatal("legacy Custom+SubID source vanished on refresh")
	}
}

// 6. Cross-subscription dedup, dedup-to-zero refusal, actual count.
func TestSubscriptionCrossDedupAndZeroRefusal(t *testing.T) {
	st, _ := openAuditStore(t)
	subA := Subscription{ID: "a", Name: "A", URL: "https://a.example/sub.json", Kind: "vod"}
	subB := Subscription{ID: "b", Name: "B", URL: "https://b.example/sub.json", Kind: "vod"}
	src := func(name, url string) Source {
		return Source{Name: name, URL: url, Kind: "vod", Enabled: true}
	}
	n, err := st.addSubscriptionCounted(subA, []Source{
		src("甲", "https://x.example/vod/"), src("乙", "https://y.example/vod/"),
	})
	if err != nil || n != 2 {
		t.Fatalf("subA installed %d, err %v; want 2", n, err)
	}
	// B carries x again (http variant) plus z: only z installs.
	n, err = st.addSubscriptionCounted(subB, []Source{
		src("甲副本", "http://x.example/vod"), src("丙", "https://z.example/vod/"),
	})
	if err != nil || n != 1 {
		t.Fatalf("subB installed %d, err %v; want 1 (actual count after dedup)", n, err)
	}
	count := 0
	for _, s := range st.Snapshot().Sources {
		if sourceIdentityKey(s.URL) == sourceIdentityKey("https://x.example/vod/") {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("shared source appears %d times, want 1", count)
	}
	// Dedup-to-zero for a new subscription: refused, not registered.
	subC := Subscription{ID: "c", Name: "C", URL: "https://c.example/sub.json", Kind: "vod"}
	if _, err := st.addSubscriptionCounted(subC, []Source{src("甲", "https://x.example/vod/")}); err == nil {
		t.Fatal("dedup-to-zero subscription accepted")
	}
	for _, sub := range st.Snapshot().Subscriptions {
		if sub.ID == "c" {
			t.Fatal("refused subscription was registered")
		}
	}
	// Dedup-to-zero on refresh of B: B's existing source is kept.
	if _, err := st.addSubscriptionCounted(subB, []Source{src("甲", "https://x.example/vod/")}); err == nil {
		t.Fatal("dedup-to-zero refresh accepted")
	}
	if _, ok := st.FindSource("https://z.example/vod/"); !ok {
		t.Fatal("dedup-to-zero refresh cleared existing sources")
	}
	// All of B's sources switched off: a refresh bringing a new
	// address must not resurrect the subscription as enabled.
	if err := st.SetSourceEnabled("https://z.example/vod/", false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.addSubscriptionCounted(subB, []Source{
		src("丙", "https://z.example/vod/"), src("丁", "https://w.example/vod/"),
	}); err != nil {
		t.Fatal(err)
	}
	if w, ok := st.FindSource("https://w.example/vod/"); !ok || w.Enabled {
		t.Fatalf("new source in all-off subscription enabled=%v ok=%v, want disabled", w.Enabled, ok)
	}
}

// 4+5. History encryption, migration, display masking, resume key.
func TestHistoryEncryptionAndDisplayName(t *testing.T) {
	st, dir := openAuditStore(t)
	seed := seedVODSources()[0]
	entries, err := st.RecordHistory(HistoryEntry{
		SourceURL: seed.URL, Source: seed.Name, VodID: "42",
		Name: "某片", Line: 1, Ep: 2, Pos: 300, UpdatedAt: 1000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Source != "默认源1" {
		t.Fatalf("recorded entry display = %+v, want source 默认源1", entries)
	}
	raw, err := os.ReadFile(filepath.Join(dir, historyFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "mw1:") {
		t.Fatal("history.json not encrypted")
	}
	if strings.Contains(string(raw), seed.Name) || strings.Contains(string(raw), "guangsuapi") {
		t.Fatalf("history.json leaks plaintext source: %s", raw)
	}
	// Resume key unchanged across reopen: plaintext URL|vodId.
	reopened, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.HistoryEntries()
	if len(got) != 1 || historyKey(got[0]) != seed.URL+"|42" || got[0].Pos != 300 {
		t.Fatalf("reopened history = %+v, want key %s|42 pos 300", got, seed.URL)
	}
	if _, err := reopened.RemoveHistory(seed.URL, "42"); err != nil {
		t.Fatal(err)
	}
	if len(reopened.HistoryEntries()) != 0 {
		t.Fatal("remove by plaintext key failed")
	}
}

func TestHistoryPlaintextMigrationAndBrokenCiphertext(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("LITV_CONFIG_DIR", dir)
	seed := seedVODSources()[1]
	plain := []HistoryEntry{{
		SourceURL: seed.URL, Source: seed.Name, VodID: "7",
		Name: "旧片", Pos: 60, UpdatedAt: 500,
	}}
	raw, _ := json.Marshal(plain)
	if err := os.WriteFile(filepath.Join(dir, historyFileName), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	// Proactively rewritten encrypted at startup.
	raw2, err := os.ReadFile(filepath.Join(dir, historyFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw2), seed.Name) || !strings.Contains(string(raw2), "mw1:") {
		t.Fatalf("plaintext history not migrated: %s", raw2)
	}
	got := st.HistoryEntries()
	if len(got) != 1 || got[0].Source != "默认源2" || got[0].SourceURL != seed.URL {
		t.Fatalf("migrated entry = %+v", got)
	}

	// Broken ciphertext: preserved byte-for-byte, never displayed.
	broken := []HistoryEntry{{
		SourceURL: "mw1:not-real-ciphertext", Source: "mw1:also-broken",
		VodID: "9", Name: "坏片", UpdatedAt: 600,
	}}
	raw3, _ := json.Marshal(broken)
	if err := os.WriteFile(filepath.Join(dir, historyFileName), raw3, 0o644); err != nil {
		t.Fatal(err)
	}
	st2, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	got = st2.HistoryEntries()
	if len(got) != 1 || strings.Contains(got[0].Source, "mw1:") {
		t.Fatalf("broken entry display leaks ciphertext: %+v", got)
	}
	if _, err := st2.RecordHistory(HistoryEntry{
		SourceURL: "https://custom.example/vod/", Source: "我的源",
		VodID: "1", Name: "新片", UpdatedAt: 700,
	}); err != nil {
		t.Fatal(err)
	}
	raw4, err := os.ReadFile(filepath.Join(dir, historyFileName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw4), "mw1:not-real-ciphertext") ||
		!strings.Contains(string(raw4), "mw1:also-broken") {
		t.Fatalf("broken ciphertext not preserved: %s", raw4)
	}
}

// 4+5. Favorites / source names encrypted on disk; default real name
// masked after deletion or address change; custom names kept.
func TestFavoritesAndSourceNamesEncryptedAndMasked(t *testing.T) {
	st, dir := openAuditStore(t)
	seed := seedVODSources()[0]
	if _, err := st.ToggleFavorite(FavItem{
		SourceURL: seed.URL, Source: seed.Name, VodID: "5", Name: "收藏片",
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), seed.Name) || strings.Contains(string(raw), "guangsuapi") {
		t.Fatalf("config.json leaks default source name/address: %s", raw)
	}
	snap := st.Snapshot()
	if len(snap.Favorites) != 1 || snap.Favorites[0].Source != "默认源1" ||
		snap.Favorites[0].SourceURL != seed.URL {
		t.Fatalf("favorite snapshot = %+v", snap.Favorites)
	}
	// Reopen: names decrypt back in memory.
	reopened, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if src, ok := reopened.FindSource(seed.URL); !ok || src.Name != seed.Name {
		t.Fatalf("source name did not round-trip: %+v ok=%v", src, ok)
	}

	// Address changed / source deleted: stored real name still masked
	// (name match), legacy default name masked, custom name kept.
	st2, _ := openAuditStore(t)
	if err := st2.mutate(func(cfg *Config) {
		cfg.Favorites = []FavItem{
			{SourceURL: "https://moved.example/vod/", Source: seed.Name, VodID: "1", Name: "a"},
			{SourceURL: "https://gone.example/vod/", Source: "无尽", VodID: "2", Name: "b"},
			{SourceURL: "https://gone2.example/vod/", Source: "我的源", VodID: "3", Name: "c"},
		}
	}); err != nil {
		t.Fatal(err)
	}
	favs := st2.Snapshot().Favorites
	if favs[0].Source != "默认源1" || favs[1].Source != "默认源" || favs[2].Source != "我的源" {
		t.Fatalf("display masking wrong: %+v", favs)
	}
}

// 7. Android update platform gate.
func TestAndroidUpdatePlatformGate(t *testing.T) {
	st, _ := openAuditStore(t)
	srv := &Server{store: st, upd: &updater{phase: "idle", manifest: &Manifest{
		Version: "1.1.0",
		Android: &AndroidManifest{Version: "1.0.2", VersionCode: 15}, // placeholder block
	}}}
	post := func(path, body string) (int, string) {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		rec := httptest.NewRecorder()
		if strings.HasSuffix(path, "start") {
			srv.handleAndroidUpdateStart(rec, req)
		} else {
			srv.handleAndroidUpdateApply(rec, req)
		}
		return rec.Code, rec.Body.String()
	}
	for _, body := range []string{`{}`, `{"platform":"tv"}`, `{"platform":"windows"}`} {
		code, resp := post("/api/update/android/start", body)
		if code != http.StatusBadRequest || !strings.Contains(resp, "安卓手机") {
			t.Errorf("start %s: %d %s, want platform refusal", body, code, resp)
		}
	}
	// Phone marker passes the gate and hits the placeholder check.
	code, resp := post("/api/update/android/start", `{"platform":"android"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp, "还没开通") {
		t.Errorf("start android+placeholder: %d %s, want 还没开通", code, resp)
	}
	// Apply: explicit non-android refused; empty body (the shell)
	// reaches the ready/kind check instead of the platform gate.
	code, resp = post("/api/update/android/apply", `{"platform":"tv"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp, "安卓手机") {
		t.Errorf("apply tv: %d %s, want platform refusal", code, resp)
	}
	code, resp = post("/api/update/android/apply", ``)
	if code != http.StatusBadRequest || !strings.Contains(resp, "还没下载完") {
		t.Errorf("apply empty (shell): %d %s, want 还没下载完", code, resp)
	}
}

// 8. Health decay/cap + write coalescing.
func TestHealthDecayCapAndCoalescedWrites(t *testing.T) {
	// Legacy unbounded counts: a formerly perfect source that died
	// must not outrank unknown/living sources.
	dead := Source{Name: "dead", OKCount: 1000, FailCount: 20, Status: "fail"}
	if healthScore(dead) >= 0 {
		t.Errorf("dead legacy source score %v, want < 0 (unknown)", healthScore(dead))
	}
	modest := Source{Name: "modest", OKCount: 8, FailCount: 2, Status: "ok"}
	dying := Source{Name: "dying", OKCount: 1000, FailCount: 10, Status: "fail"}
	if healthScore(dying) >= healthScore(modest) {
		t.Errorf("dying legacy %v outranks modest living %v", healthScore(dying), healthScore(modest))
	}

	st, dir := openAuditStore(t)
	seed := seedVODSources()[0]
	if err := st.mutate(func(cfg *Config) {
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) == NormalizeSourceURL(seed.URL) {
				cfg.Sources[i].OKCount = 1000
				cfg.Sources[i].FailCount = 0
			}
		}
	}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		st.MarkHealth(seed.URL, false, -1, int64(2000+i))
	}
	got, _ := st.FindSource(seed.URL)
	if got.OKCount+got.FailCount > healthCountCap+1 {
		t.Errorf("counts not decayed to window: ok=%d fail=%d", got.OKCount, got.FailCount)
	}
	if healthScore(got) >= 0 {
		t.Errorf("after 10 fresh failures score %v, want < 0", healthScore(got))
	}

	// Write coalescing: first mark of a burst saves, the rest share
	// one trailing save.
	oldDelay := healthSaveDelay
	healthSaveDelay = 60 * time.Millisecond
	defer func() { healthSaveDelay = oldDelay }()
	st2, dir2 := openAuditStore(t)
	_ = dir
	for i := 0; i < 5; i++ {
		st2.MarkHealth(seed.URL, true, 100, int64(3000+i))
	}
	readOK := func() int {
		raw, err := os.ReadFile(filepath.Join(dir2, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			Sources []struct {
				OKCount int `json:"okCount"`
			} `json:"sources"`
		}
		if err := json.Unmarshal(raw, &cfg); err != nil {
			t.Fatal(err)
		}
		return cfg.Sources[0].OKCount
	}
	if n := readOK(); n != 1 {
		t.Errorf("burst wrote through per mark: file okCount=%d, want 1 (first only)", n)
	}
	time.Sleep(250 * time.Millisecond)
	if n := readOK(); n != 5 {
		t.Errorf("trailing coalesced save missing: file okCount=%d, want 5", n)
	}
	// Mark for an unknown source writes nothing.
	before, _ := os.ReadFile(filepath.Join(dir2, "config.json"))
	st2.MarkHealth("https://nope.example/vod/", true, 10, 4000)
	after, _ := os.ReadFile(filepath.Join(dir2, "config.json"))
	if string(before) != string(after) {
		t.Error("unknown-source mark rewrote config.json")
	}
}
