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
}

func NewServer(store *Store, assets fs.FS) *Server {
	return &Server{
		store:  store,
		cms:    NewCMSClient(),
		proxy:  NewProxyHandler(),
		probe:  NewProbeHandler(),
		assets: assets,
		upd:    &updater{phase: "idle"},
	}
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
			if err := s.store.AddSubscription(sub, sources); err != nil {
				res.Error = err.Error()
			} else {
				res.OK = true
				res.Count = len(sources)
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
	groups, fallback := s.cms.AggregateSearch(r.Context(), sources, kw, 6*time.Second, func(u string, ok bool) {
		s.store.MarkStatus(u, ok, time.Now().Unix())
	})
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
	writeJSON(w, http.StatusOK, map[string]any{"categories": cats})
}

func (s *Server) handleBrowse(w http.ResponseWriter, r *http.Request) {
	src, ok := s.sourceOr404(w, r.URL.Query().Get("src"))
	if !ok {
		return
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("pg"))
	if page < 1 {
		page = 1
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	resp, err := s.cms.List(ctx, src.URL, r.URL.Query().Get("t"), page)
	if err != nil {
		s.store.MarkStatus(src.URL, false, time.Now().Unix())
		writeErr(w, http.StatusBadGateway, "这一页没拉到，待会儿再试试")
		return
	}
	s.store.MarkStatus(src.URL, true, time.Now().Unix())
	items := resp.List
	if items == nil {
		items = []VodItem{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"items": items, "page": resp.Page, "pagecount": resp.PageCount, "total": resp.Total,
	})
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
