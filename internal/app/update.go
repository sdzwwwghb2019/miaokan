package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// --- online update (round 27, v1.0.5) ---------------------------------------
//
// No update server of our own: the GitHub repo carries a small
// version.json manifest, and the exe itself travels as a Release asset
// on GitHub with a mirror on Gitee. The manifest lists the download
// URLs, so channels can appear or disappear without a client change.
// Downloads resume (.part file + Range), fail over between the
// manifest's sources, and are SHA-256-verified before the swap — so a
// mirror never has to be trusted, only the hash in the manifest does.

// Version is the running build's version. Releases bump it; the check
// compares it against the manifest with compareVersions.
var Version = "1.0.6.1"

// BuildDate is the running build's release date (YYYY-MM-DD), the
// same value the release's version.json carries in its date field.
// Same-version hotfixes are told apart by date, so EVERY release or
// hotfix build must bump this (or override it at build time with
// -ldflags "-X litv/internal/app.BuildDate=YYYY-MM-DD") to match the
// manifest date it ships with — otherwise that build will prompt for
// its own hotfix again, or never see the next one.
var BuildDate = "2026-12-12"

// RelaunchArg marks a process started by the updater's swap: it is
// the legitimate successor, so the single-instance claim (see main)
// waits for the old process to exit instead of deferring to it.
const RelaunchArg = "--from-update"

// Manifest channels: GitHub raw first, jsDelivr CDN second (jsDelivr
// serves repo files like version.json fine; it cannot serve Release
// assets, which is why the exe itself goes GitHub/Gitee instead).
// Package vars, not consts, so tests and test builds (-ldflags -X)
// can point them at a local server.
var manifestURLPrimary = "https://raw.githubusercontent.com/sdzwwwghb2019/miaokan/main/version.json"
var manifestURLBackup = "https://cdn.jsdelivr.net/gh/sdzwwwghb2019/miaokan@main/version.json"

// DownloadSource is one place the new exe can be fetched from.
type DownloadSource struct {
	Source string `json:"source"` // "github" | "gitee" | anything (UI labels the known ones)
	URL    string `json:"url"`
}

// Manifest is the parsed version.json from the repo root.
type Manifest struct {
	Version   string           `json:"version"`
	Date      string           `json:"date"`
	Notes     string           `json:"notes"`
	Size      int64            `json:"size"`
	SHA256    string           `json:"sha256"`
	Downloads []DownloadSource `json:"downloads"`
}

// parseVersion splits "1.0.10" into [1 0 10], tolerating a leading v
// and non-numeric components (read as 0).
func parseVersion(v string) []int {
	v = strings.TrimSpace(v)
	v = strings.TrimPrefix(strings.TrimPrefix(v, "v"), "V")
	parts := strings.Split(v, ".")
	out := make([]int, len(parts))
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err == nil {
			out[i] = n
		}
	}
	return out
}

// compareVersions returns -1, 0 or 1 comparing dotted versions
// numerically ("1.0.10" > "1.0.9"); missing components read as 0.
func compareVersions(a, b string) int {
	pa, pb := parseVersion(a), parseVersion(b)
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func validManifest(m *Manifest) bool {
	if m == nil || strings.TrimSpace(m.Version) == "" {
		return false
	}
	if len(m.SHA256) != 64 {
		return false
	}
	if _, err := hex.DecodeString(m.SHA256); err != nil {
		return false
	}
	if len(m.Downloads) == 0 {
		return false
	}
	for _, d := range m.Downloads {
		if !strings.HasPrefix(d.URL, "https://") && !strings.HasPrefix(d.URL, "http://") {
			return false
		}
	}
	return true
}

// fetchManifest tries each manifest channel in order and returns the
// first manifest that parses and validates.
func fetchManifest(ctx context.Context) (*Manifest, error) {
	var lastErr error
	for _, u := range []string{manifestURLPrimary, manifestURLBackup} {
		if u == "" {
			continue
		}
		m, err := fetchManifestFrom(ctx, u)
		if err == nil {
			return m, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("没有可用的更新清单地址")
	}
	return nil, lastErr
}

func fetchManifestFrom(ctx context.Context, url string) (*Manifest, error) {
	cctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("清单请求返回 %s", resp.Status)
	}
	var m Manifest
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&m); err != nil {
		return nil, err
	}
	if !validManifest(&m) {
		return nil, errors.New("清单内容不完整")
	}
	return &m, nil
}

