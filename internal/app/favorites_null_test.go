package app

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// Round 6 regression: Si's 收藏 page crashed with "Cannot read
// properties of null (reading 'length')" because an empty favorites
// list reached the frontend as JSON null — Snapshot copied lists with
// append([]T(nil), …), which yields nil for an empty list, and the
// loader only normalized favorites, not the other lists. A config
// file carrying nulls (the shape an affected install actually has)
// must load cleanly, and every list the API serves must come out as
// [], never null.
func TestNullListsInConfigServeAsEmptyArrays(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	cfgDir := filepath.Join(dir, "MeowWatch")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := `{
  "seedVersion": 4,
  "subscriptions": null,
  "sources": null,
  "settings": {"themeColor": "violet", "customColor": "#7c6cf0", "dark": true, "playRate": 1, "autoNext": true, "skipIntro": 0, "homeView": "home", "doubanHot": true},
  "favorites": null
}`
	if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(fixture), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}

	// Snapshot lists are non-nil and marshal without any null.
	snap := st.Snapshot()
	if snap.Favorites == nil || snap.Subscriptions == nil || snap.Sources == nil {
		t.Fatalf("snapshot lists must be non-nil: fav=%v subs=%v src=%v",
			snap.Favorites, snap.Subscriptions, snap.Sources)
	}
	blob, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(blob), "null") {
		t.Fatalf("snapshot JSON contains null: %s", blob)
	}

	srv := NewServer(st, fstest.MapFS{})
	get := func(path string) string {
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s = %d", path, rec.Code)
		}
		body, _ := io.ReadAll(rec.Result().Body)
		return string(body)
	}
	if body := get("/api/favorites"); !strings.Contains(body, `"favorites":[]`) {
		t.Fatalf("favorites API should serve an empty array, got: %s", body)
	}
	if body := get("/api/store"); strings.Contains(body, "null") {
		t.Fatalf("store API JSON contains null: %s", body)
	}

	// Toggling a favorite on and back off must land on [] again,
	// not drift back to null.
	item := FavItem{SourceURL: "https://x.example.com/", Source: "测试源", VodID: "1", Name: "测试片"}
	if _, err := st.ToggleFavorite(item); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ToggleFavorite(item); err != nil {
		t.Fatal(err)
	}
	blob, err = json.Marshal(st.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(blob), `"favorites":[]`) {
		t.Fatalf("favorites should be [] after add+remove, got: %s", blob)
	}
}
