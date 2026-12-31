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
	"time"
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
	// Health record (v1.1): accumulated success/failure counts and an
	// EMA of observed latency in ms (0 = never measured). Fed by real
	// traffic (MarkStatus / MarkHealth), persisted with the source,
	// carried across subscription refreshes, and used only for
	// ordering (see health.go) — never to auto-disable a source.
	OKCount   int   `json:"okCount,omitempty"`
	FailCount int   `json:"failCount,omitempty"`
	LatencyMs int64 `json:"latencyMs,omitempty"`
	// IsDefault/DefaultIndex are display annotations computed on
	// copies handed to the API (Snapshot / EnabledVODSources), never
	// persisted: a source whose decrypted address matches a built-in
	// seed is shown as 默认源N instead of its real name, even when it
	// is a leftover duplicate added by hand during testing.
	IsDefault    bool `json:"isDefault,omitempty"`
	DefaultIndex int  `json:"defaultIndex,omitempty"`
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
	// DefaultSubRefreshedAt is the unix time the default subscription
	// last refreshed SUCCESSFULLY (manual or the silent startup
	// refresh in server.go). It throttles the startup refresh to once
	// per 24h; a failed attempt does not stamp it, so the next launch
	// retries. 0 (every pre-v1.1 config) means "due at next startup".
	// A fresh install stamps it at seed time: the built-in snapshot
	// is the as-shipped subscription, so there is nothing to fetch
	// for the first day.
	DefaultSubRefreshedAt int64 `json:"defaultSubRefreshedAt,omitempty"`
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
//
// Addresses are compiled in encrypted (v1.1, see sourcecrypt.go) and
// decrypted here; names stay readable. To change the list: encrypt
// the new addresses with encryptSourceAddr (the env-gated generator
// test in sourcecrypt_test.go prints them), paste the mw1: strings,
// and regenerate vod.json in the same change so seed and published
// subscription never drift apart. Source names/order must not change
// without Scott's domestic-network test.
func seedVODSources() []Source {
	raw := []Source{
		{Name: "光速", URL: "mw1:8uk3ZSFllYk1hguj8bXioLeSAzOHGfxMgUbUhJEzeeW53zBORkopG1ItiLYuneinK-HRCiX-85rBL1xy-pPtm51vdcw2-WQlp0wc"},
		{Name: "非凡", URL: "mw1:OIaId0SCA5_qQc2ewLYlX0RsJy6qnwmETWk13YsOG4rg5GrvkVk4PETleAIw-7hEfh4xHd_UHzn6GyDyjWY9-7QbU_jC3w"},
		{Name: "豪华", URL: "mw1:efGrx1UgMnNt9PgAFVPW_mqGSDbNq2gTzr5-UUl8ox1Lk1D6OpQDrJ0qnKrRcvMF-_hwYXMtYPQdId4Do3tU1D5AHpY"},
		{Name: "虎牙", URL: "mw1:vLsv67K8Ey0EcX7WJmhnC0FP-xteJvjmCQsC2u8K7Gp5uYhMDhB_yYW9V5UCfhZmPyqMJQfL4A58dhxAfsm9GHzaqTLZ0eZZ"},
		{Name: "U酷", URL: "mw1:TZ7pSHRffn9FGweSEJkguJIQawbdLNkMQbB2_PhYRg_0pTI0PWfDXFAYSmBZ9Q4nTKnCBTgkUFzgUWWQVFLMF-vKhsY0syVq8A"},
		{Name: "360资源", URL: "mw1:HT4PwmE_QwAJVNaBrq5oDEzlUpi6PfmBOSjToRiTFVn3fp-I2Xu4ez8re50ewx-h5mzYKsK1xpYnXyXLT7ek6kfA"},
		{Name: "爱奇艺采集", URL: "mw1:jVb4anzKkQ1x9cJUniHfr8_bj5hX8k2qOIfGA4xz3X7jUk9HY_Z357E0CtejNIBZt-2V2CIp5kSGVdMVzKnqpfqK9Th6c5U"},
		{Name: "魔都", URL: "mw1:QuSTIcseYJ29Dhwp5D8zAtzXubbzumfWZaR7Ef9hhpryPhTd6eamA05FUfV2Kw8WLxuwCWNzWo75k6Xj9eIepQUBuABGUdyntg"},
	}
	for i := range raw {
		raw[i].URL = mustDecryptSeed(raw[i].URL)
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
// (normalized-URL identity). Stored encrypted like the seeds
// (v1.1) — several of these addresses are still live sources, so
// leaving them plaintext would defeat the seed encryption.
var legacyVODSeedEnc = []string{
	"mw1:oEqqUWe3xQtzrsPwakP9u2W7qbQgou6EFz8zAmshpVZkCusUy5fbI2Wg68LeGyMk3Nx3m5LN0eHZ0EOnrACzDwU20VE2kJE",
	"mw1:88ZLMFSb46Jt8QBL0ZV4UU4vdDaTj1ujCHc7UQVRIXFt3-mYa8_unKtvxStw71EFZZFQzn5J1jsWgzoZ9_2blRkSFanhBw",
	"mw1:9RffcSx_tu-evCEwrzSEL9Q5kmqVFsZqEzbYAvlFY_2NsR0wfX9se1qcRlXybCYaadmmOe-EXAoKb5aU-_0qd_aw_XbQXQ",
	"mw1:leVBT6d4bH6ce5BvxfVWzoNSgUciIXTST4xKoQL2OZ9ltwXIyYOAqyLReCFiSYsrAwVe16JOgnTm236UxGg5n6Zdj8fU5s2ruVfR",
	"mw1:Okah9sABvSYAG9Ne8rwrA8n6LY0gZuP1cMbHZ4iklzsT9FXgu89KfRfIANBB03mYD-10s99UyWkb0hJ0NR7m9sHKvIwcRVJC",
	"mw1:T6bqjcb_IzQUAQJaWNuJTs5LDgYVL6DoAXRRm9o5D0oR6nTDYASk8w7Ab0h3vGrsD8RzjskxhJ2kFlw2Qy6bOCviyY4r",
	"mw1:IHcQTEbc3b3qb5RmnH-FUUoxRLZwxcIIlyFocTntoDj7pJiZIXfurk-X0W_U6JiMNsXE4Sculk0QD9xTNMiNP95I8gXhaq0SDV8",
	"mw1:4RV7WImRO3qIKGkPbXkxRRML5wjk-wLdiAR3BrF1gNQBgu08-7fS4jMBIwW0cbhecq6bFoqZYlT_FZwrPp6P",
	"mw1:xzlHH1TprYBktP_SVvBOVByVxB1lv11Epv5p2rvWHdSVdtUyH_pzfLRQxy4EXScf5UrcXm0dhI1veXa0Is012xf0",
	"mw1:maabE2KRnRCgVj8ysft2AxfGfxhJmJX7pvixpYIVrwKHFRh5k913ACIVNAD2BGAbCUe4nguw2MUuKzDBt-nOVq6VaKhn7dc",
}

var legacyVODSeedURLs = sync.OnceValue(func() map[string]bool {
	return decryptSeedURLSet(legacyVODSeedEnc)
})

// decryptSeedURLSet decrypts a compiled-in address list into a
// normalized-URL identity set for migration matching.
func decryptSeedURLSet(enc []string) map[string]bool {
	out := make(map[string]bool, len(enc))
	for _, e := range enc {
		if u := mustDecryptSeed(e); u != "" {
			out[NormalizeSourceURL(u)] = true
		}
	}
	return out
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
		if src.Kind == "vod" && src.SubID == "default-vod" && legacyVODSeedURLs()[NormalizeSourceURL(src.URL)] {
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
// Encrypted like the seeds (v1.1) — four of them are still current.
var previousVODSeedEnc = []string{
	"mw1:2Qjh9RRQWAvLFsfoVCbRuhyVcV54Ort_QyJOqQGo66efWPKlncWn1MNOZ5YjYyQEF5eNreT55GdVmOb0suv1pVKZyxzVrwA",
	"mw1:9exC264R3l91A7sBVJhweDnh3b1aeKvKkxL4wNiy9gFEzS-1aHZBYagJUZ7o-X69GBChfo4aw0UIGAztyLYirhJ-XBD7Zg",
	"mw1:UdSgkXlz1Rcs8Mz4rp_HyIZdeOTmo6MMyT9LNbsL5nD7VU7zXz-GKh6s-QZ33fPV0rT9CvNj5giA-8e0vRUpb7tYANDDqa7i",
	"mw1:Jy1otIEXXdGEgPiUyTWgPNAvMibdgqiTIPrEL_abwd-ez0JO27hpoKud7aJEBbiPUdrVwhUwih8zFmhEdCH6MW5UE08CnoPJB6s",
	"mw1:7Su_JFDgqus-OUne3EKquk77U_SjJHe3FSZ9pRLfvC-lIembHkYEEtR63bxvHg4fsoKaOqsf4-McmYhBKs4Kqk2W125bew",
	"mw1:YFNlNpMlQvjWNKH280EJ1r_EtQmoz5MZqhCXJE6PY6sIfQWB6mkn3rhWsXATaMvBD3XZb4eC8hUAGLc3jVm_",
	"mw1:L5cDpP1UkqfcTQxNHKyTJIbvs8eTEAHCLplPjpt3kKEsR4xqUurm0Tux_yS9W1T2lpRc0VvIRPHubdI567VC8u5t",
	"mw1:5cA9B69CT_gtZMjF8znjVd4N2kDi8_MiHrr7TIx1CkKW8PQEEi4HQV7c7tvjWLubF2wfHpnEx-XKHdGx5WEgJJCeCC5_1KM",
	"mw1:Q9SPTLDuGocO_smnFz5ZkyL4KLAJVnyA5wkqn5bsTTQDwOPoMwEHSXhlw1aqFw6tlMSbH1zlkL4zxV2zWG6k_mp24TAh7sB0uw",
}

var previousVODSeedURLs = sync.OnceValue(func() map[string]bool {
	return decryptSeedURLSet(previousVODSeedEnc)
})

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
		if src.Kind == "vod" && src.SubID == "default-vod" && previousVODSeedURLs()[NormalizeSourceURL(src.URL)] {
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
		SeedVersion:           currentSeedVersion,
		Subscriptions:         defaultSubscriptions(),
		Sources:               seedVODSources(),
		Settings:              defaultSettings(),
		Favorites:             []FavItem{},
		DefaultSubRefreshedAt: time.Now().Unix(),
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

	// Health-mark write coalescing (see MarkHealth): a burst of
	// marks (one search = one mark per source, one detail = one
	// probe per line) must not rewrite config.json per mark. The
	// first mark of a burst saves immediately; further marks inside
	// healthSaveDelay only arm one trailing save. Guarded by mu.
	healthSaveTimer   *time.Timer
	lastHealthSaveAt  time.Time
	healthSavePending bool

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
	if raw, ok := top["defaultSubRefreshedAt"]; ok {
		_ = json.Unmarshal(raw, &cfg.DefaultSubRefreshedAt)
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
	// v1.1 source-address encryption: config.json stores source
	// addresses (and favorites' source addresses — the same strings)
	// as mw1: ciphertext; memory and the local API stay plaintext.
	// Decrypt on the way in. A plaintext address means a pre-v1.1
	// config (or an old backup being imported): it loads as-is and
	// flags the config changed so OpenStore re-saves it encrypted —
	// that re-save IS the migration. A ciphertext that fails to
	// authenticate is kept byte-for-byte: the source stays listed
	// (broken, removable, refreshable) instead of silently vanishing,
	// and encryptSourceAddr passes it through on save so it is never
	// double-encrypted.
	encChanged := false
	// decryptField unwraps one mw1: field in place. Plaintext flags
	// the config changed so the re-save encrypts it (the migration);
	// ciphertext that fails to authenticate is left byte-for-byte
	// (display layers mask it — see displaySourceName / Snapshot).
	decryptField := func(dst *string) {
		u := *dst
		if u == "" {
			return
		}
		if !isEncryptedSourceAddr(u) {
			encChanged = true
			return
		}
		if plain, err := decryptSourceAddr(u); err == nil {
			*dst = plain
		}
	}
	for i := range cfg.Sources {
		decryptField(&cfg.Sources[i].URL)
		// Source NAMES are encrypted on disk too: a plaintext name
		// list next to encrypted addresses still gives the default
		// set away at a glance.
		decryptField(&cfg.Sources[i].Name)
	}
	for i := range cfg.Favorites {
		decryptField(&cfg.Favorites[i].SourceURL)
		decryptField(&cfg.Favorites[i].Source)
	}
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
	changed := encChanged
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

// diskForm returns a copy of cfg with source addresses encrypted —
// the shape config.json (and, ideally, an exported backup) takes on
// disk. The live config is never mutated. Favorites carry the same
// source address, so they are encrypted too; subscription URLs are
// not play addresses and stay readable. Source names and favorites'
// stored source names are encrypted as well — otherwise the name
// list alone identifies the default set. prepareConfig decrypts all
// four fields on the way back in; a value that failed to decrypt
// passes through encryptSourceAddr unchanged, never double-encrypted.
func diskForm(cfg *Config) Config {
	disk := *cfg
	disk.Sources = cloneSlice(cfg.Sources)
	for i := range disk.Sources {
		disk.Sources[i].URL = encryptSourceAddr(disk.Sources[i].URL)
		disk.Sources[i].Name = encryptSourceAddr(disk.Sources[i].Name)
		disk.Sources[i].IsDefault = false
		disk.Sources[i].DefaultIndex = 0
	}
	disk.Favorites = cloneSlice(cfg.Favorites)
	for i := range disk.Favorites {
		disk.Favorites[i].SourceURL = encryptSourceAddr(disk.Favorites[i].SourceURL)
		disk.Favorites[i].Source = encryptSourceAddr(disk.Favorites[i].Source)
	}
	return disk
}

// EncryptedSnapshot is Snapshot in on-disk (encrypted-address) form,
// for callers that persist the config outside saveLocked — backup
// export in backup.go should use this instead of Snapshot so an
// exported backup does not carry plaintext source addresses.
// Importing such a backup already works: prepareConfig decrypts.
func (s *Store) EncryptedSnapshot() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return diskForm(s.cfg)
}

func (s *Store) saveLocked() error {
	// v1.1: source addresses are encrypted in config.json only. The
	// in-memory config (and therefore Snapshot / the local API) stays
	// plaintext; encryption happens on this throwaway copy.
	disk := diskForm(s.cfg)
	data, err := json.MarshalIndent(&disk, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	// Whatever health marks were waiting are in this write.
	s.healthSavePending = false
	return nil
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
	annotateDefaultSources(out.Sources)
	for i := range out.Sources {
		if isEncryptedSourceAddr(out.Sources[i].Name) {
			// Name ciphertext that failed to decrypt on load: keep
			// it on disk, never show mw1:… in the UI.
			out.Sources[i].Name = "默认源"
		}
	}
	out.Favorites = cloneSlice(s.cfg.Favorites)
	for i := range out.Favorites {
		// Display copy only: a default source's real name must not
		// leak through favorites even after the source was deleted
		// or its address changed (see displaySourceName).
		out.Favorites[i].Source = displaySourceName(out.Favorites[i].SourceURL, out.Favorites[i].Source, s.cfg.Sources)
	}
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

// annotateDefaultSources stamps IsDefault/DefaultIndex (1-based, seed
// order) on every source whose address matches a built-in seed after
// normalization. Matching is by decrypted address identity, not by
// SubID: a duplicate of a default source left over from manual
// testing (SubID empty, real name stored) must still display as
// 默认源N. Genuinely custom sources keep their own name.
func annotateDefaultSources(sources []Source) {
	seeds := seedVODSources()
	byKey := make(map[string]int, len(seeds))
	for i, seed := range seeds {
		byKey[sourceIdentityKey(seed.URL)] = i + 1
	}
	for i := range sources {
		if idx, ok := byKey[sourceIdentityKey(sources[i].URL)]; ok {
			sources[i].IsDefault = true
			sources[i].DefaultIndex = idx
		}
	}
}

// legacyDefaultSourceNames are real names of default sources from
// earlier seed generations (v2 ten + the pre-2026-12-25 eight).
// History/favorites recorded back then still carry them; when the
// source itself is long gone they must still not be displayed.
var legacyDefaultSourceNames = map[string]bool{
	"无尽": true, "ikun": true, "电影天堂": true, "百度云": true,
	"索尼": true, "红牛": true, "cxkjg": true, "量子": true,
}

// defaultIndexForURL returns the 1-based seed index whose address
// matches u (identity comparison), or 0.
func defaultIndexForURL(u string) int {
	key := sourceIdentityKey(u)
	for i, seed := range seedVODSources() {
		if sourceIdentityKey(seed.URL) == key {
			return i + 1
		}
	}
	return 0
}

// displaySourceName resolves what the UI may call the source behind
// a history/favorite entry. The stored name is the real name from
// when the entry was recorded; for default sources that name must
// never surface — not while the source exists (address match), and
// not after it was deleted or its address changed (stored-name
// match against current and legacy seed names, legacy seed address
// match). Entries pointing at a source still in the config that is
// NOT a default keep their stored name (custom / third-party
// subscription names are the user's to see), as do entries whose
// source is simply gone and was never a default. Undecryptable
// mw1: ciphertext is masked, never displayed.
func displaySourceName(rawURL, storedName string, cfgSources []Source) string {
	if isEncryptedSourceAddr(storedName) {
		return "默认源"
	}
	if idx := defaultIndexForURL(rawURL); idx > 0 {
		return fmt.Sprintf("默认源%d", idx)
	}
	key := sourceIdentityKey(rawURL)
	for _, src := range cfgSources {
		if sourceIdentityKey(src.URL) == key {
			// Still configured and not a seed address: the stored
			// name is fine to show.
			return storedName
		}
	}
	// Source deleted or address changed since recording.
	for i, seed := range seedVODSources() {
		if storedName == seed.Name {
			return fmt.Sprintf("默认源%d", i+1)
		}
	}
	if legacyDefaultSourceNames[storedName] ||
		urlInSeedSet(rawURL, legacyVODSeedURLs()) ||
		urlInSeedSet(rawURL, previousVODSeedURLs()) {
		return "默认源"
	}
	return storedName
}

// urlInSeedSet reports whether u identity-matches any address in a
// normalized-URL seed set (scheme/trailing-slash insensitive).
func urlInSeedSet(u string, set map[string]bool) bool {
	key := sourceIdentityKey(u)
	for addr := range set {
		if sourceIdentityKey(addr) == key {
			return true
		}
	}
	return false
}

// sourceIdentityKey canonicalizes a source address for identity
// matching: scheme-insensitive (http/https copies of the same source
// are the same source), host lowercased, trailing slash dropped.
func sourceIdentityKey(u string) string {
	u = strings.TrimSpace(u)
	if pu, err := url.Parse(u); err == nil && pu.Host != "" {
		return strings.ToLower(pu.Host) + strings.TrimRight(pu.Path, "/") + pu.RawQuery
	}
	return strings.TrimRight(u, "/")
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

// EnabledVODSources returns enabled VOD sources best-health-first
// (v1.1; see health.go). With no health data yet every score is 0
// and the stable sort preserves config order exactly, so a fresh
// install behaves as before. Ordering only — every enabled source
// is still returned and searched.
func (s *Store) EnabledVODSources() []Source {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Source
	for _, src := range s.cfg.Sources {
		if src.Kind == "vod" && src.Enabled {
			out = append(out, src)
		}
	}
	annotateDefaultSources(out)
	sortSourcesByHealth(out)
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
// It also feeds the health record (v1.1): every real search /
// categories / browse / detail outcome already flows through here,
// so counts accumulate with no extra requests.
func (s *Store) MarkStatus(rawURL string, ok bool, now int64) {
	s.MarkHealth(rawURL, ok, -1, now)
}

// healthCountCap bounds the evidence window: once a source has this
// many observations, older ones are halved away before each new one
// lands (decayCounts). Without it a source with a thousand historic
// successes that dies today keeps a near-perfect rate for weeks and
// outranks living sources — recent behaviour must be able to bury
// ancient glory within a handful of failures.
const healthCountCap = 40

func decayCounts(src *Source) {
	for src.OKCount+src.FailCount > healthCountCap {
		src.OKCount /= 2
		src.FailCount /= 2
	}
}

// healthSaveDelay is the coalescing window for health-mark writes:
// the first mark of a burst persists immediately, marks landing
// inside the window share one trailing save. Var so tests can
// shrink it.
var healthSaveDelay = 2 * time.Second

// applyHealthMark runs fn against the config under the store lock
// and persists with coalescing (see healthSaveDelay). fn reports
// whether anything actually matched/changed — a mark for a source
// that is not in the list writes nothing at all.
func (s *Store) applyHealthMark(fn func(*Config) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !fn(s.cfg) {
		return
	}
	if time.Since(s.lastHealthSaveAt) >= healthSaveDelay {
		s.lastHealthSaveAt = time.Now()
		_ = s.saveLocked()
		return
	}
	s.healthSavePending = true
	if s.healthSaveTimer == nil {
		s.healthSaveTimer = time.AfterFunc(healthSaveDelay, func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.healthSaveTimer = nil
			if s.healthSavePending {
				s.lastHealthSaveAt = time.Now()
				_ = s.saveLocked()
			}
		})
	}
}

// MarkHealth records one observed outcome for a source: status,
// success/failure counts (decayed to a bounded window, see
// decayCounts), and — when latencyMs >= 0 — an EMA of latency
// (alpha 0.3, so recent measurements dominate but one slow outlier
// cannot poison the record). Persisted with the config, coalesced
// across bursts (applyHealthMark).
func (s *Store) MarkHealth(rawURL string, ok bool, latencyMs int64, now int64) {
	s.applyHealthMark(func(cfg *Config) bool {
		n := NormalizeSourceURL(rawURL)
		matched := false
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) != n {
				continue
			}
			matched = true
			src := &cfg.Sources[i]
			decayCounts(src)
			if ok {
				src.Status = "ok"
				src.OKCount++
			} else {
				src.Status = "fail"
				src.FailCount++
			}
			src.CheckedAt = now
			if latencyMs >= 0 {
				if src.LatencyMs == 0 {
					src.LatencyMs = latencyMs
				} else {
					src.LatencyMs = (src.LatencyMs*7 + latencyMs*3) / 10
				}
			}
		}
		return matched
	})
}

// MarkLatency folds one latency sample into a source's EMA without
// touching its success/failure counts (line probes use this — see
// probe.go for why probe outcomes stay out of the counts).
func (s *Store) MarkLatency(rawURL string, latencyMs int64) {
	if latencyMs < 0 {
		return
	}
	s.applyHealthMark(func(cfg *Config) bool {
		n := NormalizeSourceURL(rawURL)
		matched := false
		for i := range cfg.Sources {
			if NormalizeSourceURL(cfg.Sources[i].URL) == n {
				matched = true
				if cfg.Sources[i].LatencyMs == 0 {
					cfg.Sources[i].LatencyMs = latencyMs
				} else {
					cfg.Sources[i].LatencyMs = (cfg.Sources[i].LatencyMs*7 + latencyMs*3) / 10
				}
			}
		}
		return matched
	})
}

// --- subscription / source management -------------------------------------

// AddSubscription registers a subscription and replaces its sources
// (the subscription-refresh merge, v1.1 item 6 互通自动更新). The
// merge contract, all keyed by source identity (scheme/trailing
// slash insensitive — the same address over http and https is the
// same source):
//
//   - Only this subscription's own previous sources are replaced.
//     Custom sources and other subscriptions are never touched.
//   - The user's on/off switch carries over per address — a refresh
//     never re-enables a source the user turned off (nor disables
//     one they turned on). New addresses start enabled.
//   - The health record (status/counts/latency) carries over per
//     address, so refreshing does not wipe what the app has learned.
//   - An address the user also added as a custom source is NOT
//     duplicated: the custom entry wins and the subscription copy
//     is skipped, so the user's own entry is never shadowed.
//   - An address another subscription already provides is likewise
//     skipped (first owner wins) — two subscriptions carrying the
//     same source must not produce two rows searched twice.
//   - If deduplication leaves ZERO sources to install — empty list,
//     or every entry already owned by a custom source / another
//     subscription — the merge is refused outright and the existing
//     sources stay exactly as they were: a broken mirror or format
//     change must never clear what is already on the machine.
//
// It returns how many sources were actually installed (after
// deduplication), which is what refresh reporting must show.
func (s *Store) AddSubscription(sub Subscription, sources []Source) error {
	_, err := s.addSubscriptionCounted(sub, sources)
	return err
}

func (s *Store) addSubscriptionCounted(sub Subscription, sources []Source) (int, error) {
	if len(sources) == 0 {
		return 0, fmt.Errorf("订阅里一个源都没有，已保留现有源")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	type prevState struct {
		enabled bool
		health  Source // status/counts/latency carrier
	}
	prev := map[string]prevState{}
	ownedElsewhere := map[string]bool{}
	ownPrevExists, ownPrevAnyEnabled := false, false
	for _, src := range s.cfg.Sources {
		if src.SubID == sub.ID {
			ownPrevExists = true
			if src.Enabled {
				ownPrevAnyEnabled = true
			}
		}
		key := sourceIdentityKey(src.URL)
		prev[key] = prevState{enabled: src.Enabled, health: src}
		// Owned by someone else: anything not carrying this
		// subscription's id — a custom entry, another subscription's
		// source, or a leftover standalone duplicate. A source
		// carrying THIS subscription's id is this subscription's own
		// even if a stale Custom flag survived on it (the old
		// RestoreDefault bug) — it must not block its own refresh.
		if src.SubID != sub.ID {
			ownedElsewhere[key] = true
		}
	}
	fresh := make([]Source, 0, len(sources))
	seen := map[string]bool{}
	for _, src := range sources {
		key := sourceIdentityKey(src.URL)
		if ownedElsewhere[key] || seen[key] {
			continue // existing owner wins; no duplicates
		}
		seen[key] = true
		src.SubID = sub.ID
		src.Custom = false
		if p, ok := prev[key]; ok {
			src.Enabled = p.enabled
		} else if ownPrevExists && !ownPrevAnyEnabled {
			// The user had every source from this subscription
			// switched off: a (possibly silent) refresh must not
			// resurrect the subscription via a brand-new address.
			src.Enabled = false
		}
		if p, ok := prev[key]; ok {
			src.Status = p.health.Status
			src.CheckedAt = p.health.CheckedAt
			src.OKCount = p.health.OKCount
			src.FailCount = p.health.FailCount
			src.LatencyMs = p.health.LatencyMs
		}
		fresh = append(fresh, src)
	}
	if len(fresh) == 0 {
		return 0, fmt.Errorf("订阅里的源都已经在列表里啦，已保留现有源")
	}
	kept := make([]Source, 0, len(s.cfg.Sources)+len(fresh))
	for _, src := range s.cfg.Sources {
		if src.SubID != sub.ID {
			kept = append(kept, src)
		}
	}
	s.cfg.Sources = append(kept, fresh...)
	found := false
	for i := range s.cfg.Subscriptions {
		if s.cfg.Subscriptions[i].ID == sub.ID {
			s.cfg.Subscriptions[i] = sub
			found = true
		}
	}
	if !found {
		s.cfg.Subscriptions = append(s.cfg.Subscriptions, sub)
	}
	if sub.IsDefault || sub.ID == "default-vod" {
		// A successful default refresh (manual or startup) restarts
		// the 24h silent-refresh throttle.
		s.cfg.DefaultSubRefreshedAt = time.Now().Unix()
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	return len(fresh), nil
}

// defaultSubRefreshInterval throttles the silent startup refresh
// of the default subscription.
const defaultSubRefreshInterval = 24 * time.Hour

// DefaultSubscriptionDue returns the default subscription when a
// silent refresh is due at now (never refreshed, or last success
// over 24h ago; a clock that moved backwards also counts as due
// rather than suppressing refreshes for days). ok=false when there
// is no default subscription or it refreshed recently.
func (s *Store) DefaultSubscriptionDue(now time.Time) (Subscription, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var def *Subscription
	for i := range s.cfg.Subscriptions {
		if s.cfg.Subscriptions[i].IsDefault || s.cfg.Subscriptions[i].ID == "default-vod" {
			def = &s.cfg.Subscriptions[i]
			break
		}
	}
	if def == nil {
		return Subscription{}, false
	}
	last := s.cfg.DefaultSubRefreshedAt
	if last > 0 {
		age := now.Unix() - last
		if age >= 0 && age < int64(defaultSubRefreshInterval/time.Second) {
			return Subscription{}, false
		}
	}
	return *def, true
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
				// Restored from the built-in snapshot, which may be
				// stale: make the next startup's silent refresh due.
				cfg.DefaultSubRefreshedAt = 0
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
					// The entry now belongs to the default
					// subscription; a surviving Custom flag (user
					// had added the same address by hand) made the
					// next refresh treat it as custom-owned, skip
					// the subscription copy AND drop the old row —
					// the source vanished.
					cfg.Sources[i].Custom = false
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

// normalizeStoredSourceRef prepares a history/favorite source
// reference for storage: decryptable mw1: values are unwrapped so
// keys match the plaintext in-memory form, and a default source's
// real name is replaced by its display name （默认源N) at record
// time — after that, no later deletion or seed change can leak it.
// Undecryptable ciphertext is kept as-is (preserved, masked at
// display). cfgSources may be nil.
func normalizeStoredSourceRef(rawURL, name string, cfgSources []Source) (string, string) {
	if plain, err := decryptSourceAddr(rawURL); err == nil {
		rawURL = plain
	}
	if plain, err := decryptSourceAddr(name); err == nil {
		name = plain
	}
	return rawURL, displaySourceName(rawURL, name, cfgSources)
}

// ToggleFavorite adds or removes a favorite; returns true if now favorited.
func (s *Store) ToggleFavorite(item FavItem) (bool, error) {
	added := false
	err := s.mutate(func(cfg *Config) {
		item.SourceURL, item.Source = normalizeStoredSourceRef(item.SourceURL, item.Source, cfg.Sources)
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
