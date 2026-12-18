package app

import (
	"context"
	"strings"
	"sync"
)

// Channel navigation (2026-12-16, 厂长资源形态学习第一批): the browse
// page leads with unified channels （最新/电影/国产剧/美剧/韩剧/日剧/
// 番剧/综艺） instead of each source's raw category wall. Source
// category names differ per source, so categories are mapped to
// channels by keyword here — one place, backend only; the frontend
// just renders the availability this file computes. A channel may
// cover several source categories; browsing it merges their pages
// (round-robin interleave, dedupe by vod_id in scanBrowse).
//
// 短剧/漫剧 categories map to no channel: channels are the clean
// front door, short drama stays reachable via 更多分类 long-tail tags
// and search, same stance as the 全部 hide-short rule.

type channelDef struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

var channelDefs = []channelDef{
	{"latest", "最新"},
	{"movie", "电影"},
	{"cn", "国产剧"},
	{"us", "美剧"},
	{"kr", "韩剧"},
	{"jp", "日剧"},
	{"anime", "番剧"},
	{"variety", "综艺"},
}

func validChannel(key string) bool {
	for _, c := range channelDefs {
		if c.Key == key {
			return true
		}
	}
	return false
}

// channelOf maps one source category name to a channel key, "" for
// long-tail categories that belong to no channel. Order matters:
// anime/variety/drama-region win over the movie "…片" suffix so
// 动画片 is 番剧 not 电影 and 韩国伦理 stays out of 韩剧.
func channelOf(catName string) string {
	n := strings.TrimSpace(catName)
	if n == "" || strings.Contains(n, "短剧") || strings.Contains(n, "漫剧") {
		return ""
	}
	// 动漫 first: 国产动漫/日韩动漫 must not land in 国产剧/韩剧.
	if containsAny(n, "动漫", "动画", "番剧") {
		return "anime"
	}
	if containsAny(n, "综艺", "真人秀") {
		return "variety"
	}
	// Drama by region. 伦理/电影/片 categories are movies even when
	// they carry a region word （韩国伦理、欧美电影）.
	if !containsAny(n, "伦理", "电影") {
		switch {
		case containsAny(n, "国产剧", "大陆剧", "内地剧", "国产电视剧"):
			return "cn"
		case containsAny(n, "美剧", "美国剧", "欧美剧"):
			return "us"
		case containsAny(n, "韩剧", "韩国剧"):
			return "kr"
		case containsAny(n, "日剧", "日本剧"):
			return "jp"
		}
	}
	// Movies: explicit 电影/电影片 plus genre …片 categories
	// （动作片/喜剧片/邵氏电影/Netflix电影…), minus non-movie …片.
	if containsAny(n, "电影", "伦理") {
		return "movie"
	}
	if strings.HasSuffix(n, "片") && !strings.Contains(n, "预告") {
		return "movie"
	}
	return ""
}

func containsAny(s string, subs ...string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}

// channelAvailability is what /api/categories hands the frontend:
// every channel with whether this source can fill it and how many
// source categories feed it. 最新 is always available (whole-source
// latest view).
type channelAvailability struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Available bool   `json:"available"`
	Cats      int    `json:"cats"`
}

func channelsFor(cats []Category) []channelAvailability {
	counts := map[string]int{}
	for _, c := range cats {
		if k := channelOf(c.Name); k != "" {
			counts[k]++
		}
	}
	out := make([]channelAvailability, 0, len(channelDefs))
	for _, d := range channelDefs {
		n := counts[d.Key]
		out = append(out, channelAvailability{
			Key: d.Key, Name: d.Name,
			Available: d.Key == "latest" || n > 0,
			Cats:      n,
		})
	}
	return out
}

// channelCatIDs returns the source category ids feeding a channel,
// capped so one merged round cannot fan out unboundedly on sources
// with dozens of movie genre categories.
const channelMaxCats = 12

func channelCatIDs(cats []Category, channel string) []string {
	ids := []string{}
	for _, c := range cats {
		if channelOf(c.Name) == channel {
			ids = append(ids, c.ID.String())
			if len(ids) >= channelMaxCats {
				break
			}
		}
	}
	return ids
}

// channelMaxRounds bounds total fetches per request: rounds ×
// categories stays around the single-category scan budget.
func channelMaxRounds(numCats int) int {
	if numCats <= 1 {
		return browseScanMaxPages
	}
	r := 24 / numCats
	if r < 2 {
		r = 2
	}
	if r > browseScanMaxPages {
		r = browseScanMaxPages
	}
	return r
}

// channelFetch adapts multi-category browsing to scanBrowse's
// page-fetch shape: one "page" is one round — page N of every mapped
// category fetched concurrently and interleaved round-robin so the
// merged list mixes categories instead of stacking one category's
// whole page first. Each category list is update-ordered, so the
// interleave approximates a merged latest order. A category that
// errors or runs out just contributes nothing that round; only a
// round where every category fails is an error.
func channelFetch(list func(ctx context.Context, typeID string, pg int) (*cmsListResponse, error), catIDs []string) browseFetchFunc {
	return func(ctx context.Context, pg int) (*cmsListResponse, error) {
		type outcome struct {
			resp *cmsListResponse
			err  error
		}
		outs := make([]outcome, len(catIDs))
		var wg sync.WaitGroup
		for i, id := range catIDs {
			wg.Add(1)
			go func(i int, id string) {
				defer wg.Done()
				outs[i].resp, outs[i].err = list(ctx, id, pg)
			}(i, id)
		}
		wg.Wait()
		merged := &cmsListResponse{Code: 1, Page: pg, List: []VodItem{}}
		ok := 0
		var firstErr error
		maxLen := 0
		for _, o := range outs {
			if o.err != nil || o.resp == nil {
				if firstErr == nil {
					firstErr = o.err
				}
				continue
			}
			ok++
			if o.resp.PageCount > merged.PageCount {
				merged.PageCount = o.resp.PageCount
			}
			merged.Total += o.resp.Total
			if len(o.resp.List) > maxLen {
				maxLen = len(o.resp.List)
			}
		}
		if ok == 0 {
			if firstErr != nil {
				return nil, firstErr
			}
			return nil, errBrowseEmpty
		}
		for i := 0; i < maxLen; i++ {
			for _, o := range outs {
				if o.resp != nil && i < len(o.resp.List) {
					merged.List = append(merged.List, o.resp.List[i])
				}
			}
		}
		return merged, nil
	}
}
