package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// legacyLive returns the three version-1 default live seed entries.
func legacyLive(enabled bool) []Source {
	urls := []string{
		"https://peterhchina.github.io/iptv/IPTV-V4.m3u",
		"https://iptv-org.github.io/iptv/countries/cn.m3u",
		"https://peterhchina.github.io/iptv/IPTV-V6.m3u",
	}
	out := make([]Source, 0, len(urls))
	for _, u := range urls {
		out = append(out, Source{Name: "旧默认直播", URL: u, Kind: "live", Enabled: enabled, SubID: "default-live"})
	}
	return out
}

// curatedLiveURL was the built-in「精选直播」source's URL in seed
// versions 2–3 (served by the app itself at /builtin/live.m3u).
const curatedLiveURL = "/builtin/live.m3u"

// legacyDefaultSubs returns the subscription set as seeded before
// version 4 (VOD default + live default).
func legacyDefaultSubs() []Subscription {
	return []Subscription{
		{ID: "default-vod", Name: "官方默认订阅（点播）", URL: DefaultVODSubscriptionURL, Kind: "vod", IsDefault: true},
		{ID: "default-live", Name: "官方默认订阅（直播）", URL: "https://raw.githubusercontent.com/sdzwwwghb2019/miaokan/main/live.json", Kind: "live", IsDefault: true},
	}
}

func countKind(cfg *Config, kind string) int {
	n := 0
	for _, s := range cfg.Sources {
		if s.Kind == kind {
			n++
		}
	}
	return n
}

func TestMigrateStripLive(t *testing.T) {
	cfg := &Config{
		SeedVersion: 3,
		Subscriptions: append(legacyDefaultSubs(),
			Subscription{ID: "user-sub", Name: "我的订阅", URL: "https://me.example.com/sub.json", Kind: "vod"},
			Subscription{ID: "user-live-sub", Name: "我的直播订阅", URL: "https://me.example.com/live.json", Kind: "live"},
		),
		Settings:  defaultSettings(),
		Favorites: []FavItem{{SourceURL: "https://x.example.com/", VodID: "1", Name: "收藏片"}},
	}
	vod := seedVODSources()
	for i := range vod {
		if vod[i].Name == "红牛" {
			vod[i].Enabled = false // user's toggle must survive
		}
	}
	cfg.Sources = append(cfg.Sources, vod...)
	// Every flavour of live entry a pre-v4 config can hold:
	cfg.Sources = append(cfg.Sources, legacyLive(true)...)
	cfg.Sources = append(cfg.Sources,
		Source{Name: "精选直播", URL: curatedLiveURL, Kind: "live", Enabled: true, SubID: "default-live"},
		Source{Name: "订阅来的直播", URL: "https://me.example.com/tv.m3u", Kind: "live", Enabled: true, SubID: "user-live-sub"},
		Source{Name: "我的大列表", URL: "https://me.example.com/all.m3u", Kind: "live", Enabled: true, Custom: true},
		Source{Name: "我的点播", URL: "https://me.example.com/api.php/provide/vod/", Kind: "vod", Enabled: true, Custom: true},
	)
	cfg.Settings.ThemeColor = "rose"
	cfg.Settings.HomeView = "live" // pointed at the now-gone live view

	migrateStripLive(cfg)

	if cfg.SeedVersion != 4 {
		t.Fatalf("seed version not bumped to 4: %d", cfg.SeedVersion)
	}
	// No live anything survives.
	if n := countKind(cfg, "live"); n != 0 {
		t.Errorf("live sources survived the strip: %d", n)
	}
	for _, sub := range cfg.Subscriptions {
		if sub.Kind == "live" || sub.ID == "default-live" {
			t.Errorf("live subscription survived the strip: %+v", sub)
		}
	}
	// Subscriptions left: default VOD + the user's VOD one.
	if len(cfg.Subscriptions) != 2 {
		t.Errorf("subscriptions after strip = %d, want 2", len(cfg.Subscriptions))
	}
	// VOD sources untouched: the eight defaults + the custom one.
	if n := countKind(cfg, "vod"); n != len(siVODURLs)+1 {
		t.Errorf("vod sources after strip = %d, want %d", n, len(siVODURLs)+1)
	}
	if s, _ := vodByURL(cfg, "https://www.hongniuzy2.com/api.php/provide/vod"); s.Enabled {
		t.Error("红牛 should keep its disabled state across the strip")
	}
	if countVOD(cfg, "https://me.example.com/api.php/provide/vod/") != 1 {
		t.Error("user's custom VOD source was lost")
	}
	// Settings: home view reset, everything else preserved.
	if cfg.Settings.HomeView != "home" {
		t.Errorf("home view = %q, want reset to home", cfg.Settings.HomeView)
	}
	if cfg.Settings.ThemeColor != "rose" {
		t.Error("settings were touched beyond the home-view reset")
	}
	if len(cfg.Favorites) != 1 {
		t.Error("favorites were touched")
	}
}

