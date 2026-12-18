package app

import "testing"

func groupOf(status string, names ...string) SearchGroup {
	g := SearchGroup{Status: status, Items: []VodItem{}}
	for _, n := range names {
		g.Items = append(g.Items, VodItem{Name: n})
	}
	return g
}

func namesOf(g SearchGroup) []string {
	out := []string{}
	for _, it := range g.Items {
		out = append(out, it.Name)
	}
	return out
}

// Exact match must outrank prefix/contains/fuzzy regardless of the order
// the source returned them in; stable within a tier.
func TestRankExactFirst(t *testing.T) {
	groups, fb := rankSearchGroups([]SearchGroup{
		groupOf("ok", "你好时光第二季", "你好，我是警察", "你好我是警察外传", "我是警察"),
	}, "你好，我是警察")
	if fb {
		t.Fatal("不应触发 fallback")
	}
	got := namesOf(groups[0])
	// 我是警察 / 你好时光第二季 both only partially overlap → fuzzy tier,
	// kept in source order after exact and prefix.
	if got[0] != "你好，我是警察" {
		t.Fatalf("精确命中应排第一，得到 %v", got)
	}
	if got[1] != "你好我是警察外传" {
		t.Fatalf("前缀命中应排第二，得到 %v", got)
	}
	if len(got) != 4 {
		t.Fatalf("模糊命中不应被丢，得到 %v", got)
	}
}

// A source that ignores the keyword and returns its latest list must have
// all its junk dropped and report 暂无内容 (empty), not ok.
func TestRankJunkSourceDropped(t *testing.T) {
	groups, fb := rankSearchGroups([]SearchGroup{
		groupOf("ok", "武动乾坤第七季", "朱色的面具", "此刻的生活", "樱笋"),
		groupOf("ok", "仙逆", "仙逆剧场版"),
		{Status: "fail", Items: []VodItem{}},
	}, "仙逆")
	if fb {
		t.Fatal("有相关结果时不应触发 fallback")
	}
	if groups[0].Status != "empty" || len(groups[0].Items) != 0 {
		t.Fatalf("垃圾源应变 empty 且无条目，得到 status=%q items=%v", groups[0].Status, namesOf(groups[0]))
	}
	if groups[1].Status != "ok" || len(groups[1].Items) != 2 || groups[1].Items[0].Name != "仙逆" {
		t.Fatalf("正常源结果不对: status=%q items=%v", groups[1].Status, namesOf(groups[1]))
	}
	if groups[2].Status != "fail" {
		t.Fatalf("无响应源状态不应被改动，得到 %q", groups[2].Status)
	}
}

// Fuzzy (partial overlap) ranks after contains.
func TestRankFuzzyAfterContains(t *testing.T) {
	groups, _ := rankSearchGroups([]SearchGroup{
		groupOf("ok", "警察故事", "大你好我是警察传"),
	}, "你好我是警察")
	got := namesOf(groups[0])
	if len(got) != 2 || got[0] != "大你好我是警察传" || got[1] != "警察故事" {
		t.Fatalf("contains 应在 fuzzy 前，得到 %v", got)
	}
	if groups[0].Items[0].Relevance != relContains || groups[0].Items[1].Relevance != relFuzzy {
		t.Fatalf("档位不对: %d, %d", groups[0].Items[0].Relevance, groups[0].Items[1].Relevance)
	}
}

// If filtering would drop everything (alias names), raw results come back
// with fallback=true instead of an empty page.
func TestRankAllFilteredFallback(t *testing.T) {
	groups, fb := rankSearchGroups([]SearchGroup{
		groupOf("ok", "武动乾坤第七季", "朱色的面具"),
		groupOf("ok", "此刻的生活"),
	}, "仙逆")
	if !fb {
		t.Fatal("全部被过滤时应触发 fallback")
	}
	if len(groups[0].Items) != 2 || len(groups[1].Items) != 1 {
		t.Fatalf("fallback 应保留原始结果，得到 %v / %v", namesOf(groups[0]), namesOf(groups[1]))
	}
	if groups[0].Status != "ok" {
		t.Fatalf("fallback 时状态应保持 ok，得到 %q", groups[0].Status)
	}
}

// Punctuation/spacing differences don't break exact match, latin is
// case-insensitive.
func TestRankPunctuationInsensitiveExact(t *testing.T) {
	if tier := relevanceTier(VodItem{Name: "你好我是警察"}, normalizeForSearch("你好，我是警察")); tier != relExact {
		t.Fatalf("标点差异应仍算精确命中，档位=%d", tier)
	}
	if tier := relevanceTier(VodItem{Name: "Breaking Bad"}, normalizeForSearch("breaking bad")); tier != relExact {
		t.Fatalf("大小写差异应仍算精确命中，档位=%d", tier)
	}
	if tier := relevanceTier(VodItem{Name: "武动乾坤第七季"}, normalizeForSearch("仙逆")); tier != relNone {
		t.Fatalf("毫不相干应为零相关，档位=%d", tier)
	}
	// Actor search keeps the hit as fuzzy.
	if tier := relevanceTier(VodItem{Name: "某部剧", Actor: "张三,李四"}, normalizeForSearch("李四")); tier != relFuzzy {
		t.Fatalf("演员命中应保留为 fuzzy，档位=%d", tier)
	}
}

// Regression (test8 screenshot): searching 精舞门 showed precise hits
// first but unrelated titles below. Those titles share no meaningful
// overlap and must be relNone; a single shared common character （门）
// must not qualify a 3-rune keyword as fuzzy either.
func TestRankJunkBelowPreciseHits(t *testing.T) {
	kw := normalizeForSearch("精舞门")
	for _, junk := range []string{"有爱我们床上谈", "周游记第四季", "宇宙闪烁请注意", "笑有新生2026", "我女儿是万界仙主", "我有空间不愁吃喝", "豪门恩怨"} {
		if tier := relevanceTier(VodItem{Name: junk}, kw); tier != relNone {
			t.Errorf("%q 对精舞门应为零相关，档位=%d", junk, tier)
		}
	}
	if tier := relevanceTier(VodItem{Name: "精舞门2"}, kw); tier != relPrefix {
		t.Errorf("精舞门2 应为开头档，档位=%d", tier)
	}
	if tier := relevanceTier(VodItem{Name: "精舞青春"}, kw); tier != relFuzzy {
		t.Errorf("精舞青春（共享两字）应为 fuzzy，档位=%d", tier)
	}
	// 2-rune keywords still fuzzy-match on one shared character.
	if tier := relevanceTier(VodItem{Name: "仙剑奇侠传"}, normalizeForSearch("仙逆")); tier != relFuzzy {
		t.Errorf("仙剑对仙逆应为 fuzzy，档位=%d", tier)
	}
}
