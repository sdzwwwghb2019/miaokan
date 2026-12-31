package app

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Server wires the store, CMS client and proxy into an HTTP handler.
type Server struct {
	store  *Store
	cms    *CMSClient
	proxy  *ProxyHandler
	probe  *ProbeHandler
	assets fs.FS

	// Douban hot list cache: fetched at most once per session on
	// success; a failure is retried at most every couple of minutes.
	hotMu    sync.Mutex
	hotItems []HotItem
	hotDone  bool
	hotFail  time.Time

	// Online update state (round 27): manifest cache + download
	// progress, driven through the /api/update endpoints.
	upd *updater

	// Short browse cache: repeated identical filter requests (tab
	// switches, load-more retries) reuse the scan for a minute.
	browseMu    sync.Mutex
	browseCache map[string]browseCacheEntry

	// fetchSub pulls one subscription; a field so tests can stub the
	// network. Defaults to cms.FetchSubscription.
	fetchSub func(ctx context.Context, subURL, kind string) (string, []Source, error)
	// autoRefreshMu ensures the silent startup refresh runs once
	// even if NewServer is somehow called twice on one Server.
	autoRefreshMu sync.Mutex
}

type browseCacheEntry struct {
	at  time.Time
	res *browseResult
}

func NewServer(store *Store, assets fs.FS) *Server {
	s := &Server{
		store:  store,
		cms:    NewCMSClient(),
		proxy:  NewProxyHandler(),
		probe:  NewProbeHandler(),
		assets: assets,
		upd:    &updater{phase: "idle"},
	}
	s.probe.SetStore(store) // 探速延迟回写源健康记录（v1.1）
	s.fetchSub = s.cms.FetchSubscription
	// 启动后静默刷新默认订阅（v1.1 互通自动更新）：NewServer is the
	// one startup path every platform shares — Windows main, Android
	// phone and TV (mobile.go) all build the Server here — so TV,
	// which has no source-management page, gets fresh default
	// sources too. Throttled to once per 24h by the persisted
	// last-success stamp; failure keeps existing sources silently.
	go s.autoRefreshDefaultSubscription(context.Background(), time.Now())
	return s
}

