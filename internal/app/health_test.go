package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// v1.1 item 6: source health + subscription-refresh merge contract.
// (Item 8's slow-source判定 tests live at the bottom of this file.)

func TestHealthScoreOrdering(t *testing.T) {
	unknown := Source{Name: "unknown"}
	good := Source{Name: "good", OKCount: 20, FailCount: 1, Status: "ok", LatencyMs: 300}
	goodSlow := Source{Name: "goodSlow", OKCount: 20, FailCount: 1, Status: "ok", LatencyMs: 2500}
	flakyFast := Source{Name: "flakyFast", OKCount: 6, FailCount: 4, Status: "ok", LatencyMs: 50}
	dead := Source{Name: "dead", OKCount: 2, FailCount: 20, Status: "fail"}
	justFailed := Source{Name: "justFailed", OKCount: 20, FailCount: 2, Status: "fail", LatencyMs: 300}

	if healthScore(unknown) != 0 {
		t.Errorf("unknown score = %v, want 0", healthScore(unknown))
	}
	srcs := []Source{dead, unknown, flakyFast, goodSlow, justFailed, good}
	sortSourcesByHealth(srcs)
	want := []string{"good", "goodSlow", "justFailed", "flakyFast", "unknown", "dead"}
	for i, name := range want {
		if srcs[i].Name != name {
			t.Errorf("order[%d] = %s, want %s (full: %v)", i, srcs[i].Name, name, srcs)
		}
	}
	// Latency is only a tie-breaker: solid-but-slow beats flaky-fast.
	if healthScore(goodSlow) <= healthScore(flakyFast) {
		t.Error("latency outweighed success rate")
	}
}

// The refresh merge contract: custom sources untouched, on/off and
// health carried per URL, custom duplicate not shadowed, empty
// refused without clearing.
func TestSubscriptionRefreshMerge(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	store, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	sub := Subscription{ID: "default-vod", Name: "官方默认订阅（点播）", URL: DefaultVODSubscriptionURL, Kind: "vod", IsDefault: true}
	seeds := seedVODSources()
	// User turns seed[1] off, seed[0] accumulates health, and adds a
	// custom source whose URL also appears in the subscription.
	if err := store.SetSourceEnabled(seeds[1].URL, false); err != nil {
		t.Fatal(err)
	}
	store.MarkHealth(seeds[0].URL, true, 200, 1000)
	store.MarkHealth(seeds[0].URL, true, 400, 1001)
	store.MarkHealth(seeds[0].URL, false, -1, 1002)
	customURL := "https://custom.example/api.php/provide/vod/"
	if err := store.AddCustomSourceChecked("我的源", customURL, "vod"); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSourceEnabled(customURL, false); err != nil {
		t.Fatal(err)
	}

	// Refresh: same seeds (parser shape: enabled, no health) plus a
	// copy of the custom URL and one brand-new source.
	fresh := make([]Source, 0, len(seeds)+2)
	for _, s := range seeds {
		fresh = append(fresh, Source{Name: s.Name, URL: s.URL, Kind: "vod", Enabled: true})
	}
	fresh = append(fresh,
		Source{Name: "订阅里的同名源", URL: customURL, Kind: "vod", Enabled: true},
		Source{Name: "新源", URL: "https://new.example/vod/", Kind: "vod", Enabled: true},
	)
	if err := store.AddSubscription(sub, fresh); err != nil {
		t.Fatal(err)
	}
	cfg := store.Snapshot()
	byURL := map[string][]Source{}
	for _, s := range cfg.Sources {
		byURL[NormalizeSourceURL(s.URL)] = append(byURL[NormalizeSourceURL(s.URL)], s)
	}
	// On/off preserved.
	if got := byURL[NormalizeSourceURL(seeds[1].URL)]; len(got) != 1 || got[0].Enabled {
		t.Errorf("disabled seed re-enabled by refresh: %+v", got)
	}
	// Health carried over.
	got0 := byURL[NormalizeSourceURL(seeds[0].URL)][0]
	if got0.OKCount != 2 || got0.FailCount != 1 || got0.LatencyMs == 0 || got0.Status != "fail" {
		t.Errorf("health not carried across refresh: %+v", got0)
	}
	// Custom source: still exactly one, still custom, still off,
	// name not overwritten by the subscription copy.
	customs := byURL[NormalizeSourceURL(customURL)]
	if len(customs) != 1 || !customs[0].Custom || customs[0].Enabled || customs[0].Name != "我的源" {
		t.Errorf("custom source shadowed/overwritten: %+v", customs)
	}
	// New source arrives enabled.
	if got := byURL[NormalizeSourceURL("https://new.example/vod/")]; len(got) != 1 || !got[0].Enabled {
		t.Errorf("new source not added enabled: %+v", got)
	}

	// Empty refresh is refused and clears nothing.
	before := len(store.Snapshot().Sources)
	if err := store.AddSubscription(sub, nil); err == nil {
		t.Fatal("empty subscription accepted")
	}
	if len(store.Snapshot().Sources) != before {
		t.Fatal("empty refresh cleared existing sources")
	}
}

