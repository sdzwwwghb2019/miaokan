// Package app implements LiteV's local store, CMS aggregation, proxy and
// HTTP API. Clean-room implementation written for LiteV; no third-party
// project code is copied.
package app

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The real published subscription file in the 喵看 GitHub repo
// (sdzwwwghb2019/miaokan; the repo is currently private at the author's
// request and will be made public when he publishes). The address is
// compiled in so the default subscription entry can always be restored,
// even offline.
const DefaultVODSubscriptionURL = "https://raw.githubusercontent.com/sdzwwwghb2019/miaokan/main/vod.json"

// Subscription is one subscription URL the user added (or the built-in
// default). Its parsed sources live in Config.Sources with SubID set.
type Subscription struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	URL       string `json:"url"`
	Kind      string `json:"kind"` // "vod" ("live" only in pre-v4 configs; stripped on migration)
	IsDefault bool   `json:"isDefault"`
}

// Source is a single playable source entry.
type Source struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Kind    string `json:"kind"` // "vod" ("live" only in pre-v4 configs; stripped on migration)
	Enabled bool   `json:"enabled"`
	SubID   string `json:"subId,omitempty"` // "" means custom / standalone
	Custom  bool   `json:"custom,omitempty"`
	// Status is the last observed availability: "", "ok" or "fail".
	Status    string `json:"status,omitempty"`
	CheckedAt int64  `json:"checkedAt,omitempty"`
}

// Settings are the user-tweakable preferences (design doc section 4).
type Settings struct {
	ThemeColor  string  `json:"themeColor"`  // preset key, or "custom"
	CustomColor string  `json:"customColor"` // hex, used when ThemeColor == "custom"
	Dark        bool    `json:"dark"`
	PlayRate    float64 `json:"playRate"`
	AutoNext    bool    `json:"autoNext"`
	SkipIntro   int     `json:"skipIntro"`   // seconds
	HomeView    string  `json:"homeView"`    // "home" | "favorites"
	HomeShow    string  `json:"homeShow"`    // 首页展示： "hot" | "none" (see normalizeHomeShow; "custom" 图片模式已于 2026-12-08 下线，读到一律归 hot)
	CareMode    bool    `json:"careMode"`    // 关怀模式： larger text, bigger targets, stronger muted contrast
	CareLevel   string  `json:"careLevel"`   // 关怀模式档位： "light" | "medium" | "heavy" (see normalizeCareLevel)
	AmbientGlow bool    `json:"ambientGlow"` // 播放氛围光 (round 22): soft glow around the video tinted by the current frame; absent key in old configs means ON (see prepareConfig)
	DevMode     bool    `json:"devMode"`     // 开发模式 (round 25): unlocked by clicking the sidebar logo 7 times; unlocks the 摸鱼模式 panel in settings
	StealthMode bool    `json:"stealthMode"` // 摸鱼模式 (round 25): shows the PiP button and arms the boss key; default off, meaningless until DevMode is unlocked
	AutoUpdate  bool    `json:"autoUpdate"`  // 自动检查更新 (round 27): silently check version.json on startup; absent key in old configs means ON (see prepareConfig)
	HistoryDir  string  `json:"historyDir"`  // 观看历史保存位置 (v1.0.6): user-chosen folder for history.json; "" means the config dir
}

// FavItem is a bookmarked video.
type FavItem struct {
	SourceURL string `json:"sourceUrl"`
	Source    string `json:"source"`
	VodID     string `json:"vodId"`
	Name      string `json:"name"`
	Pic       string `json:"pic"`
	Remarks   string `json:"remarks,omitempty"`
	AddedAt   int64  `json:"addedAt"`
}

// Config is everything persisted to config.json.
type Config struct {
	SeedVersion   int            `json:"seedVersion"`
	Subscriptions []Subscription `json:"subscriptions"`
	Sources       []Source       `json:"sources"`
	Settings      Settings       `json:"settings"`
	Favorites     []FavItem      `json:"favorites"`
	// 注：老配置里的 homePics 键（首页自定义图片，已下线）解码时被
	// 忽略，下一次保存时自然消失；图片目录在 OpenStore 里清掉。
}

// currentSeedVersion tracks the built-in seed layout. Version 1 (the
// implicit version of every config written before this field existed)
// seeded three bulky third-party live m3u subscriptions; version 2
// replaced them with the single curated built-in live source; version 3
// swapped the default VOD set for Si's current home-tested eight;
// version 4 removed the live-TV section entirely and strips every
// live-type entry; version 5 replaced four default VOD sources that
// showed red on Scott's machine (2026-12-25). OpenStore migrates older
// configs in version order — see migrateVODSeeds, migrateStripLive and
// migrateVODSeedsV5.
const currentSeedVersion = 5

