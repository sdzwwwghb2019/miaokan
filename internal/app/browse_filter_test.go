package app

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func mockPages(pages [][]VodItem) browseFetchFunc {
	return func(ctx context.Context, pg int) (*cmsListResponse, error) {
		if pg < 1 || pg > len(pages) {
			return &cmsListResponse{Code: 1, Page: pg, PageCount: len(pages), List: []VodItem{}}, nil
		}
		return &cmsListResponse{Code: 1, Page: pg, PageCount: len(pages), Total: 999, List: pages[pg-1]}, nil
	}
}

func item(id int, typ, class, year, area, lang string, hits, score float64) VodItem {
	return VodItem{
		ID: flexID(fmt.Sprint(id)), Name: fmt.Sprintf("片%d", id),
		TypeName: typ, Class: class, Year: year, Area: area, Lang: lang,
		Hits: flexFloat(hits), Score: flexFloat(score),
	}
}

func TestBrowseHideShortInAll(t *testing.T) {
	pages := [][]VodItem{{
		item(1, "漫剧", "漫剧", "2026", "大陆", "国语", 0, 0),
		item(2, "电影", "动作", "2025", "美国", "英语", 0, 0),
		item(3, "微短剧", "", "2026", "大陆", "国语", 0, 0),
	}}
	res, err := scanBrowse(context.Background(), mockPages(pages), 1, browseFilter{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 || res.Items[0].ID.String() != "2" {
		t.Fatalf("want only movie, got %+v", res.Items)
	}
	if res.HasMore {
		t.Fatal("single page source should be exhausted")
	}
}

func TestBrowseFilterScanCursorDedupe(t *testing.T) {
	// 3 pages, matches sparse; duplicate id across pages.
	p1 := []VodItem{item(1, "电影", "喜剧", "2024", "大陆", "国语", 5, 7)}
	p2 := []VodItem{item(1, "电影", "喜剧", "2024", "大陆", "国语", 5, 7),
		item(2, "电影", "喜剧", "2023", "香港", "粤语", 9, 8)}
	p3 := []VodItem{item(3, "电影", "喜剧", "2024", "大陆", "国语", 1, 6)}
	f := browseFilter{Year: "2024", Area: "大陆"}
	res, err := scanBrowse(context.Background(), mockPages([][]VodItem{p1, p2, p3}), 1, f, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 2 {
		t.Fatalf("want 2 deduped matches, got %d", len(res.Items))
	}
	if res.Scanned != 3 || res.HasMore {
		t.Fatalf("scanned=%d hasMore=%v", res.Scanned, res.HasMore)
	}
}

func TestBrowseOlderYearAndGenre(t *testing.T) {
	pages := [][]VodItem{{
		item(1, "电影", "科幻,冒险", "2010", "美国", "英语", 0, 0),
		item(2, "电影", "科幻", "2024", "美国", "英语", 0, 0),
		item(3, "电影", "喜剧", "2001", "美国", "英语", 0, 0),
	}}
	res, _ := scanBrowse(context.Background(), mockPages(pages), 1,
		browseFilter{Year: "older:2016", Genre: "科幻"}, false)
	if len(res.Items) != 1 || res.Items[0].ID.String() != "1" {
		t.Fatalf("got %+v", res.Items)
	}
}

func TestBrowseSortHotScoreAndAvail(t *testing.T) {
	pages := [][]VodItem{{
		item(1, "电影", "动作", "2025", "美国", "英语", 10, 9.1),
		item(2, "电影", "动作", "2025", "美国", "英语", 99, 6.0),
		item(3, "电影", "动作", "2025", "美国", "英语", 50, 8.0),
	}}
	res, _ := scanBrowse(context.Background(), mockPages(pages), 1, browseFilter{Sort: "hot"}, false)
	if res.Items[0].ID.String() != "2" || !res.SortAvail["hot"] || !res.SortAvail["score"] {
		t.Fatalf("hot sort/avail wrong: %+v %v", res.Items[0], res.SortAvail)
	}
	res, _ = scanBrowse(context.Background(), mockPages(pages), 1, browseFilter{Sort: "score"}, false)
	if res.Items[0].ID.String() != "1" {
		t.Fatalf("score sort wrong: %+v", res.Items[0])
	}
	// No hits/score fields: availability must report false.
	bare := [][]VodItem{{item(1, "电影", "动作", "2025", "美国", "英语", 0, 0)}}
	res, _ = scanBrowse(context.Background(), mockPages(bare), 1, browseFilter{Sort: "hot"}, false)
	if res.SortAvail["hot"] || res.SortAvail["score"] {
		t.Fatalf("avail should be false: %v", res.SortAvail)
	}
}

func TestBrowseScanCapAndCursor(t *testing.T) {
	// 20 pages, one match per page, filter year: latest stops at
	// target or cap; here matches < target so cap of 10 pages hits.
	pages := make([][]VodItem, 20)
	for i := range pages {
		pages[i] = []VodItem{item(i+1, "电影", "动作", "2020", "美国", "英语", 0, 0)}
	}
	res, err := scanBrowse(context.Background(), mockPages(pages), 1, browseFilter{Year: "2020"}, false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Scanned != browseScanMaxPages || !res.HasMore || res.NextPg != 11 {
		t.Fatalf("scanned=%d next=%d hasMore=%v", res.Scanned, res.NextPg, res.HasMore)
	}
	// Resume from cursor: next chunk, no overlap with first.
	res2, _ := scanBrowse(context.Background(), mockPages(pages), res.NextPg, browseFilter{Year: "2020"}, false)
	if len(res2.Items) == 0 || res2.Items[0].ID.String() != "11" {
		t.Fatalf("cursor resume wrong: %+v", res2.Items)
	}
}

func TestVodItemFlexNumericFields(t *testing.T) {
	var it VodItem
	err := json.Unmarshal([]byte(`{"vod_id":1,"vod_class":"动作,科幻","vod_hits":"1234","vod_score":"8.5"}`), &it)
	if err != nil {
		t.Fatal(err)
	}
	if it.Class != "动作,科幻" || it.Hits != 1234 || it.Score != 8.5 {
		t.Fatalf("parsed wrong: %+v", it)
	}
	err = json.Unmarshal([]byte(`{"vod_id":2,"vod_hits":null,"vod_score":""}`), &it)
	if err != nil || it.Hits != 0 || it.Score != 0 {
		t.Fatalf("missing fields must tolerate: %v %+v", err, it)
	}
}
