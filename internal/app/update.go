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
var Version = "1.1.0"

// BuildDate is the running build's release date (YYYY-MM-DD), the
// same value the release's version.json carries in its date field.
// Same-version hotfixes are told apart by date, so EVERY release or
// hotfix build must bump this (or override it at build time with
// -ldflags "-X litv/internal/app.BuildDate=YYYY-MM-DD") to match the
// manifest date it ships with — otherwise that build will prompt for
// its own hotfix again, or never see the next one.
var BuildDate = "2026-12-18"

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
	// Android is the phone APK's block (v1.1 在线更新). Optional and
	// independent: the three platforms version separately （安卓
	// 1.0.1 while Windows is 1.0.8), so the APK carries its own
	// version/versionCode/size/hash/downloads. Old clients ignore
	// the unknown field; a missing or invalid block simply means
	// "no Android update offered" and never invalidates the rest
	// of the manifest. TV has no block — it stays on U-disk updates.
	Android *AndroidManifest `json:"android,omitempty"`
}

// AndroidManifest is version.json's "android" block: everything the
// phone needs to download and verify an APK. versionCode is the
// comparison that matters (Android's own monotonic counter); the
// release process must bump it with every published APK and fill
// size/sha256/downloads from the actual built file.
type AndroidManifest struct {
	Version     string           `json:"version"`
	VersionCode int              `json:"versionCode"`
	Notes       string           `json:"notes,omitempty"`
	Size        int64            `json:"size"`
	SHA256      string           `json:"sha256"`
	Downloads   []DownloadSource `json:"downloads"`
}

