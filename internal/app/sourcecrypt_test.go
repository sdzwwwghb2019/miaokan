package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// v1.1 item 7: source-address encryption. Round-trip, plaintext
// passthrough (migration), tamper failure, subscription unwrap
// (encrypted + plaintext + broken), config disk form, and the
// published vod.json staying in sync with the built-in seeds.

func TestSourceAddrRoundTrip(t *testing.T) {
	plain := "https://example.com/api.php/provide/vod/"
	enc := encryptSourceAddr(plain)
	if !strings.HasPrefix(enc, "mw1:") {
		t.Fatalf("ciphertext %q lacks mw1: prefix", enc)
	}
	if strings.Contains(enc, "example.com") {
		t.Fatalf("ciphertext leaks plaintext: %q", enc)
	}
	got, err := decryptSourceAddr(enc)
	if err != nil || got != plain {
		t.Fatalf("round trip = %q, %v; want %q", got, err, plain)
	}
	// Random nonce: encrypting twice must not produce the same string.
	if encryptSourceAddr(plain) == enc {
		t.Fatal("two encryptions identical — nonce not random")
	}
	// Already-encrypted and empty pass through (no double-encryption
	// on re-save; a failed-decrypt value survives byte-for-byte).
	if encryptSourceAddr(enc) != enc || encryptSourceAddr("") != "" {
		t.Fatal("encrypt passthrough broken")
	}
}

func TestDecryptPlaintextPassthrough(t *testing.T) {
	// Pre-v1.1 configs and third-party subscriptions are plaintext;
	// decrypt must return them unchanged (the migration path).
	u := "http://api.example.com/api.php/provide/vod"
	got, err := decryptSourceAddr(u)
	if err != nil || got != u {
		t.Fatalf("plaintext passthrough = %q, %v", got, err)
	}
}

func TestDecryptTamperedFails(t *testing.T) {
	enc := encryptSourceAddr("https://example.com/api.php/provide/vod/")
	// Flip a character inside the base64 payload.
	b := []byte(enc)
	b[len(b)-2] ^= 1
	if _, err := decryptSourceAddr(string(b)); err == nil {
		t.Fatal("tampered ciphertext decrypted without error")
	}
	if _, err := decryptSourceAddr("mw1:not-base64!!"); err == nil {
		t.Fatal("garbage ciphertext decrypted without error")
	}
	if _, err := decryptSourceAddr("mw1:AAAA"); err == nil {
		t.Fatal("truncated ciphertext decrypted without error")
	}
}

func TestMaybeDecryptSubscriptionBody(t *testing.T) {
	plain := []byte(`{"name":"官方默认订阅（点播）","sources":[{"name":"甲","url":"https://a.example/vod/"}]}`)
	encBody, err := encryptSubscriptionBody("官方默认订阅（点播）", plain)
	if err != nil {
		t.Fatal(err)
	}
	// The published shape must not contain the address, and must
	// not carry a sources array an old client would install.
	if strings.Contains(string(encBody), "a.example") || strings.Contains(string(encBody), `"sources"`) {
		t.Fatalf("encrypted subscription leaks shape/address: %s", encBody)
	}
	got, err := maybeDecryptSubscriptionBody(encBody)
	if err != nil || string(got) != string(plain) {
		t.Fatalf("unwrap = %s, %v", got, err)
	}
	// Plaintext subscriptions (object and bare array) pass through.
	for _, body := range [][]byte{plain, []byte(`[{"name":"甲","url":"https://a.example/vod/"}]`)} {
		got, err := maybeDecryptSubscriptionBody(body)
		if err != nil || string(got) != string(body) {
			t.Fatalf("plaintext body changed: %s, %v", got, err)
		}
	}
	// Broken ciphertext is an error, never an empty source list —
	// the refresh caller keeps existing sources on error.
	if _, err := maybeDecryptSubscriptionBody([]byte(`{"name":"x","enc":"mw1:AAAA"}`)); err == nil {
		t.Fatal("broken enc subscription did not error")
	}
}

