package app

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// --- 观看历史 (v1.0.6) -------------------------------------------------------
//
// Requested by Si's friend, the first real user: keep a proper watch
// history, stored locally, in a place the user can change, that an
// app update can never lose. Until now the only record was the
// resume map in the WebView2 profile's localStorage — one cache
// clear away from gone. History now lives in a backend-owned file
// (history.json), the 继续观看 strip is derived from it, and the
// frontend migrates any legacy localStorage entries up on first run.
//
// The file lives in the config dir by default. When the user picks
// another location, history moves into a MeowWatch_history folder
// inside it (a bare history.json dropped in the user's folder would
// be anonymous clutter), and the move is a move: the file is cut
// from the old location, not copied. A history file already at the
// target is merged in first (newest wins per video), so switching
// back and forth never loses entries.

type HistoryEntry struct {
	// SourceURL/Source are plaintext in memory and on the local API;
	// history.json stores both as mw1: ciphertext (see
	// saveHistoryLocked / loadHistoryFile), exactly like config.json.
	// Source holds the DISPLAY name for default sources （默认源N),
	// never the real name (normalizeStoredSourceRef).
	SourceURL string `json:"sourceUrl"`
	Source    string `json:"source"`
	VodID     string `json:"vodId"`
	Name      string `json:"name"`
	Pic       string `json:"pic"`
	Line      int    `json:"line"`
	Ep        int    `json:"ep"`
	EpName    string `json:"epName"`
	Pos       int    `json:"pos"`       // seconds into the episode
	UpdatedAt int64  `json:"updatedAt"` // unix seconds
}

const historyFileName = "history.json"
const historyCap = 200

func historyKey(e HistoryEntry) string { return e.SourceURL + "|" + e.VodID }

// initHistory resolves the effective history directory from settings
// and loads the file there. A custom dir that has vanished falls back
// to the config dir for this run (the setting itself is left alone —
// the folder may come back, e.g. a removable drive).
func (s *Store) initHistory() {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.histDir = s.dir
	if custom := strings.TrimSpace(s.cfg.Settings.HistoryDir); custom != "" {
		if filepath.IsAbs(custom) {
			if err := os.MkdirAll(custom, 0o755); err == nil {
				s.histDir = custom
			}
		}
	}
	entries, needsResave := loadHistoryFile(filepath.Join(s.histDir, historyFileName), s.cfg.Sources)
	s.hist = entries
	if needsResave {
		// Old plaintext history.json (or entries still carrying a
		// default source's real name): rewrite it encrypted right
		// away instead of waiting for the next play to migrate.
		// Best effort — a failed rewrite retries next launch, the
		// in-memory entries are already correct.
		_ = s.saveHistoryLocked()
	}
}

// loadHistoryFile reads history.json, decrypting sourceUrl/source.
// It reports needsResave when the file held plaintext (pre-encryption
// format) or a default source's real name, so the caller can
// proactively rewrite it. Ciphertext that fails to decrypt is kept
// byte-for-byte in memory — saveHistoryLocked passes it through
// untouched — and display layers mask it (HistoryEntries).
func loadHistoryFile(path string, cfgSources []Source) ([]HistoryEntry, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return []HistoryEntry{}, false
	}
	out := decodeListTolerant[HistoryEntry](data)
	if out == nil {
		return []HistoryEntry{}, false
	}
	needsResave := false
	for i := range out {
		for _, field := range []*string{&out[i].SourceURL, &out[i].Source} {
			v := *field
			if v == "" {
				continue
			}
			if !isEncryptedSourceAddr(v) {
				needsResave = true
				continue
			}
			if plain, err := decryptSourceAddr(v); err == nil {
				*field = plain
			}
		}
		// Entries recorded before display-name storage may carry a
		// default source's real name; normalize (and resave) those
		// too. Undecryptable ciphertext is left alone.
		if !isEncryptedSourceAddr(out[i].Source) {
			if disp := displaySourceName(out[i].SourceURL, out[i].Source, cfgSources); disp != out[i].Source {
				out[i].Source = disp
				needsResave = true
			}
		}
	}
	return out, needsResave
}