func defaultSettings() Settings {
	return Settings{
		ThemeColor:  "violet",
		CustomColor: "#7c6cf0",
		Dark:        true,
		PlayRate:    1,
		AutoNext:    true,
		SkipIntro:   0,
		HomeView:    "home",
		HomeShow:    "hot",
		CareLevel:   "light",
		AmbientGlow: true,
		AutoUpdate:  true,
	}
}

// normalizeCareLevel maps any stored careLevel onto one of the three
// tiers. A stored valid tier is respected as-is. Anything unknown —
// including "" from configs written before the field existed — reads
// as "light" (round 10, Si's call): care mode is off by default and a
// first switch-on should start gentle; the user can still step up to
// 中度/重度 afterwards, and that stored choice is then respected.
func normalizeCareLevel(v string) string {
	switch v {
	case "light", "medium", "heavy":
		return v
	}
	return "light"
}

// normalizeHomeShow maps any stored homeShow onto one of the two
// home-display modes; anything unknown reads as "hot" (the historic
// default: Douban hot recommendations on the home page). The third
// mode, "custom" (user-uploaded pictures), was removed on
// 2026-12-08 — a stored "custom" lands here and becomes "hot".
func normalizeHomeShow(v string) string {
	switch v {
	case "hot", "none":
		return v
	}
	return "hot"
}

// migrateHomeShow upgrades a pre-round-11 config: the old boolean
// doubanHot setting becomes the two-way homeShow. doubanHot is the
// raw pointer decoded from the config file (nil = the key was absent,
// which also means "hot": the checkbox defaulted to checked). A config
// that already carries a valid homeShow keeps it untouched; a stored
// "custom" (the removed picture mode) also lands in the derivation
// below and, doubanHot being long gone from such configs, becomes
// "hot".
func migrateHomeShow(cfg *Config, doubanHot *bool) {
	if cfg.Settings.HomeShow == "custom" {
		// The picture mode was removed (2026-12-08); its users land
		// on the default showcase — homeShow is the newer key, so it
		// wins over whatever the legacy bool in the file still says.
		cfg.Settings.HomeShow = "hot"
		return
	}
	switch cfg.Settings.HomeShow {
	case "hot", "none":
		return
	}
	if doubanHot != nil && !*doubanHot {
		cfg.Settings.HomeShow = "none"
	} else {
		cfg.Settings.HomeShow = "hot"
	}
}

// seedVODSources mirrors the published default subscription (vod.json)
// as the built-in snapshot, so a fresh install works immediately, even
// before the subscription file is reachable. 2026-12-25: 无尽/百度云/
// 红牛/量子 showed red on Scott's machine; replacements 光速/豪华/
// 虎牙/U酷 are the ones that passed his domestic-network test the
// same day （新浪/1080zyk/西瓜/ikun/极速/MG/金鹰/火狐/电影天堂 did not).
func seedVODSources() []Source {
	raw := []Source{
		{Name: "光速", URL: "https://api.guangsuapi.com/api.php/provide/vod/"},
		{Name: "非凡", URL: "http://api.ffzyapi.com/api.php/provide/vod"},
		{Name: "豪华", URL: "https://hhzyapi.com/api.php/provide/vod/"},
		{Name: "虎牙", URL: "https://www.huyaapi.com/api.php/provide/vod/"},
		{Name: "U酷", URL: "https://api.ukuapi88.com/api.php/provide/vod/"},
		{Name: "360资源", URL: "https://360zy.com/api.php/provide/vod/"},
		{Name: "爱奇艺采集", URL: "https://iqiyizyapi.com/api.php/provide/vod/"},
		{Name: "魔都", URL: "https://caiji.moduapi.cc/api.php/provide/vod/"},
	}
	for i := range raw {
		raw[i].Kind = "vod"
		raw[i].Enabled = true
		raw[i].SubID = "default-vod"
	}
	return raw
}

// migrateStripLive upgrades a pre-version-4 config: the live-TV
// section is gone, so every live-type entry goes with it — the three
// legacy default live subscriptions (if a config somehow still has
// them), the curated built-in live source, and any live subscriptions
// or sources the user added himself (the category no longer exists).
// Everything else — VOD sources and their on/off state, custom
// sources, VOD subscriptions, settings, favorites — is preserved
// exactly. A stored home-view preference pointing at the live view
// falls back to the home view.
func migrateStripLive(cfg *Config) {
	subs := cfg.Subscriptions[:0]
	for _, sub := range cfg.Subscriptions {
		if sub.Kind == "live" || sub.ID == "default-live" {
			continue
		}
		subs = append(subs, sub)
	}
	cfg.Subscriptions = subs
	srcs := cfg.Sources[:0]
	for _, src := range cfg.Sources {
		if src.Kind == "live" {
			continue
		}
		srcs = append(srcs, src)
	}
	cfg.Sources = srcs
	if cfg.Settings.HomeView == "live" {
		cfg.Settings.HomeView = "home"
	}
	cfg.SeedVersion = 4
}

