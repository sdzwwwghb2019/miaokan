package app

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func TestChannelOfMapping(t *testing.T) {
	cases := map[string]string{
		// 电影：显式 + 类型片 + 地区电影
		"电影": "movie", "电影片": "movie", "动作片": "movie",
		"喜剧片": "movie", "邵氏电影": "movie", "Netflix电影": "movie",
		"华语电影": "movie", "韩国伦理": "movie", "纪录片": "movie",
		// 剧集按地区
		"国产剧": "cn", "大陆剧": "cn", "内地剧": "cn",
		"美剧": "us", "美国剧": "us", "欧美剧": "us",
		"韩剧": "kr", "韩国剧": "kr",
		"日剧": "jp", "日本剧": "jp",
		// 番剧/综艺优先于地区与片尾
		"动漫": "anime", "动画片": "anime", "国产动漫": "anime",
		"日韩动漫": "anime", "番剧": "anime",
		"综艺": "variety", "大陆综艺": "variety", "真人秀": "variety",
		// 长尾不进频道
		"短剧": "", "漫剧": "", "微短剧": "", "预告片": "",
		"资讯": "", "公告": "", "体育赛事": "", "港台剧": "",
		"连续剧": "", "电视剧": "", "儿童儿歌": "", "": "",
	}
	for name, want := range cases {
		if got := channelOf(name); got != want {
			t.Errorf("channelOf(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestChannelsForAvailability(t *testing.T) {
	cats := []Category{
		{ID: "1", Name: "动作片"}, {ID: "2", Name: "喜剧片"},
		{ID: "3", Name: "国产剧"}, {ID: "4", Name: "短剧"},
	}
	chs := channelsFor(cats)
	byKey := map[string]channelAvailability{}
	for _, c := range chs {
		byKey[c.Key] = c
	}
	if !byKey["latest"].Available {
		t.Fatal("latest always available")
	}
	if !byKey["movie"].Available || byKey["movie"].Cats != 2 {
		t.Fatalf("movie avail/cats wrong: %+v", byKey["movie"])
	}
	if !byKey["cn"].Available || byKey["us"].Available || byKey["anime"].Available {
		t.Fatalf("availability wrong: %+v", byKey)
	}
	if ids := channelCatIDs(cats, "movie"); len(ids) != 2 {
		t.Fatalf("movie cat ids: %v", ids)
	}
}

func TestChannelMergeScanDedupeInterleave(t *testing.T) {
	// Two categories, overlapping id 2; merged round interleaves.
	data := map[string][][]VodItem{
		"a": {{item(1, "动作片", "动作", "2025", "美国", "英语", 0, 0),
			item(2, "动作片", "动作", "2025", "美国", "英语", 0, 0)}},
		"b": {{item(2, "喜剧片", "喜剧", "2025", "大陆", "国语", 0, 0),
			item(3, "喜剧片", "喜剧", "2024", "大陆", "国语", 0, 0),
			item(4, "短剧", "短剧", "2026", "大陆", "国语", 0, 0)}},
	}
	list := func(ctx context.Context, typeID string, pg int) (*cmsListResponse, error) {
		pages := data[typeID]
		if pg > len(pages) {
			return &cmsListResponse{Code: 1, Page: pg, PageCount: len(pages), List: []VodItem{}}, nil
		}
		return &cmsListResponse{Code: 1, Page: pg, PageCount: len(pages), Total: 10, List: pages[pg-1]}, nil
	}
	fetch := channelFetch(list, []string{"a", "b"})
	res, err := scanBrowseCap(context.Background(), fetch, 1, browseFilter{}, true, channelMaxRounds(2))
	if err != nil {
		t.Fatal(err)
	}
	// Interleave a1,b2,a2(dup),b3,b4(short hidden) -> 1,2,3
	got := []string{}
	for _, it := range res.Items {
		got = append(got, it.ID.String())
	}
	if fmt.Sprint(got) != "[1 2 3]" {
		t.Fatalf("merged order/dedupe/hideShort wrong: %v", got)
	}
	if res.HasMore {
		t.Fatal("both categories exhausted, should not have more")
	}
}

func TestChannelFetchPartialFailure(t *testing.T) {
	list := func(ctx context.Context, typeID string, pg int) (*cmsListResponse, error) {
		if typeID == "bad" {
			return nil, errors.New("boom")
		}
		return &cmsListResponse{Code: 1, Page: pg, PageCount: 1,
			List: []VodItem{item(1, "电影", "动作", "2025", "美国", "英语", 0, 0)}}, nil
	}
	res, err := channelFetch(list, []string{"bad", "ok"})(context.Background(), 1)
	if err != nil || len(res.List) != 1 {
		t.Fatalf("partial failure should still serve: %v %+v", err, res)
	}
	if _, err := channelFetch(list, []string{"bad"})(context.Background(), 1); err == nil {
		t.Fatal("all categories failing must error")
	}
}

func TestChannelMaxRoundsBudget(t *testing.T) {
	if channelMaxRounds(1) != browseScanMaxPages {
		t.Fatal("single category keeps full budget")
	}
	for _, n := range []int{2, 3, 6, 12} {
		if r := channelMaxRounds(n); r*n > 24 && r > 2 {
			t.Fatalf("rounds budget blown: n=%d rounds=%d", n, r)
		}
	}
}