var errHashMismatch = errors.New("下载文件校验不通过")

type progressFunc func(downloaded, total int64, source string)

// downloadWithFailover downloads into dest using sources starting at
// index start (then wrapping through the rest). Each attempt resumes
// from dest's current size; an attempt that errors or stalls hands
// over to the next source. The completed file is SHA-256-verified —
// a mismatch deletes it and the next source starts from scratch.
func downloadWithFailover(ctx context.Context, sources []DownloadSource, start int, dest string, wantSize int64, wantSHA string, progress progressFunc) error {
	if len(sources) == 0 {
		return errors.New("清单里没有下载地址")
	}
	var lastErr error
	for k := 0; k < len(sources); k++ {
		src := sources[(start+k)%len(sources)]
		err := downloadAttempt(ctx, src, dest, wantSize, progress)
		if err == nil {
			ok, herr := verifyFileSHA(dest, wantSHA)
			if herr != nil {
				return herr
			}
			if ok {
				return nil
			}
			_ = os.Remove(dest)
			lastErr = errHashMismatch
			continue
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("下载失败")
	}
	return lastErr
}

// downloadAttempt makes one resume-aware attempt against one source.
func downloadAttempt(ctx context.Context, src DownloadSource, dest string, wantSize int64, progress progressFunc) error {
	var have int64
	if fi, err := os.Stat(dest); err == nil {
		have = fi.Size()
	}
	if wantSize > 0 {
		if have == wantSize {
			return nil // already whole; the caller verifies the hash
		}
		if have > wantSize {
			_ = os.Remove(dest)
			have = 0
		}
	}

	actx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(actx, http.MethodGet, src.URL, nil)
	if err != nil {
		return err
	}
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	client := &http.Client{Transport: &http.Transport{ResponseHeaderTimeout: 15 * time.Second}}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	appendMode := have > 0 && resp.StatusCode == http.StatusPartialContent
	switch {
	case appendMode:
		// Resuming, as planned.
	case resp.StatusCode == http.StatusOK:
		have = 0 // server ignored the Range header: start over
	case resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && wantSize > 0 && have == wantSize:
		return nil
	default:
		return fmt.Errorf("下载请求返回 %s", resp.Status)
	}
	flags := os.O_CREATE | os.O_WRONLY
	if appendMode {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(dest, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	// Stall watchdog: no bytes for 20 seconds kills this attempt so
	// the caller can fail over to the next source.
	var lastBeat atomic.Int64
	lastBeat.Store(time.Now().UnixNano())
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(5 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-actx.Done():
				return
			case now := <-t.C:
				if now.Sub(time.Unix(0, lastBeat.Load())) > 20*time.Second {
					cancel()
					return
				}
			}
		}
	}()

	total := wantSize
	if total <= 0 {
		total = have + resp.ContentLength
	}
	if progress != nil {
		progress(have, total, src.Source)
	}
	buf := make([]byte, 64*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			have += int64(n)
			lastBeat.Store(time.Now().UnixNano())
			if progress != nil {
				progress(have, total, src.Source)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return rerr
		}
	}
	if wantSize > 0 && have != wantSize {
		return fmt.Errorf("下载不完整（%d/%d 字节）", have, wantSize)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func verifyFileSHA(path, want string) (bool, error) {
	sum, err := fileSHA256(path)
	if err != nil {
		return false, err
	}
	return strings.EqualFold(sum, want), nil
}

// ownSHA256 hashes the running executable, computed once. The
// same-version hotfix check compares it against the manifest hash.
var ownSHA struct {
	sync.Once
	sum string
	err error
}

func ownSHA256() (string, error) {
	ownSHA.Once.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			ownSHA.err = err
			return
		}
		ownSHA.sum, ownSHA.err = fileSHA256(exe)
	})
	return ownSHA.sum, ownSHA.err
}

// updateAvailable reports whether the manifest offers something
// genuinely newer than the running build: either a higher version,
// or — the same-version hotfix — the same version number with a
// LATER manifest date and a different exe hash. The hotfix arm lets
// a fix ship under an unchanged version (Si 2026-12-10).
//
// The date guard matters because manifest mirrors lag: jsDelivr
// caches @main, so a build that just took the 12-12 hotfix can still
// be served the 12-11 manifest, whose hash differs — hash alone
// would prompt a downgrade, and accepting it would loop forever
// (Si 2026-12-12). Same version with an earlier or equal date is
// never an update, whatever the hash says; a manifest without a
// usable date cannot prove it is newer, so it does not prompt
// either. Builds already in the field without this check keep the
// old behavior until they take one update containing it.
func updateAvailable(m *Manifest, selfSHA string) bool {
	if m == nil {
		return false
	}
	switch compareVersions(m.Version, Version) {
	case 1:
		return true
	case 0:
		if !manifestDateAfter(m.Date, BuildDate) {
			return false
		}
		return selfSHA != "" && m.SHA256 != "" &&
			!strings.EqualFold(selfSHA, m.SHA256)
	}
	return false
}

