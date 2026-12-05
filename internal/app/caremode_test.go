package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

// Round 7: 关怀模式 (careMode) must survive the settings API
// round-trip — POST it on, GET it back, and find it still on after
// the store is reopened from the same config directory (i.e. it was
// really persisted to config.json, not just held in memory). A config
// written before the field existed must read back as off.
func TestCareModeSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if st.Snapshot().Settings.CareMode {
		t.Fatal("careMode should default to off")
	}
	srv := NewServer(st, fstest.MapFS{})

	post := func(body string) {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(body))
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/settings = %d", rec.Code)
		}
	}
	get := func() Settings {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/settings = %d", rec.Code)
		}
		raw, _ := io.ReadAll(rec.Result().Body)
		var out Settings
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("settings JSON: %v (%s)", err, raw)
		}
		if !strings.Contains(string(raw), `"careMode":true`) {
			t.Fatalf("settings JSON should carry careMode, got: %s", raw)
		}
		return out
	}

	on := st.Snapshot().Settings
	on.CareMode = true
	blob, err := json.Marshal(on)
	if err != nil {
		t.Fatal(err)
	}
	post(string(blob))
	if got := get(); !got.CareMode {
		t.Fatal("careMode should read back on after POST")
	}

	// Reopen from disk: the flag must have been persisted.
	st2, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if !st2.Snapshot().Settings.CareMode {
		t.Fatal("careMode should persist across store reopen")
	}
}

// Round 9: 关怀模式档位 (careLevel) — "light" | "medium" | "heavy".
// It must survive the settings API round-trip and a store reopen, and
// any invalid value posted by a client must fall back rather than
// being stored. Round 10 changed the fallback: a config with no
// stored level (or an invalid one) now resolves to "light" — care
// mode is off by default and a first switch-on starts gentle; a
// stored valid tier is still respected as-is.
func TestCareLevelSettingsRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)

	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Snapshot().Settings.CareLevel; got != "light" {
		t.Fatalf("careLevel should default to light, got %q", got)
	}
	srv := NewServer(st, fstest.MapFS{})

	post := func(mutate func(*Settings)) Settings {
		next := st.Snapshot().Settings
		mutate(&next)
		blob, err := json.Marshal(next)
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(string(blob)))
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST /api/settings = %d", rec.Code)
		}
		var out Settings
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("settings JSON: %v", err)
		}
		return out
	}
	get := func() Settings {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET /api/settings = %d", rec.Code)
		}
		raw, _ := io.ReadAll(rec.Result().Body)
		var out Settings
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("settings JSON: %v (%s)", err, raw)
		}
		return out
	}

	if got := post(func(s *Settings) { s.CareLevel = "heavy" }); got.CareLevel != "heavy" {
		t.Fatalf("POST should echo careLevel=heavy, got %q", got.CareLevel)
	}
	if got := get(); got.CareLevel != "heavy" {
		t.Fatalf("careLevel should read back heavy after POST, got %q", got.CareLevel)
	}
	if got := post(func(s *Settings) { s.CareLevel = "huge" }); got.CareLevel != "light" {
		t.Fatalf("invalid careLevel should fall back to light, got %q", got.CareLevel)
	}
	if got := get(); got.CareLevel != "light" {
		t.Fatalf("invalid careLevel must not be stored, GET = %q", got.CareLevel)
	}

	post(func(s *Settings) { s.CareLevel = "medium" })
	st2, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if got := st2.Snapshot().Settings.CareLevel; got != "medium" {
		t.Fatalf("stored careLevel should persist across store reopen, got %q", got)
	}
}
