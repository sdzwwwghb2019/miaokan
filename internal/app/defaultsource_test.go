package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1.1 regression (Scott 2026-12-30): the source dropdown showed real
// names （光速/豪华/…) instead of 默认源1-8. His config carries leftover
// duplicates from manual testing (same address as a default source,
// SubID empty, real name stored, sometimes http/https or trailing
// slash variants) next to the default-vod entries. Display annotation
// must therefore key on decrypted-address identity, not SubID or
// exact string equality — including when config.json on disk holds
// mw1: ciphertext.
func TestDefaultSourceAnnotationEncryptedConfig(t *testing.T) {
	seeds := seedVODSources()
	if len(seeds) != 8 {
		t.Fatalf("seeds = %d, want 8", len(seeds))
	}
	cfg := Config{
		SeedVersion:   currentSeedVersion,
		Subscriptions: []Subscription{{ID: "default-vod", Name: "官方默认订阅（点播）", URL: DefaultVODSubscriptionURL, Kind: "vod", IsDefault: true}},
		Settings:      defaultSettings(),
	}
	for _, s := range seeds {
		cfg.Sources = append(cfg.Sources, s)
	}
	// Leftover test duplicates: same source, variant address forms,
	// no SubID, real names.
	dup := seeds[0]
	dup.SubID = ""
	dup.URL = strings.Replace(dup.URL, "https://", "http://", 1) + "/"
	cfg.Sources = append(cfg.Sources, dup)
	dup2 := seeds[4] // U酷
	dup2.SubID = ""
	cfg.Sources = append(cfg.Sources, dup2)
	// Genuine old test custom source, not a current default.
	cfg.Sources = append(cfg.Sources, Source{Name: "MG", URL: "https://example.invalid/api.php/provide/vod", Kind: "vod", Enabled: true, Custom: true})

	// Persist exactly as diskForm does (mw1: ciphertext), then load
	// through the real prepareConfig path.
	raw, err := json.Marshal(diskForm(&cfg))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "mw1:") {
		t.Fatal("disk form should carry encrypted addresses")
	}
	var loaded Config
	if err := json.Unmarshal(raw, &loaded); err != nil {
		t.Fatal(err)
	}
	prepareConfig(&loaded, raw)

	dir := t.TempDir()
	st := &Store{cfg: &loaded, path: filepath.Join(dir, "config.json")}
	snap := st.Snapshot()
	for i := 0; i < 8; i++ {
		s := snap.Sources[i]
		if !s.IsDefault || s.DefaultIndex != i+1 {
			t.Errorf("default %d (%s): isDefault=%v index=%d, want true/%d", i+1, s.Name, s.IsDefault, s.DefaultIndex, i+1)
		}
	}
	if got := snap.Sources[8]; !got.IsDefault || got.DefaultIndex != 1 {
		t.Errorf("http/slash duplicate of seed1: isDefault=%v index=%d, want true/1", got.IsDefault, got.DefaultIndex)
	}
	if got := snap.Sources[9]; !got.IsDefault || got.DefaultIndex != 5 {
		t.Errorf("duplicate of seed5: isDefault=%v index=%d, want true/5", got.IsDefault, got.DefaultIndex)
	}
	if got := snap.Sources[10]; got.IsDefault || got.DefaultIndex != 0 {
		t.Errorf("custom MG annotated as default: %+v", got)
	}
	// Annotation must never persist back to disk.
	raw2, err := json.Marshal(diskForm(&snap))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw2), "defaultIndex") {
		t.Error("defaultIndex leaked into disk form")
	}
	_ = os.Remove(st.path)
}
