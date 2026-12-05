package app

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

// Live smoke test against a real CMS source (360资源), run with:
//
//	LITV_LIVE=1 go test ./internal/app/ -run TestLive -v
//
// It performs a real aggregated search, opens a real detail, fetches the
// first episode's playlist through the same code path the /proxy handler
// uses, rewrites it, and verifies a rewritten segment URL actually loads.
func TestLive360(t *testing.T) {
	if os.Getenv("LITV_LIVE") != "1" {
		t.Skip("set LITV_LIVE=1 to run")
	}
	const base = "https://360zy.com/api.php/provide/vod/"
	c := NewCMSClient()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	resp, err := c.Search(ctx, base, "三体", 1)
	if err != nil {
		t.Fatalf("搜索失败: %v", err)
	}
	fmt.Printf("[live] 搜索「三体」命中 %d 条（源报告 total=%d），前 3 条:\n", len(resp.List), resp.Total)
	for i, it := range resp.List {
		if i >= 3 {
			break
		}
		fmt.Printf("  - id=%s 《%s》 %s %s\n", it.ID, it.Name, it.TypeName, it.Remarks)
	}
	if len(resp.List) == 0 {
		t.Fatal("搜索结果为空")
	}

	detail, err := c.Detail(ctx, base, resp.List[0].ID.String())
	if err != nil {
		t.Fatalf("详情失败: %v", err)
	}
	fmt.Printf("[live] 详情《%s》共 %d 条线路，第一条 %d 集\n",
		detail.Name, len(detail.Lines), len(detail.Lines[0].Episodes))
	if len(detail.Lines) == 0 || len(detail.Lines[0].Episodes) == 0 {
		t.Fatal("详情里没有可播放的集数")
	}
	epURL := detail.Lines[0].Episodes[0].URL
	fmt.Printf("[live] 第一集地址: %s\n", epURL)

	// Fetch the playlist exactly like the proxy does, then rewrite it.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, epURL, nil)
	req.Header.Set("User-Agent", browserUA)
	if u, err := url.Parse(epURL); err == nil {
		req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	}
	hresp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("拉播放列表失败: %v", err)
	}
	defer hresp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(hresp.Body, 4<<20))
	finalURL := hresp.Request.URL
	if !IsM3U8(hresp.Header.Get("Content-Type"), finalURL, body) {
		t.Fatalf("第一集不是 m3u8（status=%d ct=%s）", hresp.StatusCode, hresp.Header.Get("Content-Type"))
	}
	rewritten := RewriteM3U8(string(body), finalURL)
	var firstSeg string
	for _, ln := range strings.Split(rewritten, "\n") {
		if strings.HasPrefix(ln, "/proxy?") {
			firstSeg = ln
			break
		}
	}
	if firstSeg == "" {
		t.Fatal("重写后的播放列表里没有 /proxy 分片")
	}
	fmt.Printf("[live] 重写后第一条分片: %s\n", firstSeg)
	segAbs := proxyTarget(t, firstSeg)
	fmt.Printf("[live] 对应真实分片: %s\n", segAbs)

	sreq, _ := http.NewRequestWithContext(ctx, http.MethodGet, segAbs, nil)
	sreq.Header.Set("User-Agent", browserUA)
	sreq.Header.Set("Referer", finalURL.String())
	sresp, err := http.DefaultClient.Do(sreq)
	if err != nil {
		t.Fatalf("拉分片失败: %v", err)
	}
	defer sresp.Body.Close()
	head, _ := io.ReadAll(io.LimitReader(sresp.Body, 188))
	fmt.Printf("[live] 分片响应 status=%d, 前 %d 字节已读到\n", sresp.StatusCode, len(head))
	if sresp.StatusCode != http.StatusOK || len(head) == 0 {
		t.Fatalf("分片不可用: status=%d bytes=%d", sresp.StatusCode, len(head))
	}
}