// legacyVODSeedURLs are the version-2 default VOD entries (the ten
// sources verified on 2026-12-04), matched during migration
// (normalized-URL identity).
var legacyVODSeedURLs = map[string]bool{
	NormalizeSourceURL("http://api.wujinapi.com/api.php/provide/vod"):     true,
	NormalizeSourceURL("https://ikunzyapi.com/api.php/provide/vod/"):      true,
	NormalizeSourceURL("http://api.ffzyapi.com/api.php/provide/vod"):      true,
	NormalizeSourceURL("https://caiji.dyttzyapi.com/api.php/provide/vod"): true,
	NormalizeSourceURL("https://api.apibdzy.com/api.php/provide/vod/"):    true,
	NormalizeSourceURL("https://suoniapi.com/api.php/provide/vod/"):       true,
	NormalizeSourceURL("https://www.hongniuzy2.com/api.php/provide/vod"):  true,
	NormalizeSourceURL("https://ys.cxkjg.cn/api/provide/vod"):             true,
	NormalizeSourceURL("https://360zy.com/api.php/provide/vod/"):          true,
	NormalizeSourceURL("https://iqiyizyapi.com/api.php/provide/vod/"):     true,
}

// migrateVODSeeds upgrades a pre-version-3 config: the ten version-2
// default VOD entries are replaced, in place, by the current eight
// (seedVODSources). On/off state carries over per URL for sources in
// both sets; the one newcomer （魔都） follows the group — if every old
// default was off, the whole new set starts off. Everything else —
// custom sources (including a same-URL custom entry, which suppresses
// the default copy), other subscriptions, live sources, settings,
// favorites — is left exactly as the user had it. An install whose
// owner deliberately removed the default VOD entries gets nothing
// re-added.
func migrateVODSeeds(cfg *Config) {
	found := false
	anyEnabled := false
	insertAt := -1
	prevEnabled := map[string]bool{}
	kept := make([]Source, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if src.Kind == "vod" && src.SubID == "default-vod" && legacyVODSeedURLs[NormalizeSourceURL(src.URL)] {
			if !found {
				insertAt = len(kept)
			}
			found = true
			if src.Enabled {
				anyEnabled = true
			}
			prevEnabled[NormalizeSourceURL(src.URL)] = src.Enabled
			continue
		}
		kept = append(kept, src)
	}
	if found {
		existing := map[string]bool{}
		for _, src := range kept {
			if src.Kind == "vod" {
				existing[NormalizeSourceURL(src.URL)] = true
			}
		}
		fresh := make([]Source, 0, 8)
		for _, ns := range seedVODSources() {
			n := NormalizeSourceURL(ns.URL)
			if existing[n] {
				continue
			}
			if en, ok := prevEnabled[n]; ok {
				ns.Enabled = en
			} else {
				ns.Enabled = anyEnabled
			}
			fresh = append(fresh, ns)
		}
		out := make([]Source, 0, len(kept)+len(fresh))
		out = append(out, kept[:insertAt]...)
		out = append(out, fresh...)
		out = append(out, kept[insertAt:]...)
		cfg.Sources = out
	} else {
		cfg.Sources = kept
	}
	cfg.SeedVersion = 3
}

// previousVODSeedURLs are the default VOD entries published before
// 2026-12-25 （无尽/非凡/百度云/红牛/量子/360资源/爱奇艺采集/魔都，
// plus the older cxkjg seed), matched during the v5 migration.
var previousVODSeedURLs = map[string]bool{
	NormalizeSourceURL("http://api.wujinapi.com/api.php/provide/vod"):    true,
	NormalizeSourceURL("http://api.ffzyapi.com/api.php/provide/vod"):     true,
	NormalizeSourceURL("https://api.apibdzy.com/api.php/provide/vod/"):   true,
	NormalizeSourceURL("https://www.hongniuzy2.com/api.php/provide/vod"): true,
	NormalizeSourceURL("https://cj.lziapi.com/api.php/provide/vod/"):     true,
	NormalizeSourceURL("https://ys.cxkjg.cn/api/provide/vod"):            true,
	NormalizeSourceURL("https://360zy.com/api.php/provide/vod/"):         true,
	NormalizeSourceURL("https://iqiyizyapi.com/api.php/provide/vod/"):    true,
	NormalizeSourceURL("https://caiji.moduapi.cc/api.php/provide/vod/"):  true,
}