// validAndroidManifest reports whether the android block is complete
// enough to offer a download. Unlike validManifest it is not a gate
// on the whole manifest — an incomplete android block (e.g. the
// placeholder shipped before the first online-update release) just
// means no Android update is offered.
func validAndroidManifest(a *AndroidManifest) bool {
	if a == nil || strings.TrimSpace(a.Version) == "" || a.VersionCode <= 0 {
		return false
	}
	if a.Size <= 0 || len(a.SHA256) != 64 {
		return false
	}
	if _, err := hex.DecodeString(a.SHA256); err != nil {
		return false
	}
	if len(a.Downloads) == 0 {
		return false
	}
	for _, d := range a.Downloads {
		if !strings.HasPrefix(d.URL, "https://") && !strings.HasPrefix(d.URL, "http://") {
			return false
		}
	}
	return true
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
		// Slow-source failover (v1.1) only makes sense while an
		// untried source remains: the last source is never aborted
		// for slowness, because a slow finish beats no finish.
		err := downloadAttempt(ctx, src, dest, wantSize, progress, k < len(sources)-1)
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

// --- slow-source failover (v1.1 item 8) -----------------------------------
//
// The stall watchdog below only fires on 20s of NO data. The failure
// Scott actually hit (2026-12-18) was a trickle: GitHub delivering
// just enough bytes to keep resetting the watchdog while the update
// crawled. So an attempt now also aborts — handing over to the next
// source, which resumes from the .part file via Range — when its
// trailing-window average speed stays under a floor:
//
//   - window: 15s of samples (the attempt must have run that long,
//     so connection ramp-up never triggers it);
//   - floor: 80 KiB/s average over the window (the ~8MB exe would
//     take >100s at that rate; the Gitee mirror is normally far
//     faster domestically, and even if it is not, it gets its own
//     window before being judged);
//   - only while >1MiB remains (nearly-done downloads just finish);
//   - only when another untried source exists (enforced by the
//     caller via allowSlowAbort) — the last source may trickle as
//     long as it keeps making progress.
//
// Vars, not consts, so tests can shrink the window.
var (
	slowWindow        = 15 * time.Second
	slowFloorBytesSec = int64(80 << 10)
	slowMinRemaining  = int64(1 << 20)
)

var errSlowSource = errors.New("下载太慢，切换下载源")

// dlSample is one (time, bytes-on-disk) observation of a download.
type dlSample struct {
	at   time.Time
	have int64
}

// slowFailoverDue is the pure判定： given the attempt's samples
// (oldest first), the current time and bytes remaining, should this
// attempt be abandoned for the next source? See the parameters
// above. Samples must span the full window — a young attempt is
// never judged.
func slowFailoverDue(samples []dlSample, now time.Time, remaining int64) bool {
	if remaining <= slowMinRemaining || len(samples) < 2 {
		return false
	}
	windowStart := now.Add(-slowWindow)
	// Baseline: bytes on disk at the window start, interpolated
	// between the samples bracketing it (samples land ~1s apart, so
	// an exact-edge sample rarely exists). If the attempt has not
	// been running a full window, no sample precedes the window
	// start and we do not judge yet.
	var base, next *dlSample
	for i := range samples {
		if samples[i].at.After(windowStart) {
			next = &samples[i]
			break
		}
		base = &samples[i]
	}
	if base == nil {
		return false
	}
	latest := samples[len(samples)-1]
	span := latest.at.Sub(windowStart).Seconds()
	if span < slowWindow.Seconds()*0.8 {
		return false // latest sample too stale to judge the window
	}
	haveAtStart := float64(base.have)
	if next != nil && next.at.After(base.at) {
		frac := float64(windowStart.Sub(base.at)) / float64(next.at.Sub(base.at))
		haveAtStart += float64(next.have-base.have) * frac
	}
	avg := (float64(latest.have) - haveAtStart) / span
	return avg < float64(slowFloorBytesSec)
}

// downloadAttempt makes one resume-aware attempt against one source.
func downloadAttempt(ctx context.Context, src DownloadSource, dest string, wantSize int64, progress progressFunc, allowSlowAbort bool) error {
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

	// Watchdog, two triggers, both kill this attempt so the caller
	// can fail over to the next source (resuming from the .part):
	//   - stall: no bytes for 20 seconds;
	//   - trickle (v1.1): trailing-window average under the floor —
	//     see slowFailoverDue. Only when allowSlowAbort.
	var lastBeat atomic.Int64
	lastBeat.Store(time.Now().UnixNano())
	var slowAborted atomic.Bool
	var sampleMu sync.Mutex
	samples := []dlSample{{at: time.Now(), have: have}}
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(time.Second)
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
				if allowSlowAbort && wantSize > 0 {
					sampleMu.Lock()
					snap := append([]dlSample(nil), samples...)
					sampleMu.Unlock()
					remaining := wantSize - snap[len(snap)-1].have
					if slowFailoverDue(snap, now, remaining) {
						slowAborted.Store(true)
						cancel()
						return
					}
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
	lastSample := time.Now()
	// ~10 samples per slow window (1s at the production 15s window),
	// so the判定 always has a fresh latest sample to judge with.
	sampleEvery := slowWindow / 10
	if sampleEvery > time.Second {
		sampleEvery = time.Second
	}
	if sampleEvery < 50*time.Millisecond {
		sampleEvery = 50 * time.Millisecond
	}
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return werr
			}
			have += int64(n)
			now := time.Now()
			lastBeat.Store(now.UnixNano())
			if now.Sub(lastSample) >= sampleEvery {
				lastSample = now
				sampleMu.Lock()
				samples = append(samples, dlSample{at: now, have: have})
				// Keep a little more than one window of history.
				cutoff := now.Add(-slowWindow - 5*time.Second)
				drop := 0
				for drop < len(samples)-1 && samples[drop+1].at.Before(cutoff) {
					drop++
				}
				samples = samples[drop:]
				sampleMu.Unlock()
			}
			if progress != nil {
				progress(have, total, src.Source)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if slowAborted.Load() {
				return errSlowSource
			}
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
	// kind distinguishes what is being downloaded: "" / "exe" for
	// the Windows self-swap, "apk" for the Android package the
	// shell hands to the system installer. The apply endpoints
	// refuse the other kind, so a ready APK can never be swapped
	// over the running exe or vice versa.
	kind string
	// speedBps is an EMA of the current download rate for the UI.
	speedBps   int64
	lastProgAt time.Time
	lastProgN  int64
}

// noteProgressLocked folds one progress callback into the state,
// deriving the EMA speed. Caller holds s.upd.mu.
func (s *Server) noteProgressLocked(downloaded, total int64, source string) {
	now := time.Now()
	if !s.upd.lastProgAt.IsZero() && downloaded > s.upd.lastProgN {
		if dt := now.Sub(s.upd.lastProgAt).Seconds(); dt > 0.2 {
			inst := int64(float64(downloaded-s.upd.lastProgN) / dt)
			if s.upd.speedBps == 0 {
				s.upd.speedBps = inst
			} else {
				s.upd.speedBps = (s.upd.speedBps*7 + inst*3) / 10
			}
			s.upd.lastProgAt = now
			s.upd.lastProgN = downloaded
		}
	} else {
		s.upd.lastProgAt = now
		s.upd.lastProgN = downloaded
	}
	s.upd.downloaded = downloaded
	s.upd.total = total
	s.upd.source = source
}

func (s *Server) updateSnapshotLocked() map[string]any {
	out := map[string]any{
		"current":    Version,
		"phase":      s.upd.phase,
		"downloaded": s.upd.downloaded,
		"total":      s.upd.total,
		"source":     s.upd.source,
		"error":      s.upd.err,
		"kind":       s.upd.kind,
		"speedBps":   s.upd.speedBps,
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
	s.runDownload("exe", m.Downloads, start, part, m.Size, m.SHA256, nil)
	writeJSON(w, http.StatusOK, s.updateSnapshot())
}

// runDownload drives one background download (exe or apk) through
// the shared updater state machine: resumable, source failover,
// slow-source failover, SHA-256 verified. onReady, when set, runs
// after verification (the APK path renames .part to its final name
// there); its failure is a download error like any other.
func (s *Server) runDownload(kind string, downloads []DownloadSource, start int, dest string, size int64, sha string, onReady func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	s.upd.mu.Lock()
	s.upd.phase = "downloading"
	s.upd.kind = kind
	s.upd.err = ""
	s.upd.cancel = cancel
	s.upd.total = size
	s.upd.source = downloads[start].Source
	s.upd.downloaded = 0
	s.upd.speedBps = 0
	s.upd.lastProgAt = time.Time{}
	s.upd.lastProgN = 0
	if fi, err := os.Stat(dest); err == nil {
		s.upd.downloaded = fi.Size()
	}
	s.upd.mu.Unlock()

	go func() {
		err := downloadWithFailover(ctx, downloads, start, dest, size, sha,
			func(downloaded, total int64, source string) {
				s.upd.mu.Lock()
				s.noteProgressLocked(downloaded, total, source)
				s.upd.mu.Unlock()
			})
		if err == nil && onReady != nil {
			err = onReady()
		}
		s.upd.mu.Lock()
		defer s.upd.mu.Unlock()
		s.upd.cancel = nil
		s.upd.speedBps = 0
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
	ready := s.upd.phase == "ready" && s.upd.kind != "apk"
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

// --- Android online update (v1.1 item 8) ----------------------------------
//
// The phone flow mirrors Windows up to the last step: the manifest's
// android block (version.json) is checked by the frontend against
// the installed versionCode (bridge), the APK downloads through the
// same resumable/failover/hash-verified machinery into
// <configDir>/update/MeowWatch-update.apk, and then the Android
// shell (MainActivity) hands that file to the system installer,
// which does the signature-checked overlay install. The backend
// never installs anything itself. TV is excluded at every layer:
// no android block is offered to it (frontend), the bridge refuses,
// and the TV manifest declares no install permission/provider.
//
// Coordinator routes:
//   POST /api/update/android/start  -> s.handleAndroidUpdateStart
//   POST /api/update/android/apply  -> s.handleAndroidUpdateApply
// (check/status/cancel are the existing shared endpoints.)

// androidAPKName is the staged APK's file name inside
// <configDir>/update/. The shell's UpdateProvider serves exactly
// this name from filesDir/update/ — keep the two in sync.
const androidAPKName = "MeowWatch-update.apk"

func (s *Server) androidAPKPaths() (final, part string) {
	dir := filepath.Join(s.store.dir, "update")
	final = filepath.Join(dir, androidAPKName)
	return final, final + ".part"
}

// androidUpdatePlatformOK is the platform gate for the Android
// update endpoints. The backend cannot see which shell is calling
// (the page's ?platform= marker never reaches API calls), so the
// phone frontend must declare platform:"android" explicitly and
// anything else — TV, Windows, or a bare direct call — is refused.
// This is a guard against cross-platform accidents on a loopback
// API, not a security boundary: a local caller could forge the
// marker, exactly as it could call every other endpoint.
func androidUpdatePlatformOK(platform string) bool {
	return platform == "android"
}

func (s *Server) handleAndroidUpdateStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Source   string `json:"source"`
		Platform string `json:"platform"`
	}
	_ = decodeBody(r, &body)
	if !androidUpdatePlatformOK(body.Platform) {
		writeErr(w, http.StatusBadRequest, "安卓版更新只在安卓手机上可用")
		return
	}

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
	am := m.Android
	if !validAndroidManifest(am) {
		writeErr(w, http.StatusBadRequest, "安卓版更新还没开通")
		return
	}
	final, part := s.androidAPKPaths()
	if err := os.MkdirAll(filepath.Dir(final), 0o755); err != nil {
		writeErr(w, http.StatusInternalServerError, "更新失败")
		return
	}
	// Already downloaded and verified in an earlier session: go
	// straight to ready so the shell can install without re-fetching.
	if ok, err := verifyFileSHA(final, am.SHA256); err == nil && ok {
		s.upd.mu.Lock()
		s.upd.phase = "ready"
		s.upd.kind = "apk"
		s.upd.downloaded = am.Size
		s.upd.total = am.Size
		s.upd.err = ""
		s.upd.mu.Unlock()
		writeJSON(w, http.StatusOK, s.updateSnapshot())
		return
	}
	start := 0
	for i, d := range am.Downloads {
		if d.Source == body.Source {
			start = i
			break
		}
	}
	s.runDownload("apk", am.Downloads, start, part, am.Size, am.SHA256, func() error {
		// Verified .part becomes the installable file atomically.
		_ = os.Remove(final)
		return os.Rename(part, final)
	})
	writeJSON(w, http.StatusOK, s.updateSnapshot())
}

// handleAndroidUpdateApply reports the staged APK's path for the
// shell to install. It installs nothing itself — the shell owns the
// installer intent and the unknown-sources permission flow.
//
// Platform gate: the Android shell posts an EMPTY body here (and
// already refuses on TV itself), so an absent platform marker must
// stay acceptable or real installs break. A marker that is present
// but not "android" is refused, and the ready+kind=="apk" check
// below means a TV/Windows direct call can only ever succeed after
// a phone-gated start actually downloaded an APK.
func (s *Server) handleAndroidUpdateApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Platform string `json:"platform"`
	}
	_ = decodeBody(r, &body)
	if body.Platform != "" && !androidUpdatePlatformOK(body.Platform) {
		writeErr(w, http.StatusBadRequest, "安卓版更新只在安卓手机上可用")
		return
	}
	s.upd.mu.Lock()
	ready := s.upd.phase == "ready" && s.upd.kind == "apk"
	s.upd.mu.Unlock()
	if !ready {
		writeErr(w, http.StatusBadRequest, "更新还没下载完")
		return
	}
	final, _ := s.androidAPKPaths()
	if _, err := os.Stat(final); err != nil {
		writeErr(w, http.StatusBadRequest, "更新包不见了，请重新下载")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "path": final, "name": androidAPKName})
}
