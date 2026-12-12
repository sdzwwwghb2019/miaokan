package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Round 27: online update. The pure pieces — version comparison,
// manifest failover, resumable download with source failover, hash
// verification and the exe swap — are all testable headlessly; the
// relaunch itself is exercised by Si on Windows with a fake manifest.

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"1.0.5", "1.0.4", 1},
		{"1.0.4", "1.0.5", -1},
		{"1.0.5", "1.0.5", 0},
		{"1.0.10", "1.0.9", 1},
		{"9.9.9", "1.0.5", 1},
		{"v1.0.5", "1.0.5", 0},
		{"1.1", "1.0.9", 1},
		{"2", "1.9.9", 1},
		{"1.0.5", "1.0.5.1", -1},
	}
	for _, c := range cases {
		if got := compareVersions(c.a, c.b); got != c.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", c.a, c.b, got, c.want)
		}
	}
}

func TestUpdateAvailable(t *testing.T) {
	self := sha256Hex([]byte("self"))
	other := sha256Hex([]byte("other"))
	oldDate := BuildDate
	BuildDate = "2026-12-12"
	defer func() { BuildDate = oldDate }()
	mk := func(version, date, sha string) *Manifest {
		return &Manifest{Version: version, Date: date, SHA256: sha}
	}
	cases := []struct {
		name string
		m    *Manifest
		self string
		want bool
	}{
		{"newer version", mk("2.0.0", "2026-12-01", other), self, true},
		{"newer version, no self hash", mk("2.0.0", "", other), "", true},
		{"same version, later date, different hash = hotfix", mk(Version, "2026-12-13", other), self, true},
		{"same version, later date, same hash", mk(Version, "2026-12-13", self), self, false},
		{"same version, later date, no self hash", mk(Version, "2026-12-13", other), "", false},
		// The 2026-12-12 loop: a lagging mirror serves yesterday's
		// manifest to today's build; hash differs but it is older.
		{"same version, earlier date, different hash = stale mirror", mk(Version, "2026-12-11", other), self, false},
		{"same version, same date, different hash", mk(Version, "2026-12-12", other), self, false},
		{"same version, no date, different hash", mk(Version, "", other), self, false},
		{"same version, garbage date, different hash", mk(Version, "soon", other), self, false},
		{"older version, later date", mk("1.0.4", "2027-01-01", other), self, false},
		{"nil manifest", nil, self, false},
	}
	for _, c := range cases {
		if got := updateAvailable(c.m, c.self); got != c.want {
			t.Errorf("%s: updateAvailable = %v, want %v", c.name, got, c.want)
		}
	}
}

func sha256Hex(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func TestFetchManifestFailover(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"version":"9.9.9","date":"2026-12-08","notes":"x","size":3,"sha256":%q,"downloads":[{"source":"github","url":"https://example.com/x.exe"}]}`, sha256Hex([]byte("abc")))
	}))
	defer good.Close()
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer bad.Close()

	oldP, oldB := manifestURLPrimary, manifestURLBackup
	manifestURLPrimary, manifestURLBackup = bad.URL, good.URL
	defer func() { manifestURLPrimary, manifestURLBackup = oldP, oldB }()

	m, err := fetchManifest(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if m.Version != "9.9.9" {
		t.Errorf("manifest version = %q, want 9.9.9", m.Version)
	}
}

// rangeServer serves content with Range support (via ServeContent).
func rangeServer(content []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "MeowWatch.exe", time.Now(), bytes.NewReader(content))
	}))
}

// flakyServer writes the first cut bytes, then drops the connection.
func flakyServer(content []byte, cut int) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "no hijack", 500)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(content[:cut])
		conn, buf, _ := hj.Hijack()
		_ = buf.Flush()
		_ = conn.Close()
	}))
}

func TestDownloadWithFailoverResumes(t *testing.T) {
	content := make([]byte, 100_000)
	for i := range content {
		content[i] = byte(i * 7)
	}
	flaky := flakyServer(content, 10_000)
	defer flaky.Close()
	good := rangeServer(content)
	defer good.Close()

	dest := filepath.Join(t.TempDir(), "MeowWatch.exe.part")
	sources := []DownloadSource{
		{Source: "github", URL: flaky.URL},
		{Source: "gitee", URL: good.URL},
	}
	var lastSource string
	err := downloadWithFailover(context.Background(), sources, 0, dest,
		int64(len(content)), sha256Hex(content),
		func(downloaded, total int64, source string) { lastSource = source })
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) {
		t.Error("downloaded file differs from the source content")
	}
	if lastSource != "gitee" {
		t.Errorf("final source = %q, want failover to gitee", lastSource)
	}
}

func TestDownloadHashMismatchRejected(t *testing.T) {
	served := []byte("this is not the real exe")
	srv := rangeServer(served)
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "MeowWatch.exe.part")
	err := downloadWithFailover(context.Background(),
		[]DownloadSource{{Source: "github", URL: srv.URL}}, 0, dest,
		int64(len(served)), sha256Hex([]byte("the real exe")), nil)
	if !errors.Is(err, errHashMismatch) {
		t.Fatalf("err = %v, want errHashMismatch", err)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Error("mismatched download must be deleted, not staged")
	}
}

func TestSwapExecutable(t *testing.T) {
	dir := t.TempDir()
	exe := filepath.Join(dir, "MeowWatch.exe")
	staged := exe + ".part"
	if err := os.WriteFile(exe, []byte("old build"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(staged, []byte("new build"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := swapExecutable(exe, staged); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(exe)
	if string(got) != "new build" {
		t.Errorf("exe after swap = %q, want new build", got)
	}
	old, _ := os.ReadFile(exe + ".old")
	if string(old) != "old build" {
		t.Errorf(".old after swap = %q, want old build", old)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Error("staged file should be consumed by the swap")
	}
}

func TestAutoUpdateDefaultMigration(t *testing.T) {
	// Key absent: auto-update defaults ON, config marked changed.
	cfg := &Config{SeedVersion: currentSeedVersion}
	if !prepareConfig(cfg, []byte(`{"settings":{"themeColor":"violet"}}`)) {
		t.Error("absent autoUpdate key should mark the config changed")
	}
	if !cfg.Settings.AutoUpdate {
		t.Error("absent autoUpdate key should default to ON")
	}

	// Explicitly off: respected.
	cfg2 := &Config{SeedVersion: currentSeedVersion}
	prepareConfig(cfg2, []byte(`{"settings":{"autoUpdate":false}}`))
	if cfg2.Settings.AutoUpdate {
		t.Error("explicit autoUpdate=false must be respected")
	}
}
