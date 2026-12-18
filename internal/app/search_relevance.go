package app

import (
	"sort"
	"strings"
	"unicode"
)

// Search relevance tiers. Lower is better; 0 means no relevance at all
// (item gets dropped unless every result would be dropped).
const (
	relNone     = 0
	relExact    = 1 // normalized title == keyword
	relPrefix   = 2 // title starts with keyword
	relContains = 3 // title contains keyword
	relFuzzy    = 4 // partial overlap (or actor/director match)
)

// normalizeForSearch folds a title/keyword for comparison: lowercased,
// spaces and punctuation/symbols removed, so 「你好，我是警察」 and
// 「你好我是警察」 compare equal.
func normalizeForSearch(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsSpace(r) || unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// longestCommonSubstring returns the length (in runes) of the longest
// contiguous run shared by a and b.
func longestCommonSubstring(a, b []rune) int {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	prev := make([]int, len(b)+1)
	best := 0
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		for j := 1; j <= len(b); j++ {
			if a[i-1] == b[j-1] {
				cur[j] = prev[j-1] + 1
				if cur[j] > best {
					best = cur[j]
				}
			}
		}
		prev = cur
	}
	return best
}

// relevanceTier grades one item against an already-normalized keyword.
// Some sources ignore the keyword entirely and return their latest list;
// those items land in relNone and are filtered out by rankSearchGroups.
func relevanceTier(item VodItem, normKw string) int {
	if normKw == "" {
		return relFuzzy // keyword was all punctuation: don't filter
	}
	title := normalizeForSearch(item.Name)
	switch {
	case title == normKw:
		return relExact
	case strings.HasPrefix(title, normKw):
		return relPrefix
	case strings.Contains(title, normKw):
		return relContains
	}
	// Fuzzy: a meaningful chunk of the keyword appears in the title.
	// Very short keywords (≤2 runes) match on any shared character —
	// one of two characters is half the keyword. From 3 runes up, a
	// shared run of at least max(2, ceil(len/3)) is required so a
	// single common character (e.g. 门 in 豪门恩怨 for 精舞门， 的/你）
	// doesn't keep junk alive.
	kwRunes := []rune(normKw)
	shared := longestCommonSubstring(kwRunes, []rune(title))
	need := 1
	if len(kwRunes) > 2 {
		need = (len(kwRunes) + 2) / 3
		if need < 2 {
			need = 2
		}
	}
	if shared >= need {
		return relFuzzy
	}
	// Sources also match on actor/director; keep those as fuzzy so
	// searching a person's name doesn't lose legitimate hits.
	if strings.Contains(normalizeForSearch(item.Actor), normKw) ||
		strings.Contains(normalizeForSearch(item.Director), normKw) {
		return relFuzzy
	}
	return relNone
}

// rankSearchGroups annotates each item with its relevance tier, drops
// zero-relevance items, and sorts each group's items by tier (stable,
// so source order survives within a tier). The frontend flattens groups
// and stable-sorts by tier for the global order.
//
// A group whose items were all dropped becomes "empty" （暂无内容） —
// the source answered, it just had nothing relevant; "fail" （无响应）
// is untouched. If filtering would drop EVERY item across all groups
// (e.g. the show only exists under an alias name), the unfiltered
// results are returned instead and fallback=true so the UI can say so.
func rankSearchGroups(groups []SearchGroup, keyword string) (out []SearchGroup, fallback bool) {
	normKw := normalizeForSearch(keyword)
	total, kept := 0, 0
	for gi := range groups {
		for ii := range groups[gi].Items {
			groups[gi].Items[ii].Relevance = relevanceTier(groups[gi].Items[ii], normKw)
			total++
			if groups[gi].Items[ii].Relevance != relNone {
				kept++
			}
		}
	}
	if total > 0 && kept == 0 {
		// Everything would be dropped: show raw results with a notice.
		// Mark them fuzzy so the frontend sort keeps source order.
		for gi := range groups {
			for ii := range groups[gi].Items {
				groups[gi].Items[ii].Relevance = relFuzzy
			}
		}
		return groups, true
	}
	for gi := range groups {
		g := &groups[gi]
		if g.Status != "ok" {
			continue
		}
		items := g.Items[:0]
		for _, it := range g.Items {
			if it.Relevance != relNone {
				items = append(items, it)
			}
		}
		g.Items = items
		sort.SliceStable(g.Items, func(a, b int) bool {
			return g.Items[a].Relevance < g.Items[b].Relevance
		})
		g.Total = len(g.Items)
		if len(g.Items) == 0 {
			g.Status = "empty"
		}
	}
	return groups, false
}
