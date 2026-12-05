package app

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// ProxyHandler serves /proxy?url=...&referer=...
//
// It fetches the target with a browser-like UA (and the given Referer, or
// the target's origin by default), streams the body back, and — when the
// target is an HLS playlist — rewrites all URIs through /proxy so segments
// and keys load despite CORS / anti-leech rules on the CDN side.
type ProxyHandler struct {
	client *http.Client
}

func NewProxyHandler() *ProxyHandler {
	tr := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ResponseHeaderTimeout: 20 * time.Second,
		MaxIdleConns:          32,
	}
	return &ProxyHandler{client: &http.Client{Transport: tr}}
}

func originOf(u *url.URL) string {
	return u.Scheme + "://" + u.Host + "/"
}

func (p *ProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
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

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, raw, nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Referer", referer)
	req.Header.Set("Accept", "*/*")
	if rng := r.Header.Get("Range"); rng != "" {
		req.Header.Set("Range", rng)
	}

	resp, err := p.client.Do(req)
	if err != nil {
		http.Error(w, "upstream: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	finalURL := resp.Request.URL
	ct := resp.Header.Get("Content-Type")

	// Peek at the body to detect playlists served with a wrong Content-Type.
	br := bufio.NewReader(resp.Body)
	peek, _ := br.Peek(512)

	if IsM3U8(ct, finalURL, peek) {
		body, err := io.ReadAll(io.LimitReader(br, 16<<20))
		if err != nil {
			http.Error(w, "read playlist failed", http.StatusBadGateway)
			return
		}
		rewritten := RewriteM3U8(string(body), finalURL)
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, rewritten)
		return
	}

	for _, h := range []string{"Content-Type", "Content-Length", "Accept-Ranges", "Content-Range", "Cache-Control", "Expires", "Last-Modified", "ETag"} {
		if v := resp.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.CopyBuffer(w, br, make([]byte, 64<<10))
}
