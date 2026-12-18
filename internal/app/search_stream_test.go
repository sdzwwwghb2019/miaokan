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

// Progressive search: groups are emitted in completion order (fast source
// first even when listed second), items carry relevance tiers, and
// zero-relevance items are emitted at tier 0 for the frontend reserve.
func TestAggregateSearchStreamOrderAndTiers(t *testing.T) {
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":1,"page":1,"pagecount":1,"total":1,"list":[{"vod_id":1,"vod_name":"仙逆","type_name":"动漫"}]}`))
	}))
	defer slow.Close()
	fast := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":1,"page":1,"pagecount":1,"total":2,"list":[{"vod_id":2,"vod_name":"仙逆剧场版","type_name":"动漫"},{"vod_id":3,"vod_name":"完全无关的片","type_name":"电影"}]}`))
	}))
	defer fast.Close()

	sources := []Source{
		{Name: "慢源", URL: slow.URL, Kind: "vod", Enabled: true},
		{Name: "快源", URL: fast.URL, Kind: "vod", Enabled: true},
	}
	var order []int
	tiers := map[string]int{}
	NewCMSClient().AggregateSearchStream(context.Background(), sources, "仙逆", 5*time.Second, nil,
		func(idx int, g SearchGroup) {
			order = append(order, idx)
			for _, it := range g.Items {
				tiers[it.Name] = it.Relevance
			}
		})
	if len(order) != 2 || order[0] != 1 || order[1] != 0 {
		t.Fatalf("应按完成顺序 emit（快源 idx=1 先），得到 %v", order)
	}
	if tiers["仙逆"] != relExact {
		t.Errorf("仙逆 应为精确档 %d，得到 %d", relExact, tiers["仙逆"])
	}
	if tiers["仙逆剧场版"] != relPrefix {
		t.Errorf("仙逆剧场版 应为开头档 %d，得到 %d", relPrefix, tiers["仙逆剧场版"])
	}
	if tiers["完全无关的片"] != relNone {
		t.Errorf("无关片应为零相关档 %d，得到 %d", relNone, tiers["完全无关的片"])
	}
}

// Regression (test8): tier-0 items must survive JSON encoding. The
// Relevance field once had omitempty, so zero-relevance junk arrived
// at the frontend with no relevance field, slipped past the reserve
// check, and rendered as normal results below the precise hits.
func TestSearchGroupJSONKeepsTierZero(t *testing.T) {
	g := SearchGroup{Status: "ok", Items: []VodItem{
		{Name: "精舞门2", Relevance: relPrefix},
		{Name: "有爱我们床上谈", Relevance: relNone},
	}}
	b, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"relevance":0`) {
		t.Fatalf("tier 0 必须出现在 JSON 里，得到 %s", b)
	}
	if !strings.Contains(string(b), `"relevance":2`) {
		t.Fatalf("tier 2 必须出现在 JSON 里，得到 %s", b)
	}
}
