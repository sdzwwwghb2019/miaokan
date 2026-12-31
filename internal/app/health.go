package app

import (
	"net/http"
	"sort"
	"time"
)

// --- source health (v1.1 item 6: 选线探速 / 源健康) ------------------------
//
// Every source carries a small health record persisted in config.json
// alongside the source itself (see Source's health fields in
// store.go): success/failure counts, last status, last check time and
// an EMA of observed latency. It is fed by traffic the app already
// makes — search/categories/browse/detail outcomes via MarkStatus,
// and line probes via /api/probe?src=… (probe.go) — so it costs no
// extra requests and survives restarts and subscription refreshes
// (AddSubscription carries it over per URL).
//
// The record drives ordering, never availability: a source with a
// terrible record is still searched, just later (EnabledVODSources
// sorts by healthScore). Nothing is auto-disabled — a source that was
// down yesterday may be the only one up today, and the user, not the
// score, owns the on/off switch.

// healthScore ranks a source for ordering: higher is tried/displayed
// earlier. Pure function of the persisted record.
//
//   - No observations yet: 0 — unknown sources keep their config
//     order relative to each other (stable sort) and sit between
//     proven-good and proven-bad.
//   - Success rate dominates: rate in [0,1] maps to [-100, +100],
//     with a Laplace prior (one phantom success + one phantom
//     failure) so a single observation cannot swing the full range.
//     Counts are capped (healthScoreCountCap each) before the rate
//     is computed, and MarkHealth decays stored counts to a bounded
//     window — together they stop a source with a thousand historic
//     successes that has since died from outranking living sources
//     on ancient glory: ~10 fresh failures bury it below unknown.
//   - Latency is a tie-breaker only: up to -20 for a 2s+ EMA, so a
//     fast-but-flaky source never outranks a slow-but-solid one by
//     speed alone.
//   - A source whose LAST check failed takes an extra -30: recent
//     death matters more than ancient history when picking a line.
//
// healthScoreCountCap caps each side's effective evidence in the
// score, whatever the stored counts say (legacy configs may carry
// unbounded counts from before decay existed).
const healthScoreCountCap = 15

func healthScore(src Source) float64 {
	ok, fail := float64(src.OKCount), float64(src.FailCount)
	if ok+fail == 0 {
		return 0
	}
	if ok > healthScoreCountCap {
		ok = healthScoreCountCap
	}
	if fail > healthScoreCountCap {
		fail = healthScoreCountCap
	}
	rate := (ok + 1) / (ok + fail + 2)
	score := (rate*2 - 1) * 100
	if src.LatencyMs > 0 {
		penalty := float64(src.LatencyMs) / 100 // 100ms → -1, 2s → -20
		if penalty > 20 {
			penalty = 20
		}
		score -= penalty
	}
	if src.Status == "fail" {
		score -= 30
	}
	return score
}

// sortSourcesByHealth orders sources best-first, stable for ties so
// config order remains the default for equal/unknown sources.
func sortSourcesByHealth(sources []Source) {
	sort.SliceStable(sources, func(i, j int) bool {
		return healthScore(sources[i]) > healthScore(sources[j])
	})
}

// sourceHealthView is one row of GET /api/sources/health: the record
// plus the derived score/rate, so the frontend can show 延迟/成功率
// without reimplementing the scoring.
type sourceHealthView struct {
	Name      string  `json:"name"`
	URL       string  `json:"url"`
	Enabled   bool    `json:"enabled"`
	Status    string  `json:"status,omitempty"`
	CheckedAt int64   `json:"checkedAt,omitempty"`
	LatencyMs int64   `json:"latencyMs,omitempty"`
	OKCount   int     `json:"okCount"`
	FailCount int     `json:"failCount"`
	OKRate    float64 `json:"okRate"` // -1 when never observed
	Score     float64 `json:"score"`
}

func healthViewOf(src Source) sourceHealthView {
	rate := -1.0
	if n := src.OKCount + src.FailCount; n > 0 {
		rate = float64(src.OKCount) / float64(n)
	}
	return sourceHealthView{
		Name: src.Name, URL: src.URL, Enabled: src.Enabled,
		Status: src.Status, CheckedAt: src.CheckedAt,
		LatencyMs: src.LatencyMs,
		OKCount:   src.OKCount, FailCount: src.FailCount,
		OKRate: rate, Score: healthScore(src),
	}
}

// handleSourceHealth serves GET /api/sources/health — every VOD
// source's health record, best first. Coordinator: register the
// route in server.go Handler().
func (s *Server) handleSourceHealth(w http.ResponseWriter, r *http.Request) {
	cfg := s.store.Snapshot()
	views := make([]sourceHealthView, 0, len(cfg.Sources))
	for _, src := range cfg.Sources {
		if src.Kind == "vod" {
			views = append(views, healthViewOf(src))
		}
	}
	sort.SliceStable(views, func(i, j int) bool { return views[i].Score > views[j].Score })
	writeJSON(w, http.StatusOK, map[string]any{
		"sources": views,
		"now":     time.Now().Unix(),
	})
}
