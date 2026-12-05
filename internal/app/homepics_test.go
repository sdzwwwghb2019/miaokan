package app

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// Round 11: 首页展示 became a three-way setting (homeShow:
// "hot" | "custom" | "none"), replacing the doubanHot boolean. The
// migration must map every legacy shape: true → "hot", false →
// "none", key absent → "hot" (the checkbox defaulted to checked),
// and a config that already carries homeShow keeps it.
func TestHomeShowMigration(t *testing.T) {
	cases := []struct {
		name     string
		settings string // raw JSON for the "settings" object
		want     string
	}{
		{"doubanHot true", `{"doubanHot":true}`, "hot"},
		{"doubanHot false", `{"doubanHot":false}`, "none"},
		{"doubanHot absent", `{"themeColor":"violet"}`, "hot"},
		{"homeShow already custom", `{"homeShow":"custom","doubanHot":false}`, "custom"},
		{"homeShow invalid, doubanHot false", `{"homeShow":"banana","doubanHot":false}`, "none"},
		{"homeShow invalid, doubanHot absent", `{"homeShow":"banana"}`, "hot"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", dir)
			cfgDir := filepath.Join(dir, "LiteV")
			if err := os.MkdirAll(cfgDir, 0o755); err != nil {
				t.Fatal(err)
			}
			raw := `{"seedVersion":4,"subscriptions":[],"sources":[],"favorites":[],"settings":` + tc.settings + `}`
			if err := os.WriteFile(filepath.Join(cfgDir, "config.json"), []byte(raw), 0o644); err != nil {
				t.Fatal(err)
			}
			st, err := OpenStore()
			if err != nil {
				t.Fatal(err)
			}
			if got := st.Snapshot().Settings.HomeShow; got != tc.want {
				t.Fatalf("homeShow = %q, want %q", got, tc.want)
			}
			// A migrated value is persisted, and the legacy key is gone.
			if tc.settings == `{"homeShow":"custom","doubanHot":false}` {
				return // already-migrated configs are not rewritten
			}
			saved, err := os.ReadFile(filepath.Join(cfgDir, "config.json"))
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(saved), "doubanHot") {
				t.Errorf("saved config should no longer carry doubanHot: %s", saved)
			}
			if !strings.Contains(string(saved), `"homeShow": "`+tc.want+`"`) {
				t.Errorf("saved config should carry homeShow=%q: %s", tc.want, saved)
			}
		})
	}
}

func smallPNG(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 12, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 12; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 120, B: 40, A: 255})
		}
	}
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func bigJPEG(t *testing.T, w, h int) []byte {
	t.Helper()
	var buf bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x % 251), G: uint8(y % 241), B: 99, A: 255})
		}
	}
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 90}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func uploadPic(t *testing.T, srv *Server, filename string, data []byte) (int, []string, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("image", filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/api/homepics", &buf)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	var out struct {
		Pics []string `json:"pics"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out.Pics, rec.Body.String()
}

func postSettings(t *testing.T, srv *Server, st *Store, mutate func(*Settings)) {
	t.Helper()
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
		t.Fatalf("POST /api/settings = %d (%s)", rec.Code, rec.Body.String())
	}
}

// Upload → stored downscaled → served bytes round-trip.
func TestHomePicUploadDownscaleAndServe(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, fstest.MapFS{})

	code, pics, body := uploadPic(t, srv, "big.jpg", bigJPEG(t, 3200, 2400))
	if code != http.StatusOK {
		t.Fatalf("upload = %d (%s)", code, body)
	}
	if len(pics) != 1 {
		t.Fatalf("pics = %v, want 1 entry", pics)
	}
	name := pics[0]
	if !strings.HasSuffix(name, ".jpg") {
		t.Errorf("stored name %q should be a .jpg", name)
	}
	stored, err := os.ReadFile(st.HomePicPath(name))
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(stored))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Width != 1600 || cfg.Height != 686 {
		t.Errorf("stored image = %dx%d, want banner-normalized 1600x686", cfg.Width, cfg.Height)
	}

	// List endpoint agrees.
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/homepics", nil))
	var list struct {
		Pics []string `json:"pics"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil || len(list.Pics) != 1 || list.Pics[0] != name {
		t.Fatalf("GET /api/homepics = %s", rec.Body.String())
	}

	// The file itself is served back byte-for-byte.
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/homepics/"+name, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /homepics/%s = %d", name, rec.Code)
	}
	served, _ := io.ReadAll(rec.Result().Body)
	if !bytes.Equal(served, stored) {
		t.Error("served bytes should equal the stored file bytes")
	}

	// Unknown names are not served (no directory browsing).
	rec = httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/homepics/hp-nope.jpg", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET unknown pic = %d, want 404", rec.Code)
	}
}