// migrateVODSeedsV5 swaps the pre-2026-12-25 default VOD entries for
// the current seedVODSources in place, carrying on/off state per URL;
// newcomers follow the group. Custom sources and other subscriptions
// are untouched, and a config with no old default entries (owner
// removed them) gets nothing re-added.
func migrateVODSeedsV5(cfg *Config) {
	found := false
	anyEnabled := false
	insertAt := -1
	prevEnabled := map[string]bool{}
	kept := make([]Source, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if src.Kind == "vod" && src.SubID == "default-vod" && previousVODSeedURLs[NormalizeSourceURL(src.URL)] {
			if !found {
				insertAt = len(kept)
			}
			found = true
			if src.Enabled {
				anyEnabled = true
			}
			prevEnabled[NormalizeSourceURL(src.URL)] = src.Enabled
			continue
		}
		kept = append(kept, src)
	}
	if found {
		existing := map[string]bool{}
		for _, src := range kept {
			if src.Kind == "vod" {
				existing[NormalizeSourceURL(src.URL)] = true
			}
		}
		fresh := make([]Source, 0, 8)
		for _, ns := range seedVODSources() {
			n := NormalizeSourceURL(ns.URL)
			if existing[n] {
				continue
			}
			if en, ok := prevEnabled[n]; ok {
				ns.Enabled = en
			} else {
				ns.Enabled = anyEnabled
			}
			fresh = append(fresh, ns)
		}
		out := make([]Source, 0, len(kept)+len(fresh))
		out = append(out, kept[:insertAt]...)
		out = append(out, fresh...)
		out = append(out, kept[insertAt:]...)
		cfg.Sources = out
	} else {
		cfg.Sources = kept
	}
	cfg.SeedVersion = 5
}

func defaultSubscriptions() []Subscription {
	return []Subscription{
		{ID: "default-vod", Name: "官方默认订阅（点播）", URL: DefaultVODSubscriptionURL, Kind: "vod", IsDefault: true},
	}
}

func seededConfig() *Config {
	cfg := &Config{
		SeedVersion:   currentSeedVersion,
		Subscriptions: defaultSubscriptions(),
		Sources:       seedVODSources(),
		Settings:      defaultSettings(),
		Favorites:     []FavItem{},
	}
	return cfg
}

// normalizeLists guarantees the config's list fields are never nil.
// A config file can carry JSON nulls (or omit the fields entirely);
// a nil slice marshals straight back to null, and the frontend reads
// .length on these lists — an empty favorites list served as null is
// exactly what crashed the 收藏 page ("Cannot read properties of
// null"). Called on load so the in-memory state, and therefore every
// later save and API response, is clean.
func (c *Config) normalizeLists() {
	if c.Subscriptions == nil {
		c.Subscriptions = []Subscription{}
	}
	if c.Sources == nil {
		c.Sources = []Source{}
	}
	if c.Favorites == nil {
		c.Favorites = []FavItem{}
	}
}

// Store owns the config file. All access is mutex-guarded; mutations are
// persisted immediately.
type Store struct {
	mu   sync.Mutex
	dir  string // config dir (holds config.json)
	path string
	cfg  *Config

	// 观看历史 (v1.0.6): kept in its own file (history.json) in its
	// own directory — the config dir by default, or a folder the user
	// picked in Settings. Guarded by histMu, persisted on change.
	histMu  sync.Mutex
	hist    []HistoryEntry
	histDir string
}

// ConfigDir returns the config directory: %APPDATA%/MeowWatch on
// Windows (os.UserConfigDir based). Before v1.0.6 the folder was
// named LiteV (the internal codename); OpenStore moves a legacy
// folder over on first run. Until that move happens — or if it
// fails — the legacy folder still holds the live config, and this
// reports it, so every caller agrees with the store about where
// things live.
func ConfigDir() (string, error) {
	// Android (and tests) inject the app-private files dir here;
	// os.UserConfigDir has no meaning inside the app sandbox.
	if dir := os.Getenv("LITV_CONFIG_DIR"); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	newDir := filepath.Join(base, "MeowWatch")
	if _, err := os.Stat(filepath.Join(newDir, "config.json")); err == nil {
		return newDir, nil
	}
	legacy := filepath.Join(base, "LiteV")
	if _, err := os.Stat(filepath.Join(legacy, "config.json")); err == nil {
		return legacy, nil
	}
	return newDir, nil
}

