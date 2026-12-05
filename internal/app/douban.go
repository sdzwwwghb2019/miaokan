package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// doubanSubjectsURL is a var (not a const) so tests can point it at a
// local httptest server.
var doubanSubjectsURL = "https://movie.douban.com/j/search_subjects"

const doubanReferer = "https://movie.douban.com/"

// HotItem is one entry of the home page's 热门推荐 strip (from Douban's
// public "hot" lists). Cover is a doubanio.com image URL; the frontend
// loads it through /proxy with the Douban Referer.
type HotItem struct {
	Title string `json:"title"`
	Rate  string `json:"rate"`
	Cover string `json:"cover"`
}

type doubanSubjectsResponse struct {
	Subjects []struct {
		Title string `json:"title"`
		Rate  string `json:"rate"`
		Cover string `json:"cover"`
	} `json:"subjects"`
}

// ParseDoubanSubjects parses the JSON returned by Douban's
// /j/search_subjects endpoint. Kept separate from the fetch so it can be
// unit-tested against a saved fixture.
func ParseDoubanSubjects(body []byte) ([]HotItem, error) {
	var resp doubanSubjectsResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("豆瓣热门解析失败: %w", err)
	}
	items := make([]HotItem, 0, len(resp.Subjects))
	for _, s := range resp.Subjects {
		title := strings.TrimSpace(s.Title)
		if title == "" {
			continue
		}
		items = append(items, HotItem{
			Title: title,
			Rate:  strings.TrimSpace(s.Rate),
			Cover: strings.TrimSpace(s.Cover),
		})
	}
	return items, nil
}

// fetchDoubanHot fetches one "hot" list (type=movie|tv) from Douban.
func (c *CMSClient) fetchDoubanHot(ctx context.Context, typ string, limit int) ([]HotItem, error) {
	q := url.Values{}
	q.Set("type", typ)
	q.Set("tag", "热门")
	q.Set("page_limit", fmt.Sprint(limit))
	q.Set("page_start", "0")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, doubanSubjectsURL+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", browserUA)
	req.Header.Set("Referer", doubanReferer)
	req.Header.Set("Accept", "application/json, text/plain, */*")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("豆瓣热门 HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	return ParseDoubanSubjects(body)
}

// DoubanHot returns up to 10 hot items: 5 movies + 5 TV shows. If one of
// the two lists fails, the other is still returned; an error is reported
// only when both fail.
func (c *CMSClient) DoubanHot(ctx context.Context) ([]HotItem, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	movies, errMovie := c.fetchDoubanHot(ctx, "movie", 5)
	shows, errTV := c.fetchDoubanHot(ctx, "tv", 5)
	items := append(movies, shows...)
	if len(items) == 0 {
		if errMovie != nil {
			return nil, errMovie
		}
		if errTV != nil {
			return nil, errTV
		}
		return nil, fmt.Errorf("豆瓣热门是空的")
	}
	return items, nil
}
