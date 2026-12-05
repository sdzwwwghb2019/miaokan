package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Saved shape of a real Douban /j/search_subjects response (trimmed).
const doubanFixture = `{"subjects":[
  {"id":"36847425","title":"可能的爱","rate":"8.6","url":"https://movie.douban.com/subject/36847425/","cover":"https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2935488630.jpg","cover_x":2025,"cover_y":3000,"is_new":false,"playable":false,"episodes_info":""},
  {"id":"37168181","title":"峡湾","rate":"8.0","url":"https://movie.douban.com/subject/37168181/","cover":"https://img9.doubanio.com/view/photo/s_ratio_poster/public/p2935830446.jpg","cover_x":1080,"cover_y":1920,"is_new":false,"playable":false,"episodes_info":""},
  {"id":"999","title":"  ","rate":"","url":"","cover":""}
]}`

func TestParseDoubanSubjects(t *testing.T) {
	items, err := ParseDoubanSubjects([]byte(doubanFixture))
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("应解析出 2 条（空标题跳过），得到 %d 条", len(items))
	}
	if items[0].Title != "可能的爱" || items[0].Rate != "8.6" {
		t.Fatalf("第一条不对: %+v", items[0])
	}
	if !strings.HasPrefix(items[0].Cover, "https://img3.doubanio.com/") {
		t.Fatalf("封面地址不对: %q", items[0].Cover)
	}
	if _, err := ParseDoubanSubjects([]byte("{not json")); err == nil {
		t.Fatal("坏 JSON 应该报错")
	}
}

func TestFetchDoubanHotViaHTTP(t *testing.T) {
	var gotReferer, gotType string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotReferer = r.Header.Get("Referer")
		gotType = r.URL.Query().Get("type")
		if r.URL.Query().Get("tag") != "热门" {
			t.Errorf("tag 不对: %q", r.URL.Query().Get("tag"))
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_, _ = w.Write([]byte(doubanFixture))
	}))
	defer srv.Close()

	old := doubanSubjectsURL
	doubanSubjectsURL = srv.URL
	defer func() { doubanSubjectsURL = old }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	items, err := NewCMSClient().fetchDoubanHot(ctx, "movie", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("应拿到 2 条，得到 %d", len(items))
	}
	if gotReferer != "https://movie.douban.com/" {
		t.Fatalf("Referer 不对: %q", gotReferer)
	}
	if gotType != "movie" {
		t.Fatalf("type 不对: %q", gotType)
	}
}
