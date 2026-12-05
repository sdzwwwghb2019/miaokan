package app

import (
	"net/url"
	"regexp"
	"strings"
)

var uriAttrRe = regexp.MustCompile(`URI="([^"]*)"`)

// proxyURLFor builds a /proxy URL for an absolute target URL. The referer
// carried along is the playlist that referenced the target, which is what
// most anti-leech checks expect.
func proxyURLFor(target, referer string) string {
	v := url.Values{}
	v.Set("url", target)
	if referer != "" {
		v.Set("referer", referer)
	}
	return "/proxy?" + v.Encode()
}

func resolveRef(base *url.URL, ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", false
	}
	u, err := base.Parse(ref)
	if err != nil {
		return "", false
	}
	return u.String(), true
}

// RewriteM3U8 rewrites every URI in an HLS playlist (segment lines, variant
// lines, and URI="..." attributes such as #EXT-X-KEY / #EXT-X-MEDIA /
// #EXT-X-MAP) so playback traffic flows through the local /proxy endpoint.
func RewriteM3U8(body string, base *url.URL) string {
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "#") {
			if strings.Contains(trimmed, `URI="`) {
				lines[i] = uriAttrRe.ReplaceAllStringFunc(line, func(m string) string {
					sub := uriAttrRe.FindStringSubmatch(m)
					if len(sub) != 2 {
						return m
					}
					abs, ok := resolveRef(base, sub[1])
					if !ok {
						return m
					}
					return `URI="` + proxyURLFor(abs, base.String()) + `"`
				})
			}
			continue
		}
		// Plain URI line (segment or variant playlist).
		if abs, ok := resolveRef(base, trimmed); ok {
			lines[i] = proxyURLFor(abs, base.String())
		}
	}
	return strings.Join(lines, "\n")
}

// IsM3U8 reports whether a response looks like an HLS playlist.
func IsM3U8(contentType string, u *url.URL, firstBytes []byte) bool {
	ct := strings.ToLower(contentType)
	if strings.Contains(ct, "mpegurl") {
		return true
	}
	if strings.HasSuffix(strings.ToLower(u.Path), ".m3u8") {
		return true
	}
	return strings.HasPrefix(strings.TrimSpace(string(firstBytes)), "#EXTM3U")
}