// Health persists in config.json (encrypted addresses and all) and
// survives a reopen.
func TestHealthPersistsAcrossReopen(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	store, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	seed := seedVODSources()[0]
	store.MarkHealth(seed.URL, true, 250, 2000)
	store.MarkLatency(seed.URL, 350)

	raw, err := os.ReadFile(filepath.Join(dir, "MeowWatch", "config.json"))
	if err != nil {
		// ConfigDir may resolve elsewhere under XDG; find it via store.
		raw, err = os.ReadFile(store.path)
		if err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(string(raw), "guangsuapi") {
		t.Fatal("config.json contains plaintext source address")
	}
	reopened, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	src, ok := reopened.FindSource(seed.URL)
	if !ok {
		t.Fatal("seed source lost across reopen")
	}
	if src.OKCount != 1 || src.LatencyMs == 0 || src.Status != "ok" {
		t.Errorf("health lost across reopen: %+v", src)
	}
}

// --- item 8: slow-source failover判定 -------------------------------------

func TestSlowFailoverDue(t *testing.T) {
	oldWindow, oldFloor, oldRem := slowWindow, slowFloorBytesSec, slowMinRemaining
	slowWindow, slowFloorBytesSec, slowMinRemaining = 15*time.Second, 80<<10, 1<<20
	defer func() { slowWindow, slowFloorBytesSec, slowMinRemaining = oldWindow, oldFloor, oldRem }()

	t0 := time.Unix(1000, 0)
	mk := func(points ...[2]int64) []dlSample { // {seconds after t0, have}
		out := make([]dlSample, len(points))
		for i, p := range points {
			out[i] = dlSample{at: t0.Add(time.Duration(p[0]) * time.Second), have: p[1]}
		}
		return out
	}
	cases := []struct {
		name      string
		samples   []dlSample
		now       time.Time
		remaining int64
		want      bool
	}{
		{"trickle 10KiB/s for a full window", mk([2]int64{0, 0}, [2]int64{15, 150 << 10}), t0.Add(15 * time.Second), 5 << 20, true},
		{"healthy 500KiB/s", mk([2]int64{0, 0}, [2]int64{15, 7500 << 10}), t0.Add(15 * time.Second), 5 << 20, false},
		{"young attempt not judged", mk([2]int64{0, 0}, [2]int64{5, 10 << 10}), t0.Add(5 * time.Second), 5 << 20, false},
		{"nearly done just finishes", mk([2]int64{0, 0}, [2]int64{15, 150 << 10}), t0.Add(15 * time.Second), 512 << 10, false},
		{"was fast, now trickling (window only)", mk([2]int64{0, 0}, [2]int64{15, 7500 << 10}, [2]int64{30, 7650 << 10}), t0.Add(30 * time.Second), 5 << 20, true},
		{"resumed offset does not inflate rate", mk([2]int64{0, 4 << 20}, [2]int64{15, 4<<20 + 150<<10}), t0.Add(15 * time.Second), 5 << 20, true},
		{"no samples", nil, t0, 5 << 20, false},
	}
	for _, c := range cases {
		if got := slowFailoverDue(c.samples, c.now, c.remaining); got != c.want {
			t.Errorf("%s: slowFailoverDue = %v, want %v", c.name, got, c.want)
		}
	}
}

// Integration: a trickling first source is abandoned and the second
// source resumes from the .part via Range, completing byte-exact.
func TestDownloadSlowSourceFailover(t *testing.T) {
	oldWindow, oldFloor, oldRem := slowWindow, slowFloorBytesSec, slowMinRemaining
	slowWindow, slowFloorBytesSec, slowMinRemaining = 1200*time.Millisecond, 200<<10, 64<<10
	defer func() { slowWindow, slowFloorBytesSec, slowMinRemaining = oldWindow, oldFloor, oldRem }()

	payload := make([]byte, 2<<20)
	for i := range payload {
		payload[i] = byte(i * 31)
	}
	sum := sha256.Sum256(payload)

	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Trickle: 4KiB every 150ms ≈ 27KiB/s, far under the floor.
		fl, _ := w.(http.Flusher)
		for off := 0; off < len(payload); off += 4096 {
			end := off + 4096
			if end > len(payload) {
				end = len(payload)
			}
			if _, err := w.Write(payload[off:end]); err != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(150 * time.Millisecond)
		}
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "pkg", time.Unix(0, 0), strings.NewReader(string(payload)))
	}))
	defer fast.Close()

	dest := filepath.Join(t.TempDir(), "pkg.part")
	sources := []DownloadSource{{Source: "github", URL: slow.URL}, {Source: "gitee", URL: fast.URL}}
	start := time.Now()
	err := downloadWithFailover(context.Background(), sources, 0, dest,
		int64(len(payload)), hex.EncodeToString(sum[:]), nil)
	if err != nil {
		t.Fatalf("downloadWithFailover: %v", err)
	}
	if elapsed := time.Since(start); elapsed > 20*time.Second {
		t.Fatalf("failover took %v — slow source was not abandoned promptly", elapsed)
	}
	got, err := os.ReadFile(dest)
	if err != nil || len(got) != len(payload) {
		t.Fatalf("downloaded %d bytes, err %v", len(got), err)
	}
	for i := range payload {
		if got[i] != payload[i] {
			t.Fatalf("byte %d differs after resume", i)
		}
	}
}

