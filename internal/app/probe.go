package app

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ProbeHandler serves /api/probe?url=...
//
// It answers one narrow question for the frontend: "does this play URL
// look alive right now?" CMS play lines are unreliable — the first line
// of a video is often a dead CDN while a later line works — so the UI
// probes every line's first episode, demotes the dead ones and defaults
// to a working line. The probe is advisory only: it reads at most ~4KB
// and never blocks playback.
//
// ok=true requires HTTP 200 AND one of:
//   - Content-Type mentions mpegurl (a real HLS playlist), or
//   - the body starts with #EXTM3U (playlist served with a wrong type), or
//   - the body is a non-empty HTML page (some lines are player pages;
//     reachable counts as alive).
//
// Everything else — connection error, timeout, HTTP >= 400, empty or
// unrecognisable body — is ok=false.
type ProbeHandler struct {
	client  *http.Client
	timeout time.Duration
}

func NewProbeHandler() *ProbeHandler {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   5 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 5 * time.Second,
		MaxIdleConns:          16,
	}
	return &ProbeHandler{
		client:  &http.Client{Transport: tr},
		timeout: 5 * time.Second,
	}
}

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// classifyProbe decides whether a fetched response looks like a live
// play target. See ProbeHandler's doc comment for the rules.
func classifyProbe(status int, contentType string, body []byte) bool {
	if status != http.StatusOK {
		return false
	}
	if len(body) == 0 {
		return false
	}
	if strings.Contains(strings.ToLower(contentType), "mpegurl") {
		return true
	}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(body, utf8BOM))
	if bytes.HasPrefix(trimmed, []byte("#EXTM3U")) {
		return true
	}
	lower := strings.ToLower(string(trimmed))
	if strings.Contains(strings.ToLower(contentType), "text/html") ||
		strings.HasPrefix(lower, "<!doctype") || strings.HasPrefix(lower, "<html") {
		return true
	}
	return false
}

func (p *ProbeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	raw := r.URL.Query().Get("url")
	if raw == "" {
		http.Error(w, "missing url", http.StatusBadRequest)
		return
	}
	target, err := url.Parse(raw)
	if err != nil || (target.Scheme != "http" && target.Scheme != "https") || target.Host == "" {
		http.Error(w, "bad url", http.StatusBadRequest)
		return
	}
	referer := r.URL.Query().Get("referer")
	if referer == "" {
		referer = originOf(target)
	}

	ctx, cancel := context.WithTimeout(r.Context(), p.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	// Same header logic as the proxy: browser UA + Referer.
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Referer", referer)
	req.Header.Set("Accept", "*/*")

	start := time.Now()
	ok := false
	resp, err := p.client.Do(req)
	if err == nil {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		ok = classifyProbe(resp.StatusCode, resp.Header.Get("Content-Type"), body)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok": ok,
		"ms": time.Since(start).Milliseconds(),
	})
}