func (s *Store) saveHistoryLocked() error {
	// Disk form: sourceUrl + source encrypted, like config.json.
	// encryptSourceAddr passes existing mw1: through, so an entry
	// whose ciphertext failed to decrypt survives byte-for-byte.
	disk := cloneSlice(s.hist)
	for i := range disk {
		disk[i].SourceURL = encryptSourceAddr(disk[i].SourceURL)
		disk[i].Source = encryptSourceAddr(disk[i].Source)
	}
	data, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.histDir, 0o755); err != nil {
		return err
	}
	tmp := filepath.Join(s.histDir, historyFileName+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.histDir, historyFileName))
}

// HistoryEntries returns a copy of the history, newest first. The
// copy's Source is display-resolved: default sources show as
// 默认源N even if the source was deleted or changed address since
// recording, and undecryptable mw1: ciphertext is masked. Internal
// entries (and therefore the resume key sourceUrl|vodId) are
// untouched.
func (s *Store) HistoryEntries() []HistoryEntry {
	s.mu.Lock()
	sources := cloneSlice(s.cfg.Sources)
	s.mu.Unlock()
	s.histMu.Lock()
	defer s.histMu.Unlock()
	out := cloneSlice(s.hist)
	for i := range out {
		out[i].Source = displaySourceName(out[i].SourceURL, out[i].Source, sources)
	}
	return out
}

// HistoryDir reports the folder history is currently stored in and
// whether that is the default (config dir).
func (s *Store) HistoryDir() (string, bool) {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	return s.histDir, s.histDir == s.dir
}

// RecordHistory upserts one entry (front of the list), trims to the
// cap and persists. Returns the full updated list.
func (s *Store) RecordHistory(e HistoryEntry) ([]HistoryEntry, error) {
	if e.SourceURL == "" || e.VodID == "" {
		return nil, errors.New("历史记录不完整")
	}
	s.mu.Lock()
	sources := cloneSlice(s.cfg.Sources)
	s.mu.Unlock()
	e.SourceURL, e.Source = normalizeStoredSourceRef(e.SourceURL, e.Source, sources)
	s.histMu.Lock()
	key := historyKey(e)
	out := make([]HistoryEntry, 0, len(s.hist)+1)
	out = append(out, e)
	for _, old := range s.hist {
		if historyKey(old) != key {
			out = append(out, old)
		}
	}
	if len(out) > historyCap {
		out = out[:historyCap]
	}
	s.hist = out
	if err := s.saveHistoryLocked(); err != nil {
		s.histMu.Unlock()
		return nil, err
	}
	s.histMu.Unlock()
	return s.HistoryEntries(), nil
}

// ImportHistory merges entries in (the localStorage migration): an
// imported entry is kept only when no entry for the same video exists
// or the imported one is newer.
func (s *Store) ImportHistory(entries []HistoryEntry) ([]HistoryEntry, error) {
	s.mu.Lock()
	sources := cloneSlice(s.cfg.Sources)
	s.mu.Unlock()
	for i := range entries {
		entries[i].SourceURL, entries[i].Source = normalizeStoredSourceRef(entries[i].SourceURL, entries[i].Source, sources)
	}
	s.histMu.Lock()
	byKey := map[string]HistoryEntry{}
	for _, e := range s.hist {
		byKey[historyKey(e)] = e
	}
	for _, e := range entries {
		if e.SourceURL == "" || e.VodID == "" {
			continue
		}
		k := historyKey(e)
		if old, ok := byKey[k]; !ok || e.UpdatedAt > old.UpdatedAt {
			byKey[k] = e
		}
	}
	merged := mergeHistoryMaps(byKey)
	s.hist = merged
	if err := s.saveHistoryLocked(); err != nil {
		s.histMu.Unlock()
		return nil, err
	}
	s.histMu.Unlock()
	return s.HistoryEntries(), nil
}

// mergeHistoryMaps flattens a key→entry map into the canonical
// newest-first, capped list.
func mergeHistoryMaps(byKey map[string]HistoryEntry) []HistoryEntry {
	out := make([]HistoryEntry, 0, len(byKey))
	for _, e := range byKey {
		out = append(out, e)
	}
	sortHistory(out)
	if len(out) > historyCap {
		out = out[:historyCap]
	}
	return out
}