// autoRefreshDefaultSubscription silently refreshes the default
// subscription when due (see Store.DefaultSubscriptionDue). Any
// failure — network, parse, empty/deduped-to-zero merge — keeps the
// existing sources and says nothing to the user; the throttle stamp
// only moves on success (addSubscriptionCounted stamps it), so a
// failed launch retries next launch. Returns whether it refreshed.
func (s *Server) autoRefreshDefaultSubscription(ctx context.Context, now time.Time) bool {
	if !s.autoRefreshMu.TryLock() {
		return false
	}
	defer s.autoRefreshMu.Unlock()
	sub, due := s.store.DefaultSubscriptionDue(now)
	if !due {
		return false
	}
	fetch := s.fetchSub
	if fetch == nil {
		fetch = s.cms.FetchSubscription
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	name, sources, err := fetch(ctx, sub.URL, sub.Kind)
	if err != nil {
		return false
	}
	if name != "" {
		sub.Name = name
	}
	if _, err := s.store.addSubscriptionCounted(sub, sources); err != nil {
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func decodeBody(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(v)
}

// Handler returns the full HTTP handler (API + proxy + embedded frontend).
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/store", s.handleGetStore)
	mux.HandleFunc("POST /api/subscriptions/add", s.handleAddSubscription)
	mux.HandleFunc("POST /api/subscriptions/remove", s.handleRemoveSubscription)
	mux.HandleFunc("POST /api/subscriptions/refresh", s.handleRefreshSubscriptions)
	mux.HandleFunc("POST /api/sources/toggle", s.handleToggleSource)
	mux.HandleFunc("POST /api/sources/custom", s.handleAddCustomSource)
	mux.HandleFunc("POST /api/sources/custom/remove", s.handleRemoveCustomSource)
	mux.HandleFunc("POST /api/sources/restore-default", s.handleRestoreDefault)
	mux.HandleFunc("POST /api/sources/reset", s.handleResetSources)
	mux.HandleFunc("GET /api/sources/health", s.handleSourceHealth)

	mux.HandleFunc("GET /api/search", s.handleSearch)
	mux.HandleFunc("GET /api/hot", s.handleHot)
	mux.HandleFunc("GET /api/categories", s.handleCategories)
	mux.HandleFunc("GET /api/browse", s.handleBrowse)
	mux.HandleFunc("GET /api/detail", s.handleDetail)

	mux.HandleFunc("GET /api/settings", s.handleGetSettings)
	mux.HandleFunc("POST /api/settings", s.handleUpdateSettings)
	mux.HandleFunc("GET /api/update/check", s.handleUpdateCheck)
	mux.HandleFunc("GET /api/update/status", s.handleUpdateStatus)
	mux.HandleFunc("POST /api/update/start", s.handleUpdateStart)
	mux.HandleFunc("POST /api/update/cancel", s.handleUpdateCancel)
	mux.HandleFunc("POST /api/update/apply", s.handleUpdateApply)
	mux.HandleFunc("POST /api/update/android/start", s.handleAndroidUpdateStart)
	mux.HandleFunc("POST /api/update/android/apply", s.handleAndroidUpdateApply)
	s.RegisterQRInputRoutes(mux) // TV 扫码输入（v1.1，临时监听+一次性 token）
	mux.HandleFunc("GET /api/favorites", s.handleGetFavorites)
	mux.HandleFunc("POST /api/favorites/toggle", s.handleToggleFavorite)

	mux.HandleFunc("GET /api/history", s.handleGetHistory)
	mux.HandleFunc("POST /api/history/record", s.handleRecordHistory)
	mux.HandleFunc("POST /api/history/import", s.handleImportHistory)
	mux.HandleFunc("POST /api/history/remove", s.handleRemoveHistory)
	mux.HandleFunc("POST /api/history/clear", s.handleClearHistory)
	mux.HandleFunc("POST /api/history/dir", s.handleSetHistoryDir)

	mux.HandleFunc("GET /api/backup/export", s.handleExportBackup)
	mux.HandleFunc("POST /api/backup/import", s.handleImportBackup)

	mux.Handle("/proxy", s.proxy)
	mux.Handle("/api/probe", s.probe)
	mux.Handle("/", http.FileServerFS(s.assets))
	return mux
}

// --- store / source management ---------------------------------------------

type storeView struct {
	Subscriptions  []Subscription `json:"subscriptions"`
	Sources        []Source       `json:"sources"`
	DefaultPresent bool           `json:"defaultPresent"`
	HasAny         bool           `json:"hasAny"`
}

func (s *Server) view() storeView {
	cfg := s.store.Snapshot()
	if cfg.Subscriptions == nil {
		cfg.Subscriptions = []Subscription{}
	}
	if cfg.Sources == nil {
		cfg.Sources = []Source{}
	}
	return storeView{
		Subscriptions:  cfg.Subscriptions,
		Sources:        cfg.Sources,
		DefaultPresent: s.store.DefaultState(),
		HasAny:         s.store.HasAnySources(),
	}
}

func (s *Server) handleGetStore(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleAddSubscription(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL  string `json:"url"`
		Name string `json:"name"`
	}
	if err := decodeBody(r, &in); err != nil || strings.TrimSpace(in.URL) == "" {
		writeErr(w, http.StatusBadRequest, "订阅地址不能为空")
		return
	}
	// 同一个订阅加两遍只会得到两套重复的源（v1.0.6 去重）：地址
	// 归一化后已存在就直接拦下，连拉取都不用做。
	want := NormalizeSourceURL(in.URL)
	for _, sub := range s.store.Snapshot().Subscriptions {
		if NormalizeSourceURL(sub.URL) == want {
			writeErr(w, http.StatusBadRequest, "这个订阅已经加过啦，不用重复添加")
			return
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	name, sources, err := s.cms.FetchSubscription(ctx, strings.TrimSpace(in.URL), "vod")
	if err != nil {
		writeErr(w, http.StatusBadGateway, "拉取订阅失败："+err.Error())
		return
	}
	if in.Name != "" {
		name = in.Name
	}
	if name == "" {
		name = in.URL
	}
	sub := Subscription{ID: newID(), Name: name, URL: strings.TrimSpace(in.URL), Kind: "vod"}
	if err := s.store.AddSubscription(sub, sources); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleRemoveSubscription(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	if err := decodeBody(r, &in); err != nil || in.ID == "" {
		writeErr(w, http.StatusBadRequest, "缺少订阅 id")
		return
	}
	if err := s.store.RemoveSubscription(in.ID); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleRefreshSubscriptions(w http.ResponseWriter, r *http.Request) {
	var in struct {
		ID string `json:"id"`
	}
	_ = decodeBody(r, &in)
	cfg := s.store.Snapshot()
	type result struct {
		ID    string `json:"id"`
		Name  string `json:"name"`
		OK    bool   `json:"ok"`
		Error string `json:"error,omitempty"`
		Count int    `json:"count,omitempty"`
	}
	results := []result{}
	// 总时限 (v1.0.6)：订阅多了串行刷新不再无限等，45 秒封顶；
	// 预算用完的订阅明确报「超时跳过」，而不是让用户干等。
	totalCtx, totalCancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer totalCancel()
	for _, sub := range cfg.Subscriptions {
		if in.ID != "" && sub.ID != in.ID {
			continue
		}
		res := result{ID: sub.ID, Name: sub.Name}
		if totalCtx.Err() != nil {
			res.Error = "刷新超时，先跳过啦"
			results = append(results, res)
			continue
		}
		ctx, cancel := context.WithTimeout(totalCtx, 20*time.Second)
		name, sources, err := s.cms.FetchSubscription(ctx, sub.URL, sub.Kind)
		cancel()
		if err != nil {
			// Keep whatever sources we already have (important for the
			// built-in snapshot while the default URL is a placeholder).
			res.Error = err.Error()
		} else {
			if name != "" {
				sub.Name = name
			}
			if installed, err := s.store.addSubscriptionCounted(sub, sources); err != nil {
				res.Error = err.Error()
			} else {
				res.OK = true
				// Report what was actually installed after
				// deduplication, not what the file listed.
				res.Count = installed
			}
		}
		results = append(results, res)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results, "store": s.view()})
}

func (s *Server) handleToggleSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL     string `json:"url"`
		Enabled bool   `json:"enabled"`
	}
	if err := decodeBody(r, &in); err != nil || in.URL == "" {
		writeErr(w, http.StatusBadRequest, "缺少源地址")
		return
	}
	if err := s.store.SetSourceEnabled(in.URL, in.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleAddCustomSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	}
	if err := decodeBody(r, &in); err != nil || strings.TrimSpace(in.URL) == "" || strings.TrimSpace(in.Name) == "" {
		writeErr(w, http.StatusBadRequest, "名称和地址都要填哦")
		return
	}
	if err := s.store.AddCustomSourceChecked(strings.TrimSpace(in.Name), strings.TrimSpace(in.URL), "vod"); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleRemoveCustomSource(w http.ResponseWriter, r *http.Request) {
	var in struct {
		URL string `json:"url"`
	}
	if err := decodeBody(r, &in); err != nil || in.URL == "" {
		writeErr(w, http.StatusBadRequest, "缺少源地址")
		return
	}
	if err := s.store.RemoveCustomSource(in.URL); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleRestoreDefault(w http.ResponseWriter, r *http.Request) {
	if err := s.store.RestoreDefault(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

func (s *Server) handleResetSources(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ResetAllSources(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.view())
}

// --- content ----------------------------------------------------------------

func (s *Server) sourceOr404(w http.ResponseWriter, rawURL string) (Source, bool) {
	src, ok := s.store.FindSource(rawURL)
	if !ok {
		writeErr(w, http.StatusNotFound, "这个源不在列表里")
		return Source{}, false
	}
	return src, true
}

func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	kw := strings.TrimSpace(r.URL.Query().Get("wd"))
	if kw == "" {
		writeErr(w, http.StatusBadRequest, "想搜点啥？先输个名字吧")
		return
	}
	sources := s.store.EnabledVODSources()
	onStatus := func(u string, ok bool) {
		s.store.MarkStatus(u, ok, time.Now().Unix())
	}
	if r.URL.Query().Get("stream") == "1" {
		// Progressive search (test8): NDJSON, one group per line as each
		// source answers, then a done line. Fast sources render at once;
		// the per-source cap can be generous (12s) because slow sources
		// no longer block the page — they fold in when they land, and
		// the frontend re-ranks. Market-standard feel on weak mobile
		// networks, where a flat 6s cap judged slow-but-alive sources
		// 无响应 and a flat raise would make every search feel stuck.
		flusher, ok := w.(http.Flusher)
		if !ok {
			writeErr(w, http.StatusInternalServerError, "搜索通道不支持流式")
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		enc := json.NewEncoder(w)
		_ = enc.Encode(map[string]any{"total": len(sources)})
		flusher.Flush()
		s.cms.AggregateSearchStream(r.Context(), sources, kw, 12*time.Second, onStatus,
			func(idx int, g SearchGroup) {
				_ = enc.Encode(map[string]any{"group": g, "index": idx})
				flusher.Flush()
			})
		_ = enc.Encode(map[string]any{"done": true})
		flusher.Flush()
		return
	}
	groups, fallback := s.cms.AggregateSearch(r.Context(), sources, kw, 6*time.Second, onStatus)
	writeJSON(w, http.StatusOK, map[string]any{"groups": groups, "fallback": fallback})
}

// handleHot serves the home page's 热门推荐 (Douban hot, ≤10 items). Any
// failure is reported as a bare 502 with a short message; the frontend
// hides the section silently in that case.
func (s *Server) handleHot(w http.ResponseWriter, r *http.Request) {
	items, err := s.hotList(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, "热门没拉到")
		return
	}
	if items == nil {
		items = []HotItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

var errHotCached = errors.New("douban hot fetch failed recently")

func (s *Server) hotList(ctx context.Context) ([]HotItem, error) {
	s.hotMu.Lock()
	defer s.hotMu.Unlock()
	if s.hotDone {
		return s.hotItems, nil
	}
	if !s.hotFail.IsZero() && time.Since(s.hotFail) < 2*time.Minute {
		return nil, errHotCached
	}
	items, err := s.cms.DoubanHot(ctx)
	if err != nil {
		s.hotFail = time.Now()
		return nil, err
	}
	s.hotItems = items
	s.hotDone = true
	return items, nil
}

func (s *Server) handleCategories(w http.ResponseWriter, r *http.Request) {
	src, ok := s.sourceOr404(w, r.URL.Query().Get("src"))
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	cats, err := s.cms.Categories(ctx, src.URL)
	if err != nil {
		s.store.MarkStatus(src.URL, false, time.Now().Unix())
		writeErr(w, http.StatusBadGateway, "这个源的分类没拉到，待会儿再试试")
		return
	}
	s.store.MarkStatus(src.URL, true, time.Now().Unix())
	if cats == nil {
		cats = []Category{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"categories": cats,
		"channels":   channelsFor(cats),
	})
}

func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	src, ok := s.sourceOr404(w, r.URL.Query().Get("src"))
	if !ok {
		return
	}
	q := r.URL.Query()
	page, _ := strconv.Atoi(q.Get("pg"))
	if page < 1 {
		page = 1
	}
	f := browseFilter{
		Year: q.Get("year"), Area: q.Get("area"), Lang: q.Get("lang"),
		Genre: q.Get("genre"), Sort: q.Get("sort"),
	}
	channel := q.Get("channel")
	if channel != "" && !validChannel(channel) {
		channel = ""
	}
	// 全部 view hides short-drama floods unless the user explicitly
	// asked for that genre; a chosen category is shown as-is. Channel
	// views are the clean front door: short drama stays hidden there
	// too (reachable via 更多分类 / search).
	hideShort := (channel != "" || q.Get("t") == "") &&
		!strings.Contains(f.Genre, "短剧") && !strings.Contains(f.Genre, "漫剧")

	cacheKey := src.URL + "|" + q.Encode()
	s.browseMu.Lock()
	if s.browseCache == nil {
		s.browseCache = map[string]browseCacheEntry{}
	}
	if e, hit := s.browseCache[cacheKey]; hit && time.Since(e.at) < browseCacheTTL {
		s.browseMu.Unlock()
		writeJSON(w, http.StatusOK, e.res)
		return
	}
	s.browseMu.Unlock()

	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	fetch := func(ctx context.Context, pg int) (*cmsListResponse, error) {
		return s.cms.List(ctx, src.URL, q.Get("t"), pg)
	}
	var res *browseResult
	var err error
	if channel != "" && channel != "latest" {
		// Channel view: map the channel to this source's categories
		// and merge-scan them. No mapped category = empty channel
		// (frontend hides it; this is the race-safe answer).
		var cats []Category
		cats, err = s.cms.Categories(ctx, src.URL)
		if err == nil {
			ids := channelCatIDs(cats, channel)
			if len(ids) == 0 {
				res = &browseResult{
					Items: []VodItem{}, Page: page,
					SortAvail: map[string]bool{"hot": false, "score": false},
				}
			} else {
				cfetch := channelFetch(func(ctx context.Context, typeID string, pg int) (*cmsListResponse, error) {
					return s.cms.List(ctx, src.URL, typeID, pg)
				}, ids)
				res, err = scanBrowseCap(ctx, cfetch, page, f, hideShort, channelMaxRounds(len(ids)))
			}
		}
	} else if !f.active() && !hideShort {
		// Legacy path: chosen category, no filters — one page direct.
		var resp *cmsListResponse
		resp, err = fetch(ctx, page)
		if err == nil {
			items := resp.List
			if items == nil {
				items = []VodItem{}
			}
			res = &browseResult{
				Items: items, Page: resp.Page, PageCount: resp.PageCount,
				Total: resp.Total, Scanned: 1,
				SortAvail: map[string]bool{"hot": false, "score": false},
			}
			for _, it := range items {
				if it.Hits > 0 {
					res.SortAvail["hot"] = true
				}
				if it.Score > 0 {
					res.SortAvail["score"] = true
				}
			}
			if resp.PageCount == 0 || page < resp.PageCount {
				res.NextPg = page + 1
				res.HasMore = true
			}
		}
	} else {
		res, err = scanBrowse(ctx, fetch, page, f, hideShort)
	}
	if err != nil {
		s.store.MarkStatus(src.URL, false, time.Now().Unix())
		writeErr(w, http.StatusBadGateway, "这一页没拉到，待会儿再试试")
		return
	}
	s.store.MarkStatus(src.URL, true, time.Now().Unix())
	s.browseMu.Lock()
	if len(s.browseCache) > 64 {
		s.browseCache = map[string]browseCacheEntry{}
	}
	s.browseCache[cacheKey] = browseCacheEntry{at: time.Now(), res: res}
	s.browseMu.Unlock()
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDetail(w http.ResponseWriter, r *http.Request) {
	src, ok := s.sourceOr404(w, r.URL.Query().Get("src"))
	if !ok {
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		writeErr(w, http.StatusBadRequest, "缺少 id")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	detail, err := s.cms.Detail(ctx, src.URL, id)
	if err != nil {
		s.store.MarkStatus(src.URL, false, time.Now().Unix())
		writeErr(w, http.StatusBadGateway, "详情没拉到，待会儿再试试")
		return
	}
	s.store.MarkStatus(src.URL, true, time.Now().Unix())
	writeJSON(w, http.StatusOK, detail)
}

// --- settings / favorites ----------------------------------------------------

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.store.Snapshot().Settings)
}

func (s *Server) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var st Settings
	if err := decodeBody(r, &st); err != nil {
		writeErr(w, http.StatusBadRequest, "设置格式不对")
		return
	}
	st.CareLevel = normalizeCareLevel(st.CareLevel)
	st.HomeShow = normalizeHomeShow(st.HomeShow)
	if err := s.store.UpdateSettings(st); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, st)
}

func (s *Server) handleGetFavorites(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"favorites": s.store.Snapshot().Favorites})
}

func (s *Server) handleToggleFavorite(w http.ResponseWriter, r *http.Request) {
	var item FavItem
	if err := decodeBody(r, &item); err != nil || item.VodID == "" {
		writeErr(w, http.StatusBadRequest, "收藏内容不完整")
		return
	}
	item.AddedAt = time.Now().Unix()
	added, err := s.store.ToggleFavorite(item)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"favorited": added, "favorites": s.store.Snapshot().Favorites})
}

// --- 配置备份（round 15） ------------------------------------------------------
//
// The zip is produced and consumed here, at store level, so the whole
// format is testable headless. The Windows GUI layer only adds native
// file dialogs around these endpoints: it fetches the export zip and
// writes it where the user picked, and posts a picked file's bytes to
// the import endpoint. (WebView2 download/upload behavior is never
// involved.)

func (s *Server) handleExportBackup(w http.ResponseWriter, r *http.Request) {
	data, name, err := s.store.ExportBackup()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", "attachment; filename*=UTF-8''"+url.PathEscape(name))
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handleImportBackup(w http.ResponseWriter, r *http.Request) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBackupBytes+1))
	if err != nil || len(data) > maxBackupBytes {
		writeErr(w, http.StatusBadRequest, "备份文件没传完整，再试一次吧")
		return
	}
	if err := s.store.ImportBackup(data); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// --- 观看历史 (v1.0.6) ---------------------------------------------------------

