package app

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const browserUA = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36"

// flexID handles vod_id / type_id being either a JSON number or string.
type flexID string

func (f *flexID) UnmarshalJSON(b []byte) error {
	s := strings.Trim(string(b), `"`)
	*f = flexID(s)
	return nil
}

func (f flexID) String() string { return string(f) }

// Category is one CMS class entry.
type Category struct {
	ID   flexID `json:"type_id"`
	Name string `json:"type_name"`
}

// flexFloat handles vod_hits / vod_score being number or string.
type flexFloat float64

func (f *flexFloat) UnmarshalJSON(b []byte) error {
	v, err := strconv.ParseFloat(strings.Trim(string(b), `"`), 64)
	if err != nil {
		*f = 0
		return nil // missing/garbled numeric fields never fail a list
	}
	*f = flexFloat(v)
	return nil
}

// VodItem is one entry of a CMS list/search response.
type VodItem struct {
	ID       flexID    `json:"vod_id"`
	Name     string    `json:"vod_name"`
	Pic      string    `json:"vod_pic"`
	Remarks  string    `json:"vod_remarks"`
	TypeName string    `json:"type_name"`
	Year     string    `json:"vod_year"`
	Area     string    `json:"vod_area"`
	Lang     string    `json:"vod_lang"`
	Class    string    `json:"vod_class"`
	Hits     flexFloat `json:"vod_hits"`
	Score    flexFloat `json:"vod_score"`
	Actor    string    `json:"vod_actor"`
	Director string    `json:"vod_director"`
	Content  string    `json:"vod_content"`
	PlayFrom string    `json:"vod_play_from"`
	PlayURL  string    `json:"vod_play_url"`
	// Relevance is set by aggregated search (see search_relevance.go):
	// 1 exact, 2 prefix, 3 contains, 4 fuzzy, 0 zero-relevance junk.
	// No omitempty: tier 0 MUST reach the frontend, which holds those
	// items in reserve during progressive search — omitting it made
	// them indistinguishable from unranked items and junk leaked onto
	// the results page (test8). Elsewhere it is simply 0 and ignored.
	Relevance int `json:"relevance"`
}

// Episode is one playable entry inside a play line.
type Episode struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// PlayLine is one entry of vod_play_from with its episodes.
type PlayLine struct {
	From     string    `json:"from"`
	Episodes []Episode `json:"episodes"`
}

// VodDetail is a VodItem plus parsed play lines.
type VodDetail struct {
	VodItem
	Lines []PlayLine `json:"lines"`
}

type cmsListResponse struct {
	Code      int        `json:"code"`
	Page      int        `json:"page"`
	PageCount int        `json:"pagecount"`
	Total     int        `json:"total"`
	List      []VodItem  `json:"list"`
	Class     []Category `json:"class"`
}

// ParsePlayLines splits vod_play_from / vod_play_url (苹果CMS format:
// lines separated by "$$$", episodes by "#", each episode "name$url").
func ParsePlayLines(from, raw string) []PlayLine {
	froms := strings.Split(from, "$$$")
	groups := strings.Split(raw, "$$$")
	lines := make([]PlayLine, 0, len(groups))
	for gi, g := range groups {
		name := ""
		if gi < len(froms) {
			name = strings.TrimSpace(froms[gi])
		}
		if name == "" {
			name = fmt.Sprintf("线路%d", gi+1)
		}
		line := PlayLine{From: name}
		for ei, ep := range strings.Split(g, "#") {
			ep = strings.TrimSpace(ep)
			if ep == "" {
				continue
			}
			epName, epURL := ep, ""
			if idx := strings.Index(ep, "$"); idx >= 0 {
				epName, epURL = ep[:idx], ep[idx+1:]
			}
			if epURL == "" {
				continue
			}
			if epName == "" {
				epName = fmt.Sprintf("第%d集", ei+1)
			}
			line.Episodes = append(line.Episodes, Episode{Name: epName, URL: epURL})
		}
		if len(line.Episodes) > 0 {
			lines = append(lines, line)
		}
	}
	return lines
}

var tagRe = regexp.MustCompile(`<[^>]*>`)

// CleanContent strips HTML tags/entities CMS sites stuff into vod_content.
func CleanContent(s string) string {
	s = tagRe.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	return strings.TrimSpace(s)
}

