package app

import (
	"net/url"
	"strings"
	"testing"
)

func mustURL(t *testing.T, s string) *url.URL {
	t.Helper()
	u, err := url.Parse(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func proxyTarget(t *testing.T, proxyURL string) string {
	t.Helper()
	u, err := url.Parse(proxyURL)
	if err != nil {
		t.Fatalf("proxy url 不合法: %v (%s)", err, proxyURL)
	}
	return u.Query().Get("url")
}

func TestRewriteM3U8MediaPlaylist(t *testing.T) {
	base := mustURL(t, "https://cdn.example.com/vod/abc/index.m3u8")
	in := "#EXTM3U\n" +
		"#EXT-X-VERSION:3\n" +
		"#EXT-X-TARGETDURATION:10\n" +
		"#EXT-X-KEY:METHOD=AES-128,URI=\"key.key\",IV=0x1234\n" +
		"#EXTINF:9.8,\nseg1.ts\n" +
		"#EXTINF:9.8,\n/sub/seg2.ts\n" +
		"#EXTINF:9.8,\nhttps://other.example.com/x/seg3.ts?tok=1\n" +
		"#EXT-X-ENDLIST\n"
	out := RewriteM3U8(in, base)
	lines := strings.Split(out, "\n")

	// key URI rewritten and resolved against the playlist dir
	if !strings.Contains(out, `URI="/proxy?`) {
		t.Fatalf("key URI 没有被重写:\n%s", out)
	}
	keyLine := ""
	segTargets := []string{}
	for _, ln := range lines {
		if strings.Contains(ln, `URI="`) {
			keyLine = ln
		}
		if strings.HasPrefix(ln, "/proxy?") {
			segTargets = append(segTargets, proxyTarget(t, ln))
		}
	}
	inner := keyLine[strings.Index(keyLine, `URI="`)+5:]
	inner = inner[:strings.Index(inner, `"`)]
	if got := proxyTarget(t, inner); got != "https://cdn.example.com/vod/abc/key.key" {
		t.Fatalf("key 目标地址不对: %s", got)
	}
	want := []string{
		"https://cdn.example.com/vod/abc/seg1.ts",
		"https://cdn.example.com/sub/seg2.ts",
		"https://other.example.com/x/seg3.ts?tok=1",
	}
	if len(segTargets) != len(want) {
		t.Fatalf("分片重写数量不对: got %v", segTargets)
	}
	for i := range want {
		if segTargets[i] != want[i] {
			t.Errorf("分片 %d: got %s want %s", i, segTargets[i], want[i])
		}
	}
	if !strings.Contains(out, "#EXT-X-ENDLIST") {
		t.Error("非 URI 行被改动了")
	}
}

func TestRewriteM3U8VariantPlaylist(t *testing.T) {
	base := mustURL(t, "https://cdn.example.com/live/master.m3u8")
	in := "#EXTM3U\n" +
		"#EXT-X-MEDIA:TYPE=AUDIO,GROUP-ID=\"aud\",URI=\"audio/main.m3u8\"\n" +
		"#EXT-X-STREAM-INF:BANDWIDTH=800000\n" +
		"low/index.m3u8\n"
	out := RewriteM3U8(in, base)
	if !strings.Contains(out, "audio%2Fmain.m3u8") && !strings.Contains(out, "audio/main.m3u8") {
		// target is url-escaped inside the proxy param; decode to check
	}
	found := map[string]bool{}
	for _, ln := range strings.Split(out, "\n") {
		if strings.HasPrefix(ln, "/proxy?") {
			found[proxyTarget(t, ln)] = true
		}
		if strings.Contains(ln, `URI="/proxy?`) {
			inner := ln[strings.Index(ln, `URI="`)+5:]
			inner = inner[:strings.Index(inner, `"`)]
			found[proxyTarget(t, inner)] = true
		}
	}
	for _, want := range []string{
		"https://cdn.example.com/live/audio/main.m3u8",
		"https://cdn.example.com/live/low/index.m3u8",
	} {
		if !found[want] {
			t.Errorf("变体/音频轨道没有被正确重写, 缺少 %s\n输出:\n%s", want, out)
		}
	}
}

func TestIsM3U8(t *testing.T) {
	u := mustURL(t, "https://x.example.com/a/b.m3u8")
	if !IsM3U8("application/vnd.apple.mpegurl", u, nil) {
		t.Error("content-type 判定失败")
	}
	u2 := mustURL(t, "https://x.example.com/play")
	if !IsM3U8("text/plain", u2, []byte("#EXTM3U\n#EXTINF:1,\na.ts")) {
		t.Error("魔数判定失败")
	}
	if IsM3U8("video/mp2t", u2, []byte{0x47, 0x40}) {
		t.Error("ts 分片被误判为播放列表")
	}
}