func (s *Server) historyView() map[string]any {
	dir, isDefault := s.store.HistoryDir()
	return map[string]any{
		"entries":   s.store.HistoryEntries(),
		"dir":       dir,
		"isDefault": isDefault,
	}
}

func (s *Server) handleGetHistory(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.historyView())
}

func (s *Server) handleRecordHistory(w http.ResponseWriter, r *http.Request) {
	var e HistoryEntry
	if err := decodeBody(r, &e); err != nil {
		writeErr(w, http.StatusBadRequest, "历史记录格式不对")
		return
	}
	if e.UpdatedAt == 0 {
		e.UpdatedAt = time.Now().Unix()
	}
	entries, err := s.store.RecordHistory(e)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleImportHistory(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Entries []HistoryEntry `json:"entries"`
	}
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "历史记录格式不对")
		return
	}
	entries, err := s.store.ImportHistory(in.Entries)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleRemoveHistory(w http.ResponseWriter, r *http.Request) {
	var in struct {
		SourceURL string `json:"sourceUrl"`
		VodID     string `json:"vodId"`
	}
	if err := decodeBody(r, &in); err != nil || in.SourceURL == "" || in.VodID == "" {
		writeErr(w, http.StatusBadRequest, "缺少要删除的记录")
		return
	}
	entries, err := s.store.RemoveHistory(in.SourceURL, in.VodID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": entries})
}

func (s *Server) handleClearHistory(w http.ResponseWriter, r *http.Request) {
	if err := s.store.ClearHistory(); err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, s.historyView())
}

func (s *Server) handleSetHistoryDir(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Dir string `json:"dir"`
	}
	if err := decodeBody(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, "保存位置格式不对")
		return
	}
	dir, entries, err := s.store.SetHistoryDir(in.Dir)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"entries":   entries,
		"dir":       dir,
		"isDefault": in.Dir == "",
	})
}