// Whatever shape comes in — tall portrait or very wide — the stored
// copy is center-cropped to the banner's 21:9 and lands on the same
// dimensions, so slides never change framing between rotations.
func TestHomePicUploadNormalizesToBannerRatio(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, fstest.MapFS{})

	dims := func(name string) (int, int) {
		t.Helper()
		stored, err := os.ReadFile(st.HomePicPath(name))
		if err != nil {
			t.Fatal(err)
		}
		cfg, _, err := image.DecodeConfig(bytes.NewReader(stored))
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Width, cfg.Height
	}

	code, pics, body := uploadPic(t, srv, "portrait.jpg", bigJPEG(t, 1600, 2400))
	if code != http.StatusOK || len(pics) != 1 {
		t.Fatalf("portrait upload = %d (%s)", code, body)
	}
	pw, ph := dims(pics[0])

	code, pics, body = uploadPic(t, srv, "wide.jpg", bigJPEG(t, 3200, 1200))
	if code != http.StatusOK || len(pics) != 2 {
		t.Fatalf("wide upload = %d (%s)", code, body)
	}
	ww, wh := dims(pics[1])

	for label, size := range map[string][2]int{"portrait": {pw, ph}, "wide": {ww, wh}} {
		w, h := size[0], size[1]
		if w != 1600 || h < 685 || h > 687 {
			t.Errorf("%s stored = %dx%d, want 1600x686 (±1)", label, w, h)
		}
	}
	if pw != ww || ph != wh {
		t.Errorf("stored sizes differ: portrait %dx%d vs wide %dx%d, want identical", pw, ph, ww, wh)
	}
}

// The 6-image cap and unreadable uploads are refused, in the app's tone.
func TestHomePicCapAndRefusals(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, fstest.MapFS{})

	code, _, body := uploadPic(t, srv, "notes.txt", []byte("this is not an image"))
	if code != http.StatusBadRequest || !strings.Contains(body, "看不懂") {
		t.Errorf("garbage upload = %d (%s), want 400 with a friendly refusal", code, body)
	}
	for i := 0; i < maxHomePics; i++ {
		code, pics, body := uploadPic(t, srv, "p.png", smallPNG(t))
		if code != http.StatusOK {
			t.Fatalf("upload %d = %d (%s)", i, code, body)
		}
		if len(pics) != i+1 {
			t.Fatalf("after upload %d, pics = %v", i, pics)
		}
	}
	code, _, body = uploadPic(t, srv, "p.png", smallPNG(t))
	if code != http.StatusBadRequest || !strings.Contains(body, "最多放 6 张") {
		t.Errorf("7th upload = %d (%s), want 400 with the cap message", code, body)
	}
	if got := len(st.HomePics()); got != maxHomePics {
		t.Errorf("store holds %d pics, want %d", got, maxHomePics)
	}
}

// Deleting one picture removes its file, not just the list entry.
func TestHomePicDeleteRemovesFile(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, fstest.MapFS{})

	_, pics, _ := uploadPic(t, srv, "p.png", smallPNG(t))
	if len(pics) != 1 {
		t.Fatalf("pics = %v", pics)
	}
	path := st.HomePicPath(pics[0])
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("stored file missing: %v", err)
	}
	blob, _ := json.Marshal(map[string]string{"name": pics[0]})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/homepics/remove", bytes.NewReader(blob))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("remove = %d (%s)", rec.Code, rec.Body.String())
	}
	if got := st.HomePics(); len(got) != 0 {
		t.Errorf("list after delete = %v, want empty", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("file should be deleted, stat err = %v", err)
	}
}

// Si's wipe rule: applying a settings change that moves homeShow
// away from "custom" deletes every uploaded picture (files + list)
// in the same update; staying on "custom" keeps them.
func TestHomeShowWipeOnApply(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(st, fstest.MapFS{})

	postSettings(t, srv, st, func(s *Settings) { s.HomeShow = "custom" })
	_, pics, _ := uploadPic(t, srv, "p.png", smallPNG(t))
	if len(pics) != 1 {
		t.Fatalf("pics = %v", pics)
	}
	path := st.HomePicPath(pics[0])

	// custom → custom (an unrelated settings save) keeps the picture.
	postSettings(t, srv, st, func(s *Settings) { s.HomeShow = "custom"; s.PlayRate = 1.5 })
	if got := st.HomePics(); len(got) != 1 {
		t.Fatalf("custom→custom should keep pics, got %v", got)
	}

	// custom → hot wipes.
	postSettings(t, srv, st, func(s *Settings) { s.HomeShow = "hot" })
	if got := st.HomePics(); len(got) != 0 {
		t.Errorf("custom→hot should wipe the list, got %v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("custom→hot should delete the file, stat err = %v", err)
	}

	// custom → none wipes too.
	postSettings(t, srv, st, func(s *Settings) { s.HomeShow = "custom" })
	_, pics, _ = uploadPic(t, srv, "p.png", smallPNG(t))
	if len(pics) != 1 {
		t.Fatalf("pics = %v", pics)
	}
	path = st.HomePicPath(pics[0])
	postSettings(t, srv, st, func(s *Settings) { s.HomeShow = "none" })
	if got := st.HomePics(); len(got) != 0 {
		t.Errorf("custom→none should wipe the list, got %v", got)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("custom→none should delete the file, stat err = %v", err)
	}
}

// Startup reconciliation: list entries whose files vanished drop
// out, orphan files in the directory are deleted.
func TestHomePicPruneOnStartup(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	nameA, err := st.AddHomePic(smallPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	nameB, err := st.AddHomePic(smallPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	// A's file vanishes; an orphan file appears.
	if err := os.Remove(st.HomePicPath(nameA)); err != nil {
		t.Fatal(err)
	}
	orphan := filepath.Join(filepath.Dir(st.HomePicPath(nameB)), "hp-orphan.jpg")
	if err := os.WriteFile(orphan, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	st2, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	got := st2.HomePics()
	if len(got) != 1 || got[0] != nameB {
		t.Errorf("after prune, pics = %v, want [%s]", got, nameB)
	}
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Errorf("orphan file should be deleted, stat err = %v", err)
	}
	if _, err := os.Stat(st2.HomePicPath(nameB)); err != nil {
		t.Errorf("kept picture's file should still exist: %v", err)
	}
}
