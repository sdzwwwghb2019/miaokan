package app

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// FIX 3: every per-source search outcome must map to a short status —
// ok / empty / fail — and the JSON handed to the UI must never contain
// raw error text.
func TestAggregateSearchStatusMapping(t *testing.T) {
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":1,"page":1,"pagecount":1,"total":1,"list":[{"vod_id":7,"vod_name":"测试片","vod_pic":"","type_name":"电影"}]}`))
	}))
	defer good.Close()
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":1,"page":1,"pagecount":0,"total":0,"list":[]}`))
	}))
	defer empty.Close()
	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer broken.Close()

	sources := []Source{
		{Name: "好源", URL: good.URL, Kind: "vod", Enabled: true},
		{Name: "空源", URL: empty.URL, Kind: "vod", Enabled: true},
		{Name: "坏源", URL: broken.URL, Kind: "vod", Enabled: true},
	}
	groups, _ := NewCMSClient().AggregateSearch(context.Background(), sources, "测试", 5*time.Second, nil)
	if len(groups) != 3 {
		t.Fatalf("应有 3 组结果，得到 %d", len(groups))
	}
	want := []string{"ok", "empty", "fail"}
	for i, g := range groups {
		if g.Status != want[i] {
			t.Errorf("第 %d 组状态应为 %q，得到 %q", i, want[i], g.Status)
		}
	}
	blob, err := json.Marshal(groups)
	if err != nil {
		t.Fatal(err)
	}
	s := string(blob)
	if strings.Contains(s, "error") || strings.Contains(s, "HTTP 500") {
		t.Fatalf("给前端的 JSON 里混进了原始错误信息: %s", s)
	}
}