func TestOpenStoreMigratesOnDiskConfig(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfgDir := filepath.Join(dir, "MeowWatch")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := &Config{ // no SeedVersion field value: a version-1 file
		Subscriptions: legacyDefaultSubs(),
		Settings:      defaultSettings(),
		Favorites:     []FavItem{},
	}
	old.Sources = append(old.Sources, seedVODSources()...)
	old.Sources = append(old.Sources, legacyLive(true)...)
	old.Sources = append(old.Sources,
		Source{Name: "精选直播", URL: curatedLiveURL, Kind: "live", Enabled: true, SubID: "default-live"},
	)
	data, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	snap := st.Snapshot()
	if snap.SeedVersion != currentSeedVersion {
		t.Fatalf("on-disk config not migrated, version=%d", snap.SeedVersion)
	}
	// The full chain (v1 → v4) leaves no live entries behind and the
	// VOD defaults are the current eight.
	if n := countKind(&snap, "live"); n != 0 {
		t.Fatalf("live sources survived the on-disk migration: %d", n)
	}
	for _, sub := range snap.Subscriptions {
		if sub.Kind == "live" {
			t.Fatalf("live subscription survived the on-disk migration: %+v", sub)
		}
	}
	if n := countKind(&snap, "vod"); n != len(siVODURLs) {
		t.Fatalf("vod sources after migration = %d, want %d", n, len(siVODURLs))
	}
	// And the migrated file on disk carries the new version.
	raw, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"seedVersion": `+strconv.Itoa(currentSeedVersion)) {
		t.Error("migrated config was not persisted")
	}
}

func TestSeededConfigIsVODOnly(t *testing.T) {
	cfg := seededConfig()
	if cfg.SeedVersion != currentSeedVersion {
		t.Fatal("fresh seed should start at the current seed version")
	}
	if n := countKind(cfg, "live"); n != 0 {
		t.Fatalf("fresh seed should have no live sources, got %d", n)
	}
	for _, sub := range cfg.Subscriptions {
		if sub.Kind == "live" {
			t.Errorf("fresh seed should have no live subscriptions: %+v", sub)
		}
	}
	if len(cfg.Subscriptions) != 1 {
		t.Errorf("fresh seed should have exactly the one VOD default subscription, got %d", len(cfg.Subscriptions))
	}
}

// siVODNames / siVODURLs mirror the published default subscription
// (vod.json) after the 2026-12-25 replacement of the four red sources.
var siVODNames = []string{"光速", "非凡", "豪华", "虎牙", "U酷", "360资源", "爱奇艺采集", "魔都"}
var siVODURLs = []string{
	"https://api.guangsuapi.com/api.php/provide/vod/",
	"http://api.ffzyapi.com/api.php/provide/vod",
	"https://hhzyapi.com/api.php/provide/vod/",
	"https://www.huyaapi.com/api.php/provide/vod/",
	"https://api.ukuapi88.com/api.php/provide/vod/",
	"https://360zy.com/api.php/provide/vod/",
	"https://iqiyizyapi.com/api.php/provide/vod/",
	"https://caiji.moduapi.cc/api.php/provide/vod/",
}

func TestSeededConfigVODMatchesSiSet(t *testing.T) {
	seeds := seedVODSources()
	if len(seeds) != len(siVODURLs) {
		t.Fatalf("fresh VOD seeds = %d, want %d", len(seeds), len(siVODURLs))
	}
	for i, s := range seeds {
		if s.Name != siVODNames[i] || s.URL != siVODURLs[i] {
			t.Errorf("seed %d = %s %s, want %s %s", i, s.Name, s.URL, siVODNames[i], siVODURLs[i])
		}
		if s.Kind != "vod" || !s.Enabled || s.SubID != "default-vod" {
			t.Errorf("seed %d wrong shape: %+v", i, s)
		}
	}
}

// legacyVOD returns the ten version-2 default VOD seed entries.
func legacyVOD(enabled bool) []Source {
	pairs := [][2]string{
		{"无尽", "http://api.wujinapi.com/api.php/provide/vod"},
		{"ikun", "https://ikunzyapi.com/api.php/provide/vod/"},
		{"非凡", "http://api.ffzyapi.com/api.php/provide/vod"},
		{"电影天堂", "https://caiji.dyttzyapi.com/api.php/provide/vod"},
		{"百度云", "https://api.apibdzy.com/api.php/provide/vod/"},
		{"索尼", "https://suoniapi.com/api.php/provide/vod/"},
		{"红牛", "https://www.hongniuzy2.com/api.php/provide/vod"},
		{"cxkjg", "https://ys.cxkjg.cn/api/provide/vod"},
		{"360资源", "https://360zy.com/api.php/provide/vod/"},
		{"爱奇艺采集", "https://iqiyizyapi.com/api.php/provide/vod/"},
	}
	out := make([]Source, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, Source{Name: p[0], URL: p[1], Kind: "vod", Enabled: enabled, SubID: "default-vod"})
	}
	return out
}

func countVOD(cfg *Config, url string) int {
	n := 0
	for _, s := range cfg.Sources {
		if s.Kind == "vod" && NormalizeSourceURL(s.URL) == NormalizeSourceURL(url) {
			n++
		}
	}
	return n
}

func vodByURL(cfg *Config, url string) (Source, bool) {
	for _, s := range cfg.Sources {
		if s.Kind == "vod" && NormalizeSourceURL(s.URL) == NormalizeSourceURL(url) {
			return s, true
		}
	}
	return Source{}, false
}

func TestMigrateVODSeedsReplacesLegacy(t *testing.T) {
	cfg := &Config{
		SeedVersion:   2,
		Subscriptions: append(defaultSubscriptions(), Subscription{ID: "user-sub", Name: "我的订阅", URL: "https://me.example.com/sub.json", Kind: "vod"}),
		Settings:      defaultSettings(),
	}
	old := legacyVOD(true)
	for i := range old {
		if old[i].Name == "非凡" {
			old[i].Enabled = false // user had this one switched off
		}
	}
	cfg.Sources = append(cfg.Sources, old...)
	cfg.Sources = append(cfg.Sources,
		Source{Name: "我的点播", URL: "https://me.example.com/api.php/provide/vod/", Kind: "vod", Enabled: true, Custom: true},
	)
	cfg.Settings.ThemeColor = "rose"

	migrateVODSeeds(cfg)

	if cfg.SeedVersion != 3 {
		t.Fatalf("seed version not bumped to 3: %d", cfg.SeedVersion)
	}
	// Dropped sources (legacy-only and the 2026-12-25 red four) are gone.
	for _, u := range []string{
		"https://ikunzyapi.com/api.php/provide/vod/",
		"https://caiji.dyttzyapi.com/api.php/provide/vod",
		"https://suoniapi.com/api.php/provide/vod/",
		"http://api.wujinapi.com/api.php/provide/vod",
		"https://api.apibdzy.com/api.php/provide/vod/",
		"https://www.hongniuzy2.com/api.php/provide/vod",
		"https://ys.cxkjg.cn/api/provide/vod",
	} {
		if countVOD(cfg, u) != 0 {
			t.Errorf("dropped default still present: %s", u)
		}
	}
	// The new eight are present exactly once, in Si's relative order.
	last := -1
	for _, u := range siVODURLs {
		if n := countVOD(cfg, u); n != 1 {
			t.Fatalf("new default %s count = %d, want 1", u, n)
		}
		idx := -1
		for i, s := range cfg.Sources {
			if s.Kind == "vod" && NormalizeSourceURL(s.URL) == NormalizeSourceURL(u) {
				idx = i
			}
		}
		if idx < last {
			t.Errorf("new defaults out of order at %s", u)
		}
		last = idx
	}
	// On/off state carried over: 非凡 was off and stays off; newcomers
	// （光速/魔都） follow the group (mostly on → on).
	if s, _ := vodByURL(cfg, "http://api.ffzyapi.com/api.php/provide/vod"); s.Enabled {
		t.Error("非凡 should keep its disabled state across the migration")
	}
	if s, _ := vodByURL(cfg, "https://caiji.moduapi.cc/api.php/provide/vod/"); !s.Enabled {
		t.Error("魔都 should start enabled when the old defaults were (mostly) on")
	}
	if s, _ := vodByURL(cfg, "https://api.guangsuapi.com/api.php/provide/vod/"); !s.Enabled {
		t.Error("光速 should start enabled when the old defaults were (mostly) on")
	}
	// User data untouched: custom source, user subscription, settings.
	if countVOD(cfg, "https://me.example.com/api.php/provide/vod/") != 1 {
		t.Error("user's custom VOD source was lost")
	}
	foundUserSub := false
	for _, sub := range cfg.Subscriptions {
		if sub.ID == "user-sub" {
			foundUserSub = true
		}
	}
	if !foundUserSub {
		t.Error("user subscription was lost")
	}
	if cfg.Settings.ThemeColor != "rose" {
		t.Error("settings were touched")
	}
}

func TestMigrateVODSeedsRespectsDisabled(t *testing.T) {
	cfg := &Config{SeedVersion: 2, Subscriptions: defaultSubscriptions()}
	cfg.Sources = append(cfg.Sources, legacyVOD(false)...)
	migrateVODSeeds(cfg)
	seen := 0
	for _, s := range cfg.Sources {
		if s.Kind == "vod" && s.SubID == "default-vod" {
			seen++
			if s.Enabled {
				t.Errorf("new default %s should stay disabled when all old defaults were off", s.Name)
			}
		}
	}
	if seen != len(siVODURLs) {
		t.Errorf("migrated default count = %d, want %d", seen, len(siVODURLs))
	}
}

func TestMigrateVODSeedsLeavesWipedInstallAlone(t *testing.T) {
	// User deliberately removed every default VOD entry: migration
	// must not resurrect any of them.
	cfg := &Config{
		SeedVersion:   2,
		Subscriptions: []Subscription{{ID: "user-sub", Name: "我的订阅", URL: "https://me.example.com/sub.json", Kind: "vod"}},
	}
	cfg.Sources = append(cfg.Sources,
		Source{Name: "我的点播", URL: "https://me.example.com/api.php/provide/vod/", Kind: "vod", Enabled: true, Custom: true},
	)
	migrateVODSeeds(cfg)
	for _, u := range siVODURLs {
		if countVOD(cfg, u) != 0 {
			t.Errorf("default resurrected in a wiped install: %s", u)
		}
	}
	if len(cfg.Sources) != 1 {
		t.Errorf("unexpected source count after no-op migration: %d", len(cfg.Sources))
	}
	if cfg.SeedVersion != 3 {
		t.Error("version should still be bumped to 3")
	}
}

func TestMigrateVODSeedsV5ReplacesRedFour(t *testing.T) {
	cfg := &Config{SeedVersion: 4, Subscriptions: defaultSubscriptions(),
		Settings: defaultSettings()}
	old := []Source{
		{Name: "无尽", URL: "http://api.wujinapi.com/api.php/provide/vod", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "非凡", URL: "http://api.ffzyapi.com/api.php/provide/vod", Kind: "vod", Enabled: false, SubID: "default-vod"},
		{Name: "百度云", URL: "https://api.apibdzy.com/api.php/provide/vod/", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "红牛", URL: "https://www.hongniuzy2.com/api.php/provide/vod", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "量子", URL: "https://cj.lziapi.com/api.php/provide/vod/", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "360资源", URL: "https://360zy.com/api.php/provide/vod/", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "爱奇艺采集", URL: "https://iqiyizyapi.com/api.php/provide/vod/", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "魔都", URL: "https://caiji.moduapi.cc/api.php/provide/vod/", Kind: "vod", Enabled: true, SubID: "default-vod"},
		{Name: "我的点播", URL: "https://me.example.com/api.php/provide/vod/", Kind: "vod", Enabled: true, Custom: true},
	}
	cfg.Sources = append(cfg.Sources, old...)
	migrateVODSeedsV5(cfg)
	if cfg.SeedVersion != 5 {
		t.Fatalf("seed version = %d, want 5", cfg.SeedVersion)
	}
	for _, u := range siVODURLs {
		if n := countVOD(cfg, u); n != 1 {
			t.Errorf("new default %s count = %d, want 1", u, n)
		}
	}
	for _, u := range []string{
		"http://api.wujinapi.com/api.php/provide/vod",
		"https://api.apibdzy.com/api.php/provide/vod/",
		"https://www.hongniuzy2.com/api.php/provide/vod",
		"https://cj.lziapi.com/api.php/provide/vod/",
	} {
		if countVOD(cfg, u) != 0 {
			t.Errorf("replaced default still present: %s", u)
		}
	}
	if s, _ := vodByURL(cfg, "http://api.ffzyapi.com/api.php/provide/vod"); s.Enabled {
		t.Error("非凡 should keep its disabled state")
	}
	if s, _ := vodByURL(cfg, "https://api.guangsuapi.com/api.php/provide/vod/"); !s.Enabled {
		t.Error("光速 should start enabled (group mostly on)")
	}
	if countVOD(cfg, "https://me.example.com/api.php/provide/vod/") != 1 {
		t.Error("custom source lost")
	}
	// No old defaults → nothing re-added.
	cfg2 := &Config{SeedVersion: 4}
	migrateVODSeedsV5(cfg2)
	if len(cfg2.Sources) != 0 {
		t.Errorf("empty config gained %d sources", len(cfg2.Sources))
	}
}
