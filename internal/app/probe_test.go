package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// probeOnce runs the handler against a target URL and decodes the reply.
func probeOnce(t *testing.T, h *ProbeHandler, target string) (bool, int64) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/probe?url="+url.QueryEscape(target), nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("探测接口本身应返回 200，得到 %d", rec.Code)
	}
	var out struct {
		OK bool  `json:"ok"`
		Ms int64 `json:"ms"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("探测响应不是 JSON: %v", err)
	}
	return out.OK, out.Ms
}

func TestProbePlaylistOK(t *testing.T) {
	// Playlist served with the proper HLS content type.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		_, _ = w.Write([]byte("#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:4,\nseg0.ts\n"))
	}))
	defer srv.Close()
	if ok, _ := probeOnce(t, NewProbeHandler(), srv.URL+"/index.m3u8"); !ok {
		t.Error("带 mpegurl 类型的播放列表应判为可用")
	}

	// Playlist served with a wrong content type — magic bytes must win.
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:4,\nseg0.ts\n"))
	}))
	defer srv2.Close()
	if ok, _ := probeOnce(t, NewProbeHandler(), srv2.URL+"/index.m3u8"); !ok {
		t.Error("以 #EXTM3U 开头的正文应判为可用（哪怕 Content-Type 不对）")
	}
}

func TestProbeHTMLOK(t *testing.T) {
	// Some lines are player pages rather than direct playlists; a
	// reachable HTML page counts as alive.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!DOCTYPE html><html><body>player</body></html>"))
	}))
	defer srv.Close()
	if ok, _ := probeOnce(t, NewProbeHandler(), srv.URL+"/play.html"); !ok {
		t.Error("可达的 HTML 播放页应判为可用")
	}
}

func TestProbe404(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if ok, _ := probeOnce(t, NewProbeHandler(), srv.URL+"/gone.m3u8"); ok {
		t.Error("404 应判为不可用")
	}
}

func TestProbeEmptyBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
		// 200 with no body at all.
	}))
	defer srv.Close()
	if ok, _ := probeOnce(t, NewProbeHandler(), srv.URL+"/empty.m3u8"); ok {
		t.Error("空正文应判为不可用")
	}
}

func TestProbeTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // hang until the client gives up
	}))
	defer srv.Close()
	h := NewProbeHandler()
	h.timeout = 300 * time.Millisecond
	start := time.Now()
	ok, _ := probeOnce(t, h, srv.URL+"/hang.m3u8")
	if ok {
		t.Error("一直不响应的地址应判为不可用")
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Errorf("探测应在超时后及时返回，实际耗时 %v", elapsed)
	}
}

func TestProbeBadURL(t *testing.T) {
	h := NewProbeHandler()
	for _, target := range []string{"", "ftp://example.com/x.m3u8", "://nonsense"} {
		req := httptest.NewRequest(http.MethodGet, "/api/probe?url="+target, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("url=%q 应返回 400，得到 %d", target, rec.Code)
		}
	}
}