func sortHistory(es []HistoryEntry) {
	for i := 1; i < len(es); i++ {
		for j := i; j > 0 && es[j].UpdatedAt > es[j-1].UpdatedAt; j-- {
			es[j], es[j-1] = es[j-1], es[j]
		}
	}
}

// RemoveHistory deletes one entry.
func (s *Store) RemoveHistory(sourceURL, vodID string) ([]HistoryEntry, error) {
	if plain, err := decryptSourceAddr(sourceURL); err == nil {
		sourceURL = plain
	}
	s.histMu.Lock()
	key := sourceURL + "|" + vodID
	out := make([]HistoryEntry, 0, len(s.hist))
	for _, e := range s.hist {
		if historyKey(e) != key {
			out = append(out, e)
		}
	}
	s.hist = out
	if err := s.saveHistoryLocked(); err != nil {
		s.histMu.Unlock()
		return nil, err
	}
	s.histMu.Unlock()
	return s.HistoryEntries(), nil
}

// ClearHistory empties the history.
func (s *Store) ClearHistory() error {
	s.histMu.Lock()
	defer s.histMu.Unlock()
	s.hist = []HistoryEntry{}
	return s.saveHistoryLocked()
}

const historyFolderName = "MeowWatch_history"

// SetHistoryDir moves history storage ("" = back to the config dir).
// dir is the folder the user picked; the actual storage folder is a
// MeowWatch_history folder inside it (unless they picked one already
// so named). The move is a cut, not a copy: once the merged history
// is written at the target, the old file is deleted — and a
// MeowWatch_history folder left empty by the move is removed too.
// The target must be usable: created if needed, and write-tested.
// The persisted setting is the effective storage folder.
func (s *Store) SetHistoryDir(dir string) (string, []HistoryEntry, error) {
	target := s.dir
	if strings.TrimSpace(dir) != "" {
		picked := strings.TrimSpace(dir)
		if !filepath.IsAbs(picked) {
			return "", nil, errors.New("保存位置得是一个完整路径哦")
		}
		target = picked
		if filepath.Base(picked) != historyFolderName {
			target = filepath.Join(picked, historyFolderName)
		}
		if err := os.MkdirAll(target, 0o755); err != nil {
			return "", nil, errors.New("这个文件夹建不出来，换个位置试试吧")
		}
		probe := filepath.Join(target, ".meowwatch-write-test")
		if err := os.WriteFile(probe, []byte("ok"), 0o644); err != nil {
			return "", nil, errors.New("这个文件夹写不进去，换个位置试试吧")
		}
		_ = os.Remove(probe)
	}

	s.histMu.Lock()
	oldDir := s.histDir
	byKey := map[string]HistoryEntry{}
	targetEntries, _ := loadHistoryFile(filepath.Join(target, historyFileName), s.cfg.Sources)
	for _, e := range targetEntries {
		byKey[historyKey(e)] = e
	}
	for _, e := range s.hist {
		k := historyKey(e)
		if old, ok := byKey[k]; !ok || e.UpdatedAt >= old.UpdatedAt {
			byKey[k] = e
		}
	}
	s.hist = mergeHistoryMaps(byKey)
	s.histDir = target
	err := s.saveHistoryLocked()
	s.histMu.Unlock()
	if err != nil {
		return "", nil, err
	}
	if oldDir != target {
		// 剪切，不是复制：旧位置的文件搬走后删掉；如果旧位置是
		// MeowWatch_history 文件夹且已经空了，文件夹一并收走。
		_ = os.Remove(filepath.Join(oldDir, historyFileName))
		if filepath.Base(oldDir) == historyFolderName {
			_ = os.Remove(oldDir) // only succeeds when empty
		}
	}

	setting := ""
	if target != s.dir {
		setting = target
	}
	if err := s.mutate(func(cfg *Config) { cfg.Settings.HistoryDir = setting }); err != nil {
		return "", nil, err
	}
	return target, s.HistoryEntries(), nil
}