// migrateLegacyConfigDir moves %APPDATA%/LiteV to %APPDATA%/MeowWatch
// (v1.0.6 rename: Si wants clear distance from the LiteV codename).
// Rename first; if that fails, copy file-by-file without overwriting
// anything already at the target, verify the config landed, then
// remove the legacy folder. Any failure leaves the legacy folder
// untouched and ConfigDir keeps reporting it — the move is retried
// next launch and data is never stranded.
func migrateLegacyConfigDir() {
	if os.Getenv("LITV_CONFIG_DIR") != "" {
		return // injected dir (Android): no legacy Windows folder
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return
	}
	newDir := filepath.Join(base, "MeowWatch")
	if _, err := os.Stat(filepath.Join(newDir, "config.json")); err == nil {
		return // already on the new name
	}
	legacy := filepath.Join(base, "LiteV")
	if _, err := os.Stat(filepath.Join(legacy, "config.json")); err != nil {
		return // nothing to move
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return
	}
	if _, err := os.Stat(newDir); os.IsNotExist(err) {
		if err := os.Rename(legacy, newDir); err == nil {
			return
		}
	}
	// Copy-merge fallback (target exists, or rename refused).
	if err := copyDirMerge(legacy, newDir); err != nil {
		return
	}
	if _, err := os.Stat(filepath.Join(newDir, "config.json")); err != nil {
		return
	}
	_ = os.RemoveAll(legacy)
}

// copyDirMerge copies every regular file from src into dst, skipping
// files that already exist at the destination.
func copyDirMerge(src, dst string) error {
	return filepath.Walk(src, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if info.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		if _, err := os.Stat(target); err == nil {
			return nil // never overwrite
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, in)
		_ = out.Close()
		return err
	})
}

// OpenStore loads the config, seeding a fresh one on first run.
func OpenStore() (*Store, error) {
	migrateLegacyConfigDir()
	dir, err := ConfigDir()
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	s := &Store{dir: dir, path: filepath.Join(dir, "config.json")}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			s.cfg = seededConfig()
			if err := s.saveLocked(); err != nil {
				return nil, err
			}
			s.initHistory()
			return s, nil
		}
		return nil, err
	}
	cfg, derr := decodeConfigTolerant(data)
	if derr != nil {
		// Not even a JSON object: keep a backup and start fresh
		// rather than crash. (A merely damaged FIELD no longer lands
		// here — see decodeConfigTolerant.)
		_ = os.WriteFile(s.path+".bad", data, 0o644)
		s.cfg = seededConfig()
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
		s.initHistory()
		return s, nil
	}
	dirty := prepareConfig(cfg, data)
	s.cfg = cfg
	// 首页自定义图片功能已下线（2026-12-08，Si 定：没啥用）：老版本
	// 留下的图片目录（及导入中转残留）升级后顺手清掉，不留残留。
	// 配置里的 homePics 键解码时已被忽略、homeShow=custom 在
	// prepareConfig 里归一化为 hot，下一次保存时一并消失。
	removeStaleHomePicsDirs(dir)
	if dirty {
		if err := s.saveLocked(); err != nil {
			return nil, err
		}
	}
	s.initHistory()
	return s, nil
}

// decodeConfigTolerant decodes config.json field by field (v1.0.6).
// The old all-or-nothing Unmarshal meant one field with a wrong type
// (a hand-edited playRate: "fast", a half-written file) condemned the
// WHOLE config — sources, favorites and settings were silently reset
// to factory. Now each top-level field, each settings field and each
// list element is decoded on its own: a bad one is dropped, everything
// else survives. Only input that is not a JSON object at all is an
// error, and OpenStore keeps its old backup-and-reseed path for that.
func decodeConfigTolerant(data []byte) (*Config, error) {
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return nil, err
	}
	cfg := &Config{Settings: defaultSettings()}
	if raw, ok := top["seedVersion"]; ok {
		_ = json.Unmarshal(raw, &cfg.SeedVersion)
	}
	if raw, ok := top["subscriptions"]; ok {
		cfg.Subscriptions = decodeListTolerant[Subscription](raw)
	}
	if raw, ok := top["sources"]; ok {
		cfg.Sources = decodeListTolerant[Source](raw)
	}
	if raw, ok := top["favorites"]; ok {
		cfg.Favorites = decodeListTolerant[FavItem](raw)
	}
	if raw, ok := top["settings"]; ok {
		cfg.Settings = decodeSettingsTolerant(raw)
		// homeShow is special: prepareConfig migrates the legacy
		// doubanHot bool into it, and "" is its "not migrated yet"
		// signal — the defaults' "hot" must not masquerade as a
		// migrated value, or a doubanHot:false file would wrongly
		// stay on the showcase. Restore the signal when the key is
		// genuinely absent.
		var sfields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &sfields); err == nil {
			if _, present := sfields["homeShow"]; !present {
				cfg.Settings.HomeShow = ""
			}
		}
	}
	return cfg, nil
}