// manifestDateAfter reports whether remote is a valid YYYY-MM-DD
// date strictly after local. Unparseable dates are never "after".
func manifestDateAfter(remote, local string) bool {
	r, err := time.Parse("2006-01-02", strings.TrimSpace(remote))
	if err != nil {
		return false
	}
	l, err := time.Parse("2006-01-02", strings.TrimSpace(local))
	if err != nil {
		return false
	}
	return r.After(l)
}

// updatePaths locates the running executable and its staging file.
func updatePaths() (exe, part string, err error) {
	exe, err = os.Executable()
	if err != nil {
		return "", "", err
	}
	return exe, exe + ".part", nil
}

// swapExecutable replaces the running executable with the staged
// download: current → sibling .old, staged → current, rolling back
// if the second rename fails. Windows allows renaming a running exe
// (just not deleting it), which is what makes the in-place swap
// possible. The .old copy is deleted by the NEW version the moment
// it starts (CleanupStaleUpdate) — the same way other apps' new
// builds clear out their predecessors — so after an update the
// folder holds only the new exe. (Parking the old exe in the temp
// dir instead was tried in round 28 and rejected twice over: moving
// a running exe across directories fails on real Windows machines,
// and the user wants deletion, not relocation.)
func swapExecutable(exePath, staged string) error {
	old := exePath + ".old"
	_ = os.Remove(old)
	if err := os.Rename(exePath, old); err != nil {
		return err
	}
	if err := os.Rename(staged, exePath); err != nil {
		_ = os.Rename(old, exePath)
		return err
	}
	_ = os.Chmod(exePath, 0o755) // matters on unix; harmless on Windows
	return nil
}

// CleanupStaleUpdate deletes the previous version's exe (.old) left
// next to the current one by a swap. Called once at startup; a
// leftover .part is deliberately kept so an interrupted download can
// resume. Right after a swap the old process may still be exiting —
// and Windows will not delete a running exe — so the removal
// retries quietly for a few seconds until the old process is gone.
func CleanupStaleUpdate() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	old := exe + ".old"
	go func() {
		for i := 0; i < 8; i++ {
			if err := os.Remove(old); err == nil || os.IsNotExist(err) {
				return
			}
			time.Sleep(2 * time.Second)
		}
	}()
}

// updater is the server-side update state machine. Phases:
// idle → available → downloading → ready → (apply restarts the app);
// error keeps the message for the UI; cancel returns to available.
type updater struct {
	mu         sync.Mutex
	phase      string
	manifest   *Manifest
	checkedAt  time.Time
	downloaded int64
	total      int64
	source     string
	err        string
	cancel     context.CancelFunc
}

func (s *Server) updateSnapshotLocked() map[string]any {
	out := map[string]any{
		"current":    Version,
		"phase":      s.upd.phase,
		"downloaded": s.upd.downloaded,
		"total":      s.upd.total,
		"source":     s.upd.source,
		"error":      s.upd.err,
	}
	if s.upd.manifest != nil {
		out["latest"] = s.upd.manifest
	}
	return out
}

func (s *Server) updateSnapshot() map[string]any {
	s.upd.mu.Lock()
	defer s.upd.mu.Unlock()
	return s.updateSnapshotLocked()
}