// The last (only) source is never slow-aborted: a trickle that
// eventually completes must complete.
func TestDownloadLastSourceNeverSlowAborted(t *testing.T) {
	oldWindow, oldFloor, oldRem := slowWindow, slowFloorBytesSec, slowMinRemaining
	slowWindow, slowFloorBytesSec, slowMinRemaining = 600*time.Millisecond, 200<<10, 1<<10
	defer func() { slowWindow, slowFloorBytesSec, slowMinRemaining = oldWindow, oldFloor, oldRem }()

	payload := []byte(strings.Repeat("meow", 8192)) // 32KiB
	sum := sha256.Sum256(payload)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fl, _ := w.(http.Flusher)
		for off := 0; off < len(payload); off += 4096 {
			_, _ = w.Write(payload[off : off+4096])
			if fl != nil {
				fl.Flush()
			}
			time.Sleep(120 * time.Millisecond)
		}
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "pkg.part")
	err := downloadWithFailover(context.Background(),
		[]DownloadSource{{Source: "github", URL: srv.URL}}, 0, dest,
		int64(len(payload)), hex.EncodeToString(sum[:]), nil)
	if err != nil {
		t.Fatalf("single slow source aborted: %v", err)
	}
}

// Android manifest block validation: placeholder/incomplete blocks
// offer no update but never invalidate the desktop manifest.
func TestValidAndroidManifest(t *testing.T) {
	good := &AndroidManifest{
		Version: "1.0.2", VersionCode: 15, Size: 12345,
		SHA256:    strings.Repeat("ab", 32),
		Downloads: []DownloadSource{{Source: "github", URL: "https://example.com/app.apk"}},
	}
	if !validAndroidManifest(good) {
		t.Fatal("complete android block rejected")
	}
	for name, mutate := range map[string]func(*AndroidManifest){
		"nil":          func(a *AndroidManifest) {},
		"no version":   func(a *AndroidManifest) { a.Version = "" },
		"no code":      func(a *AndroidManifest) { a.VersionCode = 0 },
		"no size":      func(a *AndroidManifest) { a.Size = 0 },
		"bad sha":      func(a *AndroidManifest) { a.SHA256 = "xyz" },
		"no downloads": func(a *AndroidManifest) { a.Downloads = nil },
		"bad url":      func(a *AndroidManifest) { a.Downloads[0].URL = "ftp://x/y" },
	} {
		cp := *good
		cp.Downloads = append([]DownloadSource(nil), good.Downloads...)
		if name == "nil" {
			if validAndroidManifest(nil) {
				t.Error("nil android block accepted")
			}
			continue
		}
		mutate(&cp)
		if validAndroidManifest(&cp) {
			t.Errorf("%s: incomplete android block accepted", name)
		}
	}
}