// apiURL builds a CMS endpoint URL from a source base URL.
func apiURL(base string, params url.Values) string {
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return strings.TrimSuffix(base, "?") + sep + params.Encode()
}

// CMSClient talks to 苹果CMS provide/vod endpoints.
type CMSClient struct {
	http *http.Client
}

func NewCMSClient() *CMSClient {
	return &CMSClient{http: &http.Client{
		Transport: &http.Transport{
			Proxy:                 http.ProxyFromEnvironment,
			ResponseHeaderTimeout: 10 * time.Second,
		},
	}}
}

func (c *CMSClient) getJSON(ctx context.Context, u string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("解析响应失败: %w", err)
	}
	return nil
}

// List fetches one page of a source (optionally within a category).
// Uses ac=detail so results carry posters and remarks.
func (c *CMSClient) List(ctx context.Context, base, typeID string, page int) (*cmsListResponse, error) {
	p := url.Values{}
	p.Set("ac", "detail")
	if typeID != "" {
		p.Set("t", typeID)
	}
	if page > 1 {
		p.Set("pg", fmt.Sprint(page))
	}
	var out cmsListResponse
	if err := c.getJSON(ctx, apiURL(base, p), &out); err != nil {
		return nil, err
	}
	if out.Code != 1 {
		return nil, fmt.Errorf("源返回 code=%d", out.Code)
	}
	return &out, nil
}

// Categories fetches the class list of a source.
func (c *CMSClient) Categories(ctx context.Context, base string) ([]Category, error) {
	p := url.Values{}
	p.Set("ac", "list")
	var out cmsListResponse
	if err := c.getJSON(ctx, apiURL(base, p), &out); err != nil {
		return nil, err
	}
	return out.Class, nil
}

// Search queries one source by keyword (ac=detail&wd=).
func (c *CMSClient) Search(ctx context.Context, base, keyword string, page int) (*cmsListResponse, error) {
	p := url.Values{}
	p.Set("ac", "detail")
	p.Set("wd", keyword)
	if page > 1 {
		p.Set("pg", fmt.Sprint(page))
	}
	var out cmsListResponse
	if err := c.getJSON(ctx, apiURL(base, p), &out); err != nil {
		return nil, err
	}
	if out.Code != 1 {
		return nil, fmt.Errorf("源返回 code=%d", out.Code)
	}
	return &out, nil
}

// Detail fetches one video's full record and parses its play lines.
func (c *CMSClient) Detail(ctx context.Context, base, id string) (*VodDetail, error) {
	p := url.Values{}
	p.Set("ac", "detail")
	p.Set("ids", id)
	var out cmsListResponse
	if err := c.getJSON(ctx, apiURL(base, p), &out); err != nil {
		return nil, err
	}
	if len(out.List) == 0 {
		return nil, fmt.Errorf("没找到这部片子")
	}
	item := out.List[0]
	item.Content = CleanContent(item.Content)
	return &VodDetail{VodItem: item, Lines: ParsePlayLines(item.PlayFrom, item.PlayURL)}, nil
}

// SearchGroup is one source's slice of an aggregated search. Status is a
// short machine-readable outcome — "ok" (has results), "empty" (answered
// but found nothing), "fail" (no usable answer). Raw error text is
// deliberately NOT part of this struct: the UI renders only the short
// status （无响应 / 暂无内容）, never network error strings.
type SearchGroup struct {
	Source Source    `json:"source"`
	Items  []VodItem `json:"items"`
	Status string    `json:"status"`
	Total  int       `json:"total"`
}

// AggregateSearch fans a search out to all sources in parallel, each with
// its own timeout; failures are reported per group instead of failing all.
// Results are relevance-ranked and zero-relevance junk dropped (some
// sources ignore the keyword and return their latest list); fallback is
// true when filtering would have emptied everything and raw results are
// returned instead. See rankSearchGroups.
func (c *CMSClient) AggregateSearch(ctx context.Context, sources []Source, keyword string, perSourceTimeout time.Duration, onStatus func(url string, ok bool)) ([]SearchGroup, bool) {
	groups := make([]SearchGroup, len(sources))
	c.fanOutSearch(ctx, sources, keyword, perSourceTimeout, onStatus, func(idx int, g SearchGroup) {
		groups[idx] = g
	})
	return rankSearchGroups(groups, keyword)
}

