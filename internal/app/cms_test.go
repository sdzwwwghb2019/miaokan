package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParsePlayLines(t *testing.T) {
	from := "线路A$$$线路B"
	raw := "第1集$https://a/1.m3u8#第2集$https://a/2.m3u8$$$正片$https://b/1.m3u8"
	lines := ParsePlayLines(from, raw)
	if len(lines) != 2 {
		t.Fatalf("线路数不对: %d", len(lines))
	}
	if lines[0].From != "线路A" || len(lines[0].Episodes) != 2 {
		t.Fatalf("第一条线路不对: %+v", lines[0])
	}
	if lines[0].Episodes[1].Name != "第2集" || lines[0].Episodes[1].URL != "https://a/2.m3u8" {
		t.Fatalf("集数解析不对: %+v", lines[0].Episodes[1])
	}
	if lines[1].From != "线路B" || lines[1].Episodes[0].URL != "https://b/1.m3u8" {
		t.Fatalf("第二条线路不对: %+v", lines[1])
	}
	// URL 里带 $ 的情况：只在第一个 $ 处切分
	lines = ParsePlayLines("", "EP1$https://a/x.m3u8?sign=a$b")
	if len(lines) != 1 || lines[0].Episodes[0].URL != "https://a/x.m3u8?sign=a$b" {
		t.Fatalf("带 $ 的 URL 解析不对: %+v", lines)
	}
}

func TestFetchSubscriptionShapes(t *testing.T) {
	cases := map[string]string{
		"object": `{"name":"我的订阅","sources":[{"name":"源一","url":"https://a.example.com/api.php/provide/vod/"},{"name":"源二","url":"https://b.example.com/api.php/provide/vod/"}]}`,
		"array":  `[{"name":"源一","url":"https://a.example.com/api.php/provide/vod/"}]`,
		"noname": `{"sources":[{"url":"https://a.example.com/api.php/provide/vod/"}]}`,
	}
	for label, body := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(body))
		}))
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, sources, err := NewCMSClient().FetchSubscription(ctx, srv.URL, "vod")
		cancel()
		srv.Close()
		if err != nil {
			t.Errorf("%s: %v", label, err)
			continue
		}
		if len(sources) == 0 || sources[0].URL == "" || sources[0].Name == "" {
			t.Errorf("%s: 解析结果不对: %+v", label, sources)
		}
		if sources[0].Kind != "vod" || !sources[0].Enabled {
			t.Errorf("%s: kind/enabled 不对: %+v", label, sources[0])
		}
	}
}

func TestStoreSeedRestoreReset(t *testing.T) {
	// 用临时 XDG 配置目录隔离
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	st, err := OpenStore()
	if err != nil {
		t.Fatal(err)
	}
	if !st.DefaultState() {
		t.Fatal("首次运行应自带默认订阅")
	}
	if len(st.Snapshot().Sources) == 0 {
		t.Fatal("首次运行应自带种子源")
	}
	if err := st.ResetAllSources(); err != nil {
		t.Fatal(err)
	}
	if st.HasAnySources() {
		t.Fatal("重置后应为全空")
	}
	if st.DefaultState() {
		t.Fatal("重置后默认订阅应不在")
	}
	if err := st.RestoreDefault(); err != nil {
		t.Fatal(err)
	}
	if !st.DefaultState() || !st.HasAnySources() {
		t.Fatal("恢复默认后应回到种子状态")
	}
	// 恢复默认不能动用户的自定义源
	if err := st.AddCustomSourceChecked("我的源", "https://me.example.com/api.php/provide/vod/", "vod"); err != nil {
		t.Fatal(err)
	}
	if err := st.ResetAllSources(); err != nil {
		t.Fatal(err)
	}
	if err := st.RestoreDefault(); err != nil {
		t.Fatal(err)
	}
	for _, s := range st.Snapshot().Sources {
		if s.Custom {
			t.Fatal("重置后自定义源不应存在")
		}
	}
}