// decodeListTolerant decodes a JSON array element by element, keeping
// the elements that decode and dropping the ones that don't.
func decodeListTolerant[T any](raw json.RawMessage) []T {
	var raws []json.RawMessage
	if err := json.Unmarshal(raw, &raws); err != nil {
		return nil
	}
	out := make([]T, 0, len(raws))
	for _, r := range raws {
		var v T
		if err := json.Unmarshal(r, &v); err == nil {
			out = append(out, v)
		}
	}
	return out
}

// decodeSettingsTolerant decodes the settings object field by field
// over the defaults, so one mistyped value falls back to its default
// instead of taking the whole settings block (or config) with it.
func decodeSettingsTolerant(raw json.RawMessage) Settings {
	st := defaultSettings()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return st
	}
	get := func(key string, dst any) {
		if r, ok := fields[key]; ok {
			_ = json.Unmarshal(r, dst)
		}
	}
	get("themeColor", &st.ThemeColor)
	get("customColor", &st.CustomColor)
	get("dark", &st.Dark)
	get("playRate", &st.PlayRate)
	get("autoNext", &st.AutoNext)
	get("skipIntro", &st.SkipIntro)
	get("homeView", &st.HomeView)
	get("homeShow", &st.HomeShow)
	get("careMode", &st.CareMode)
	get("careLevel", &st.CareLevel)
	get("ambientGlow", &st.AmbientGlow)
	get("devMode", &st.DevMode)
	get("stealthMode", &st.StealthMode)
	get("autoUpdate", &st.AutoUpdate)
	get("historyDir", &st.HistoryDir)
	return st
}

// removeStaleHomePicsDirs deletes the leftover picture directories
// of the removed custom-home-pictures feature (best effort): the
// pictures themselves plus the import staging/parking dirs.
func removeStaleHomePicsDirs(dir string) {
	for _, name := range []string{"homepics", "homepics.importing", "homepics.before-import"} {
		_ = os.RemoveAll(filepath.Join(dir, name))
	}
}

// prepareConfig runs the in-memory half of the startup load pipeline
// on a freshly decoded config: list normalization, settings
// normalization, the round-11 homeShow migration (doubanHot bool →
// two-way) and the seed migrations in version order. raw is the
// file the config was decoded from — the homeShow migration probes it
// for the legacy key, because "absent" and "false" must not be
// confused (absent = the old default, which was ON). It reports
// whether anything had to change, i.e. whether the result is worth
// persisting. OpenStore runs it on the config file at startup;
// ImportBackup (backup.go) runs the very same function on an imported
// backup, so a backup lands exactly as if the app had started up with
// that config in place.
func prepareConfig(cfg *Config, raw []byte) bool {
	cfg.normalizeLists()
	cfg.Settings.CareLevel = normalizeCareLevel(cfg.Settings.CareLevel)
	var legacy struct {
		Settings struct {
			DoubanHot   *bool  `json:"doubanHot"`
			HomeShow    string `json:"homeShow"`
			AmbientGlow *bool  `json:"ambientGlow"`
			AutoUpdate  *bool  `json:"autoUpdate"`
		} `json:"settings"`
	}
	_ = json.Unmarshal(raw, &legacy)
	changed := false
	// Round 22: ambientGlow defaults ON, but a stored bool cannot tell
	// "never set" from "explicitly off" — probe the raw key like the
	// homeShow migration does. Absent = pre-round-22 config = ON.
	if legacy.Settings.AmbientGlow == nil {
		cfg.Settings.AmbientGlow = true
		changed = true
	}
	// Round 27: autoUpdate defaults ON, same absent-key probe as
	// ambientGlow — an old config that never heard of the switch means
	// "user never turned it off", not "off".
	if legacy.Settings.AutoUpdate == nil {
		cfg.Settings.AutoUpdate = true
		changed = true
	}
	// Round 26: same invariant as UpdateSettings, for configs that
	// arrive via disk or import — devMode off + stealthMode on is not
	// a state the app may sit in (the boss key would be armed with no
	// panel left to turn it off from).
	if !cfg.Settings.DevMode && cfg.Settings.StealthMode {
		cfg.Settings.StealthMode = false
		changed = true
	}
	switch legacy.Settings.HomeShow {
	case "hot", "none":
		// Already migrated; keep as stored.
	default:
		migrateHomeShow(cfg, legacy.Settings.DoubanHot)
		changed = true // persist the derived value (and drop the old key)
	}
	if cfg.SeedVersion < currentSeedVersion {
		// Older config: run the seed migrations in version order (the
		// original version is captured first — each migration stamps
		// its own target version).
		v := cfg.SeedVersion
		if v < 3 {
			migrateVODSeeds(cfg)
		}
		if v < 4 {
			migrateStripLive(cfg)
		}
		if v < 5 {
			migrateVODSeedsV5(cfg)
		}
		cfg.SeedVersion = currentSeedVersion
		changed = true
	}
	return changed
}