// The published vod.json and the compiled-in seeds must describe the
// same list; this reads the real file from the repo root.
func TestPublishedVODMatchesSeeds(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "vod.json"))
	if err != nil {
		t.Skipf("vod.json not readable from test dir: %v", err)
	}
	plain, err := maybeDecryptSubscriptionBody(raw)
	if err != nil {
		t.Fatalf("vod.json does not decrypt: %v", err)
	}
	var obj struct {
		Name    string `json:"name"`
		Sources []struct {
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"sources"`
	}
	if err := json.Unmarshal(plain, &obj); err != nil {
		t.Fatalf("vod.json plaintext does not parse: %v", err)
	}
	seeds := seedVODSources()
	if len(obj.Sources) != len(seeds) {
		t.Fatalf("vod.json has %d sources, seeds have %d", len(obj.Sources), len(seeds))
	}
	for i, s := range seeds {
		if obj.Sources[i].Name != s.Name || obj.Sources[i].URL != s.URL {
			t.Errorf("vod.json[%d] = %s %s, seed = %s %s",
				i, obj.Sources[i].Name, obj.Sources[i].URL, s.Name, s.URL)
		}
	}
	if strings.Contains(string(raw), "api.php") {
		t.Fatal("vod.json still contains plaintext source addresses")
	}
}

// Config disk form: addresses encrypted, live config untouched,
// prepareConfig decrypts back (and flags plaintext for migration).
func TestConfigDiskFormEncryption(t *testing.T) {
	cfg := seededConfig()
	cfg.Favorites = []FavItem{{SourceURL: cfg.Sources[0].URL, VodID: "1", Name: "片"}}
	disk := diskForm(cfg)
	for _, s := range disk.Sources {
		if !isEncryptedSourceAddr(s.URL) {
			t.Fatalf("disk source %s not encrypted: %s", s.Name, s.URL)
		}
	}
	if !isEncryptedSourceAddr(disk.Favorites[0].SourceURL) {
		t.Fatal("disk favorite sourceUrl not encrypted")
	}
	if isEncryptedSourceAddr(cfg.Sources[0].URL) {
		t.Fatal("diskForm mutated the live config")
	}
	// Round trip through prepareConfig: plaintext restored.
	raw, _ := json.Marshal(disk)
	back := disk
	prepareConfig(&back, raw)
	for i, s := range back.Sources {
		if s.URL != cfg.Sources[i].URL {
			t.Errorf("source %d after load = %s, want %s", i, s.URL, cfg.Sources[i].URL)
		}
	}
	if back.Favorites[0].SourceURL != cfg.Favorites[0].SourceURL {
		t.Error("favorite sourceUrl not restored after load")
	}
}

// A pre-v1.1 plaintext config loads as-is and is flagged changed so
// OpenStore re-saves it encrypted (the migration). A ciphertext that
// fails to decrypt is kept, not dropped.
func TestPrepareConfigMigratesPlaintext(t *testing.T) {
	cfg := seededConfig() // plaintext in memory, as an old file decodes
	raw, _ := json.Marshal(cfg)
	if !prepareConfig(cfg, raw) {
		t.Fatal("plaintext config not flagged for encrypted re-save")
	}
	broken := seededConfig()
	broken.Sources[0].URL = "mw1:AAAA"
	raw2, _ := json.Marshal(broken)
	prepareConfig(broken, raw2)
	if broken.Sources[0].URL != "mw1:AAAA" {
		t.Fatalf("undecryptable source mangled: %q", broken.Sources[0].URL)
	}
	if len(broken.Sources) != len(seedsForTest()) {
		t.Fatal("undecryptable source was dropped")
	}
}

func seedsForTest() []Source { return seedVODSources() }

// TestGenerateVODJSON regenerates the repo-root vod.json from the
// built-in seeds. Env-gated: run it only when the default source
// list changes (after Scott's domestic test), together with pasting
// the new seed ciphertexts into store.go:
//
//	MW_GEN_VOD=1 go test ./internal/app/ -run TestGenerateVODJSON
func TestGenerateVODJSON(t *testing.T) {
	if os.Getenv("MW_GEN_VOD") != "1" {
		t.Skip("set MW_GEN_VOD=1 to regenerate vod.json")
	}
	type rawSource struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	obj := struct {
		Name    string      `json:"name"`
		Sources []rawSource `json:"sources"`
	}{Name: "官方默认订阅（点播）"}
	for _, s := range seedVODSources() {
		obj.Sources = append(obj.Sources, rawSource{Name: s.Name, URL: s.URL})
	}
	plain, err := json.Marshal(obj)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := encryptSubscriptionBody(obj.Name, plain)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join("..", "..", "vod.json"), enc, 0o644); err != nil {
		t.Fatal(err)
	}
}