func (s *Server) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	force := r.URL.Query().Get("force") == "1"
	s.upd.mu.Lock()
	m := s.upd.manifest
	fresh := m != nil && time.Since(s.upd.checkedAt) < 10*time.Minute
	s.upd.mu.Unlock()

	if force || !fresh {
		fetched, err := fetchManifest(r.Context())
		if err != nil {
			if m == nil {
				// 失败细节只进日志；给前端的只有一句人话，界面上
				// 不出现 404 之类的技术字眼（Si 2026-12-08）。
				log.Printf("检查更新失败: %v", err)
				writeJSON(w, http.StatusOK, map[string]any{
					"current": Version, "available": false,
					"error": "更新失败",
				})
				return
			}
			// A cached manifest beats none; serve it silently.
		} else {
			m = fetched
			self, _ := ownSHA256()
			s.upd.mu.Lock()
			s.upd.manifest = fetched
			s.upd.checkedAt = time.Now()
			if s.upd.phase == "idle" || s.upd.phase == "available" {
				if updateAvailable(fetched, self) {
					s.upd.phase = "available"
				} else {
					s.upd.phase = "idle"
				}
			}
			s.upd.mu.Unlock()
		}
	}
	self, _ := ownSHA256()
	resp := map[string]any{
		"current":   Version,
		"available": updateAvailable(m, self),
	}
	if m != nil {
		resp["latest"] = m
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleUpdateStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source string `json:"source"`
	}
	_ = decodeBody(r, &body)

	s.upd.mu.Lock()
	if s.upd.phase == "downloading" {
		snap := s.updateSnapshotLocked()
		s.upd.mu.Unlock()
		writeJSON(w, http.StatusOK, snap)
		return
	}
	m := s.upd.manifest
	s.upd.mu.Unlock()
	if m == nil {
		fetched, err := fetchManifest(r.Context())
		if err != nil {
			log.Printf("检查更新失败: %v", err)
			writeErr(w, http.StatusBadGateway, "更新失败")
			return
		}
		m = fetched
		s.upd.mu.Lock()
		s.upd.manifest = fetched
		s.upd.checkedAt = time.Now()
		s.upd.mu.Unlock()
	}
	if self, _ := ownSHA256(); !updateAvailable(m, self) {
		writeErr(w, http.StatusBadRequest, "已经是最新版了")
		return
	}
	start := 0
	for i, d := range m.Downloads {
		if d.Source == body.Source {
			start = i
			break
		}
	}
	_, part, err := updatePaths()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.upd.mu.Lock()
	s.upd.phase = "downloading"
	s.upd.err = ""
	s.upd.cancel = cancel
	s.upd.total = m.Size
	s.upd.source = m.Downloads[start].Source
	s.upd.downloaded = 0
	if fi, err := os.Stat(part); err == nil {
		s.upd.downloaded = fi.Size()
	}
	s.upd.mu.Unlock()

	go func() {
		err := downloadWithFailover(ctx, m.Downloads, start, part, m.Size, m.SHA256,
			func(downloaded, total int64, source string) {
				s.upd.mu.Lock()
				s.upd.downloaded = downloaded
				s.upd.total = total
				s.upd.source = source
				s.upd.mu.Unlock()
			})
		s.upd.mu.Lock()
		defer s.upd.mu.Unlock()
		s.upd.cancel = nil
		switch {
		case err == nil:
			s.upd.phase = "ready"
		case errors.Is(err, context.Canceled):
			s.upd.phase = "available"
		default:
			s.upd.phase = "error"
			// 原始错误（网址、状态码、哈希）只记日志，状态接口
			// 对外只给一句人话。
			log.Printf("更新下载失败: %v", err)
			s.upd.err = "下载失败"
		}
	}()
	writeJSON(w, http.StatusOK, s.updateSnapshot())
}

func (s *Server) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.updateSnapshot())
}

func (s *Server) handleUpdateCancel(w http.ResponseWriter, r *http.Request) {
	s.upd.mu.Lock()
	if s.upd.cancel != nil {
		s.upd.cancel()
	}
	s.upd.mu.Unlock()
	writeJSON(w, http.StatusOK, s.updateSnapshot())
}

func (s *Server) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	s.upd.mu.Lock()
	ready := s.upd.phase == "ready"
	s.upd.mu.Unlock()
	if !ready {
		writeErr(w, http.StatusBadRequest, "更新还没下载完")
		return
	}
	exe, part, err := updatePaths()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	if err := swapExecutable(exe, part); err != nil {
		writeErr(w, http.StatusInternalServerError, "更新换装失败（软件所在文件夹可能不可写）："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	// Relaunch the new build, then exit. The response goes out first;
	// the new process picks its own free port, so the brief overlap is
	// harmless.
	go func() {
		time.Sleep(400 * time.Millisecond)
		cmd := exec.Command(exe, RelaunchArg)
		cmd.Dir = filepath.Dir(exe)
		_ = cmd.Start()
		time.Sleep(300 * time.Millisecond)
		os.Exit(0)
	}()
}