// AggregateSearchStream is the progressive variant: emit is called with
// each source's group as soon as that source answers (completion order,
// not source order), so the UI can render fast sources immediately and
// fold slow ones in when they land. Items carry their relevance tier;
// zero-relevance items are emitted too (tier 0) because the fallback
// decision — show raw results when nothing relevant exists — can only
// be made once every source has answered; the frontend holds tier-0
// items in reserve until the stream ends. Group status is the raw
// source outcome (ok/empty/fail).
func (c *CMSClient) AggregateSearchStream(ctx context.Context, sources []Source, keyword string, perSourceTimeout time.Duration, onStatus func(url string, ok bool), emit func(idx int, g SearchGroup)) {
	normKw := normalizeForSearch(keyword)
	c.fanOutSearch(ctx, sources, keyword, perSourceTimeout, onStatus, func(idx int, g SearchGroup) {
		for ii := range g.Items {
			g.Items[ii].Relevance = relevanceTier(g.Items[ii], normKw)
		}
		emit(idx, g)
	})
}

func (c *CMSClient) fanOutSearch(ctx context.Context, sources []Source, keyword string, perSourceTimeout time.Duration, onStatus func(url string, ok bool), collect func(idx int, g SearchGroup)) {
	type result struct {
		idx int
		g   SearchGroup
	}
	ch := make(chan result, len(sources))
	for i, src := range sources {
		go func(i int, src Source) {
			g := SearchGroup{Source: src, Items: []VodItem{}}
			sctx, cancel := context.WithTimeout(ctx, perSourceTimeout)
			defer cancel()
			resp, err := c.Search(sctx, src.URL, keyword, 1)
			if err != nil {
				g.Status = "fail"
				if onStatus != nil {
					onStatus(src.URL, false)
				}
			} else {
				g.Items = resp.List
				if g.Items == nil {
					g.Items = []VodItem{}
				}
				g.Total = resp.Total
				if len(g.Items) > 0 {
					g.Status = "ok"
				} else {
					g.Status = "empty"
				}
				if onStatus != nil {
					onStatus(src.URL, true)
				}
			}
			ch <- result{i, g}
		}(i, src)
	}
	for range sources {
		r := <-ch
		collect(r.idx, r.g)
	}
}

// FetchSubscription downloads and parses a subscription JSON. Accepted
// shapes: {"name": "...", "sources": [{"name","url"}, ...]}, {"sources": [...]},
// or a bare array [{"name","url"}, ...].
func (c *CMSClient) FetchSubscription(ctx context.Context, subURL, kind string) (string, []Source, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, subURL, nil)
	if err != nil {
		return "", nil, err
	}
	req.Header.Set("User-Agent", browserUA)
	resp, err := c.http.Do(req)
	if err != nil {
		return "", nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return "", nil, err
	}
	// v1.1 官方订阅源地址加密（enc 字段）；明文订阅直通。解密失败
	// 返回 error，刷新侧保留现有源不清空。
	body, err = maybeDecryptSubscriptionBody(body)
	if err != nil {
		return "", nil, err
	}
	type rawSource struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	var sources []Source
	appendParsed := func(list []rawSource) {
		for _, rs := range list {
			rs.URL = strings.TrimSpace(rs.URL)
			rs.Name = strings.TrimSpace(rs.Name)
			if rs.URL == "" {
				continue
			}
			if rs.Name == "" {
				rs.Name = rs.URL
			}
			sources = append(sources, Source{Name: rs.Name, URL: rs.URL, Kind: kind, Enabled: true})
		}
	}
	name := ""
	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		var arr []rawSource
		if err := json.Unmarshal(body, &arr); err != nil {
			return "", nil, fmt.Errorf("订阅格式看不懂: %w", err)
		}
		appendParsed(arr)
	} else {
		var obj struct {
			Name    string      `json:"name"`
			Sources []rawSource `json:"sources"`
		}
		if err := json.Unmarshal(body, &obj); err != nil {
			return "", nil, fmt.Errorf("订阅格式看不懂: %w", err)
		}
		name = obj.Name
		appendParsed(obj.Sources)
	}
	if len(sources) == 0 {
		return "", nil, fmt.Errorf("订阅里一个源都没有")
	}
	return name, sources, nil
}