func (s *Store) saveLocked() error {
	data, err := json.MarshalIndent(s.cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}

// Snapshot returns a copy of the current config (safe for JSON encoding).
// The list copies are always non-nil — an empty list must serialize
// as [], never null (see normalizeLists).
func (s *Store) Snapshot() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := *s.cfg
	out.Subscriptions = cloneSlice(s.cfg.Subscriptions)
	out.Sources = cloneSlice(s.cfg.Sources)
	out.Favorites = cloneSlice(s.cfg.Favorites)
	return out
}

func cloneSlice[T any](in []T) []T {
	out := make([]T, len(in))
	copy(out, in)
	return out
}

func (s *Store) mutate(fn func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(s.cfg)
	return s.saveLocked()
}

func newID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// NormalizeSourceURL canonicalizes a source/subscription URL for identity
// comparisons (identity = URL, per design).
func NormalizeSourceURL(u string) string {
	u = strings.TrimSpace(u)
	if pu, err := url.Parse(u); err == nil && pu.Host != "" {
		pu.Scheme = strings.ToLower(pu.Scheme)
		pu.Host = strings.ToLower(pu.Host)
		u = pu.String()
	}
	return strings.TrimSuffix(u, "/")
}

// EnabledVODSources returns enabled VOD sources in config order.
func (s *Store) EnabledVODSources() []Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Source
	for _, src := range s.cfg.Sources {
		if src.Kind == "vod" && src.Enabled {
			out = append(out, src)
		}
	}
	return out
}

// FindSource looks up any source by URL.
func (s *Store) FindSource(rawURL string) (Source, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := NormalizeSourceURL(rawURL)
	for _, src := range s.cfg.Sources {
		if NormalizeSourceURL(src.URL) == n {
			return src, true
		}
	}
	return Source{}, false
}

// MarkStatus records the last observed availability of a source.
func (s *Store) MarkStatus(rawURL string, ok bool, now int64) {
	_ = s.mutate(func(cfg *Config) {
		n := NormalizeSourceURL(rawURL)
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) == n {
				if ok {
					cfg.Sources[i].Status = "ok"
				} else {
					cfg.Sources[i].Status = "fail"
				}
				cfg.Sources[i].CheckedAt = now
			}
		}
	})
}

// --- subscription / source management -------------------------------------

// AddSubscriptionSources registers a subscription and replaces its sources.
// Enabled state is preserved per URL for sources that already existed.
func (s *Store) AddSubscription(sub Subscription, sources []Source) error {
	return s.mutate(func(cfg *Config) {
		prevEnabled := map[string]bool{}
		for _, src := range cfg.Sources {
			prevEnabled[NormalizeSourceURL(src.URL)] = src.Enabled
		}
		// Drop the subscription's old sources.
		kept := cfg.Sources[:0]
		for _, src := range cfg.Sources {
			if src.SubID != sub.ID {
				kept = append(kept, src)
			}
		}
		cfg.Sources = kept
		for _, src := range sources {
			src.SubID = sub.ID
			src.Custom = false
			if en, ok := prevEnabled[NormalizeSourceURL(src.URL)]; ok {
				src.Enabled = en
			}
			cfg.Sources = append(cfg.Sources, src)
		}
		found := false
		for i := range cfg.Subscriptions {
			if cfg.Subscriptions[i].ID == sub.ID {
				cfg.Subscriptions[i] = sub
				found = true
			}
		}
		if !found {
			cfg.Subscriptions = append(cfg.Subscriptions, sub)
		}
	})
}

// RemoveSubscription deletes a subscription and the sources that came from it.
func (s *Store) RemoveSubscription(id string) error {
	return s.mutate(func(cfg *Config) {
		subs := cfg.Subscriptions[:0]
		for _, sub := range cfg.Subscriptions {
			if sub.ID != id {
				subs = append(subs, sub)
			}
		}
		cfg.Subscriptions = subs
		srcs := cfg.Sources[:0]
		for _, src := range cfg.Sources {
			if src.SubID != id {
				srcs = append(srcs, src)
			}
		}
		cfg.Sources = srcs
	})
}

