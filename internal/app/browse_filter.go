package app

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Category browsing filters (2026-12-16, friend feedback vs competitor
// apps): year / area / language / genre rows plus latest/hot/score
// sorting. CMS source APIs do not filter server-side, so the backend
// scans source pages locally and filters. The scan is bounded
// (browseScanMaxPages) and returns a cursor (next source page) so the
// frontend can load more without re-scanning or duplicating items.
//
// The unfiltered "全部" view additionally hides 短剧/漫剧/微短剧:
// sources batch-import them and their fresh timestamps flood page 1
// (Si screenshot 2026-12-16). Explicitly opening a 短剧 category or
// searching still shows them.

const (
	browseTargetItems  = 24 // stop scanning once a screenful is collected
	browseScanMaxPages = 10 // hard cap per request
	browseScanBatch    = 3  // pages fetched concurrently per batch
	browseCacheTTL     = 90 * time.Second
)

type browseFilter struct {
	Year  string // "2026" exact, or "older:2016" meaning <= 2016
	Area  string
	Lang  string
	Genre string
	Sort  string // "" / "latest" / "hot" / "score"
}

func (f browseFilter) active() bool {
	return f.Year != "" || f.Area != "" || f.Lang != "" || f.Genre != "" ||
		f.Sort == "hot" || f.Sort == "score"
}

func isShortDrama(it VodItem) bool {
	s := it.TypeName + " " + it.Class
	return strings.Contains(s, "短剧") || strings.Contains(s, "漫剧")
}

func itemYear(it VodItem) int {
	y := strings.TrimSpace(it.Year)
	if len(y) >= 4 {
		if n, err := strconv.Atoi(y[:4]); err == nil {
			return n
		}
	}
	return 0
}

func (f browseFilter) match(it VodItem, hideShort bool) bool {
	if hideShort && isShortDrama(it) {
		return false
	}
	if f.Year != "" {
		y := itemYear(it)
		if strings.HasPrefix(f.Year, "older:") {
			cut, _ := strconv.Atoi(strings.TrimPrefix(f.Year, "older:"))
			if y == 0 || (cut > 0 && y > cut) {
				return false
			}
		} else if strconv.Itoa(y) != f.Year {
			return false
		}
	}
	if f.Area != "" && !strings.Contains(it.Area, f.Area) {
		return false
	}
	if f.Lang != "" && !strings.Contains(it.Lang, f.Lang) {
		return false
	}
	if f.Genre != "" && !strings.Contains(it.Class+" "+it.TypeName, f.Genre) {
		return false
	}
	return true
}

type browseResult struct {
	Items     []VodItem       `json:"items"`
	Page      int             `json:"page"` // first source page scanned
	PageCount int             `json:"pagecount"`
	Total     int             `json:"total"`
	NextPg    int             `json:"nextPg"` // cursor for load-more; 0 = no more
	HasMore   bool            `json:"hasMore"`
	Scanned   int             `json:"scanned"` // source pages scanned this request
	Filtered  bool            `json:"filtered"`
	SortAvail map[string]bool `json:"sortAvail"` // hot/score fields present in pool
}

type browseFetchFunc func(ctx context.Context, page int) (*cmsListResponse, error)

// scanBrowse fetches source pages from startPg, filtering locally.
// hideShort applies only to the unfiltered-category (全部) view.
// Sorting by hot/score scans the full page budget and ranks the pool;
// latest stops as soon as a screenful is collected.
func scanBrowse(ctx context.Context, fetch browseFetchFunc, startPg int, f browseFilter, hideShort bool) (*browseResult, error) {
	return scanBrowseCap(ctx, fetch, startPg, f, hideShort, browseScanMaxPages)
}

// scanBrowseCap is scanBrowse with an explicit page budget; channel
// browsing passes a smaller round budget because each round fans out
// to several category fetches (see channelMaxRounds).
func scanBrowseCap(ctx context.Context, fetch browseFetchFunc, startPg int, f browseFilter, hideShort bool, maxPages int) (*browseResult, error) {
	if startPg < 1 {
		startPg = 1
	}
	res := &browseResult{
		Items: []VodItem{}, Page: startPg, Filtered: f.active() || hideShort,
		SortAvail: map[string]bool{"hot": false, "score": false},
	}
	seen := map[string]bool{}
	pool := []VodItem{}
	page := startPg
	exhausted := false
	for res.Scanned < maxPages && !exhausted {
		batch := browseScanBatch
		if rem := maxPages - res.Scanned; batch > rem {
			batch = rem
		}
		if res.PageCount > 0 {
			if rem := res.PageCount - page + 1; batch > rem {
				batch = rem
			}
		}
		if batch <= 0 {
			exhausted = true
			break
		}
		type outcome struct {
			resp *cmsListResponse
			err  error
		}
		outs := make([]outcome, batch)
		var wg sync.WaitGroup
		for i := 0; i < batch; i++ {
			wg.Add(1)
			go func(i, pg int) {
				defer wg.Done()
				outs[i].resp, outs[i].err = fetch(ctx, pg)
			}(i, page+i)
		}
		wg.Wait()
		stop := false
		processed := 0
		for i, o := range outs {
			pg := page + i
			if o.err != nil || o.resp == nil {
				if res.Scanned == 0 && len(pool) == 0 {
					if o.err != nil {
						return nil, o.err
					}
					return nil, errBrowseEmpty
				}
				exhausted = true // partial results beat an error page
				stop = true
				break
			}
			res.Scanned++
			processed++
			if o.resp.PageCount > 0 {
				res.PageCount = o.resp.PageCount
			}
			if o.resp.Total > 0 {
				res.Total = o.resp.Total
			}
			for _, it := range o.resp.List {
				if it.Hits > 0 {
					res.SortAvail["hot"] = true
				}
				if it.Score > 0 {
					res.SortAvail["score"] = true
				}
				id := it.ID.String()
				if id != "" && seen[id] {
					continue
				}
				if id != "" {
					seen[id] = true
				}
				if f.match(it, hideShort) {
					pool = append(pool, it)
				}
			}
			if len(o.resp.List) == 0 || (res.PageCount > 0 && pg >= res.PageCount) {
				exhausted = true
				stop = true
				break
			}
			// Latest order: a screenful is enough. Hot/score keep
			// scanning the full budget so the pool ranking means more.
			if f.Sort != "hot" && f.Sort != "score" && len(pool) >= browseTargetItems {
				stop = true
				break
			}
		}
		page += processed
		if processed == 0 {
			exhausted = true
			break
		}
		if stop {
			break
		}
	}
	res.NextPg = page
	if exhausted || (res.PageCount > 0 && page > res.PageCount) {
		res.NextPg = 0
	}
	res.HasMore = res.NextPg > 0
	switch f.Sort {
	case "hot":
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].Hits > pool[j].Hits })
	case "score":
		sort.SliceStable(pool, func(i, j int) bool { return pool[i].Score > pool[j].Score })
	}
	if (f.Sort == "hot" || f.Sort == "score") && len(pool) > browseTargetItems {
		pool = pool[:browseTargetItems]
	}
	res.Items = pool
	return res, nil
}

var errBrowseEmpty = &browseError{"这一页没拉到，待会儿再试试"}

type browseError struct{ msg string }

func (e *browseError) Error() string { return e.msg }