// SetSourceEnabled toggles one source by URL.
func (s *Store) SetSourceEnabled(rawURL string, enabled bool) error {
	return s.mutate(func(cfg *Config) {
		n := NormalizeSourceURL(rawURL)
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) == n {
				cfg.Sources[i].Enabled = enabled
			}
		}
	})
}

// AddCustomSourceChecked adds a user-defined source, rejecting duplicates.
func (s *Store) AddCustomSourceChecked(name, rawURL, kind string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := NormalizeSourceURL(rawURL)
	for _, src := range s.cfg.Sources {
		if NormalizeSourceURL(src.URL) == n && src.Kind == kind {
			return fmt.Errorf("这个源已经在列表里啦")
		}
	}
	s.cfg.Sources = append(s.cfg.Sources, Source{
		Name: name, URL: strings.TrimSpace(rawURL), Kind: kind,
		Enabled: true, Custom: true,
	})
	return s.saveLocked()
}

// RemoveCustomSource deletes a custom source by URL.
func (s *Store) RemoveCustomSource(rawURL string) error {
	return s.mutate(func(cfg *Config) {
		n := NormalizeSourceURL(rawURL)
		srcs := cfg.Sources[:0]
		for _, src := range cfg.Sources {
			if !(src.Custom && NormalizeSourceURL(src.URL) == n) {
				srcs = append(srcs, src)
			}
		}
		cfg.Sources = srcs
	})
}

// RestoreDefault re-adds the built-in default subscriptions and any of their
// snapshot sources that are missing, and re-enables the default entries.
// It never touches the user's own subscriptions or custom sources.
func (s *Store) RestoreDefault() error {
	return s.mutate(func(cfg *Config) {
		for _, def := range defaultSubscriptions() {
			found := false
			for i := range cfg.Subscriptions {
				if cfg.Subscriptions[i].ID == def.ID {
					cfg.Subscriptions[i] = def
					found = true
				}
			}
			if !found {
				cfg.Subscriptions = append(cfg.Subscriptions, def)
			}
		}
		snapshot := seedVODSources()
		for _, snap := range snapshot {
			n := NormalizeSourceURL(snap.URL)
			exists := false
			for i := range cfg.Sources {
				if NormalizeSourceURL(cfg.Sources[i].URL) == n && cfg.Sources[i].Kind == snap.Kind {
					cfg.Sources[i].Enabled = true
					cfg.Sources[i].SubID = snap.SubID
					exists = true
				}
			}
			if !exists {
				cfg.Sources = append(cfg.Sources, snap)
			}
		}
	})
}

// ResetAllSources clears EVERY subscription and source back to a completely
// empty state (design doc: reset does NOT auto-restore the default — the
// user brings it back with RestoreDefault if they want it).
func (s *Store) ResetAllSources() error {
	return s.mutate(func(cfg *Config) {
		cfg.Subscriptions = []Subscription{}
		cfg.Sources = []Source{}
	})
}

// DefaultState reports whether the default subscriptions are present and
// their sources enabled (drives the restore button's enabled state).
func (s *Store) DefaultState() (present bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := map[string]bool{}
	for _, sub := range s.cfg.Subscriptions {
		if sub.IsDefault {
			ids[sub.ID] = true
		}
	}
	for _, def := range defaultSubscriptions() {
		if !ids[def.ID] {
			return false
		}
	}
	return true
}

// HasAnySources reports whether there is anything to clear (drives the
// reset button's enabled state).
func (s *Store) HasAnySources() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cfg.Subscriptions) > 0 || len(s.cfg.Sources) > 0
}

// UpdateSettings replaces the settings block.
func (s *Store) UpdateSettings(st Settings) error {
	st.CareLevel = normalizeCareLevel(st.CareLevel)
	st.HomeShow = normalizeHomeShow(st.HomeShow)
	// Round 26: 摸鱼模式是开发模式的子功能——开发模式关着时摸鱼必须
	// 跟着关，任何客户端送来的组合都不能例外（关闭开发模式就靠这一条
	// 把老板键和画中画按钮的总闸落下）。
	if !st.DevMode {
		st.StealthMode = false
	}
	return s.mutate(func(cfg *Config) {
		cfg.Settings = st
	})
}

// ToggleFavorite adds or removes a favorite; returns true if now favorited.
func (s *Store) ToggleFavorite(item FavItem) (bool, error) {
	added := false
	err := s.mutate(func(cfg *Config) {
		for i, f := range cfg.Favorites {
			if f.SourceURL == item.SourceURL && f.VodID == item.VodID {
				cfg.Favorites = append(cfg.Favorites[:i], cfg.Favorites[i+1:]...)
				return
			}
		}
		cfg.Favorites = append([]FavItem{item}, cfg.Favorites...)
		added = true
	})
	return added, err
}
