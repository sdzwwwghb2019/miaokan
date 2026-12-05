package app

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 配置导入/导出（round 15）：源管理页的「配置备份」。导出把整份
// 配置打包成一个 zip —— config.json（完整现行配置）＋ homepics/
// 里的图片文件 ＋ 一张 backup-info.json（应用名、格式版本、导出
// 时间）；导入接受这个 zip，也接受一份裸的 config.json。
//
// 导入是严进宽出：
//   - 先严格校验（能解开、长得像喵看的配置），校验不过就友好拒绝，
//     现行配置一根汗毛都不动；
//   - 真要替换之前，先把当前配置另存为 config.backup-before-import.json；
//   - 替换走与启动完全相同的一条流水线（prepareConfig：归一化＋
//     设置迁移＋种子迁移，再对 homepics 对账），所以旧版本备份导
//     入后会被迁移到当前格式，而不是原样塞进来。

const backupFormatVersion = 1
const backupAppName = "喵看"

// preImportBackupName is where the pre-import safety copy of the
// current config goes (same directory as config.json).
const preImportBackupName = "config.backup-before-import.json"

// Size guards for reading backup files back in.
const (
	maxBackupConfigBytes = 16 << 20 // config.json entry
	maxBackupPicBytes    = 32 << 20 // one homepics entry (matches the upload cap)
	maxBackupPics        = 64       // entries under homepics/
	maxBackupBytes       = 128 << 20
)

// backupInfo is the little identity card inside an exported zip.
type backupInfo struct {
	App        string `json:"app"`
	Format     int    `json:"format"`
	ExportedAt string `json:"exportedAt"`
}

// BackupFileName is the suggested file name for an exported backup.
func BackupFileName(at time.Time) string {
	return fmt.Sprintf("%s配置备份-%s.zip", backupAppName, at.Format("20060102"))
}

// ExportBackup packs the full live config into a zip: config.json,
// the backup-info card, and every home-picture file the config lists
// (files that vanished from disk are skipped — the import side prunes
// their list entries anyway). Returns the zip bytes and the suggested
// file name.
func (s *Store) ExportBackup() ([]byte, string, error) {
	snap := s.Snapshot()
	cfgRaw, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return nil, "", errors.New("备份打包失败啦，再试一次吧")
	}
	infoRaw, err := json.MarshalIndent(backupInfo{
		App:        backupAppName,
		Format:     backupFormatVersion,
		ExportedAt: time.Now().Format(time.RFC3339),
	}, "", "  ")
	if err != nil {
		return nil, "", errors.New("备份打包失败啦，再试一次吧")
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	writeEntry := func(name string, data []byte) error {
		w, err := zw.Create(name)
		if err != nil {
			return err
		}
		_, err = w.Write(data)
		return err
	}
	if err := writeEntry("backup-info.json", infoRaw); err != nil {
		return nil, "", errors.New("备份打包失败啦，再试一次吧")
	}
	if err := writeEntry("config.json", cfgRaw); err != nil {
		return nil, "", errors.New("备份打包失败啦，再试一次吧")
	}
	for _, name := range snap.HomePics {
		data, err := os.ReadFile(s.HomePicPath(name))
		if err != nil {
			continue // file vanished; import-side prune drops the entry
		}
		if err := writeEntry("homepics/"+filepath.Base(name), data); err != nil {
			return nil, "", errors.New("备份打包失败啦，再试一次吧")
		}
	}
	if err := zw.Close(); err != nil {
		return nil, "", errors.New("备份打包失败啦，再试一次吧")
	}
	return buf.Bytes(), BackupFileName(time.Now()), nil
}

// parsedBackup is a fully validated backup, ready to apply: the
// decoded config (NOT yet run through the load pipeline), the raw
// config.json bytes (the pipeline's doubanHot probe needs them), and
// the home-picture files by base name.
type parsedBackup struct {
	cfg  *Config
	raw  []byte
	pics map[string][]byte
}

func isZipData(data []byte) bool {
	return bytes.HasPrefix(data, []byte("PK\x03\x04")) || // normal archive
		bytes.HasPrefix(data, []byte("PK\x05\x06")) // empty archive
}

func isPicExt(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif":
		return true
	}
	return false
}

func readZipEntry(f *zip.File, limit int64) ([]byte, error) {
	if int64(f.UncompressedSize64) > limit {
		return nil, errors.New("备份里的文件太大了，不像是喵看的备份")
	}
	rc, err := f.Open()
	if err != nil {
		return nil, errors.New("这个压缩包打不开，不像是喵看的备份")
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, errors.New("备份里的文件太大了，不像是喵看的备份")
	}
	return data, nil
}

// parseBackup validates a backup file WITHOUT touching any live
// state. Zip backups must carry a config.json entry (a backup-info
// card, when present and readable, must not be from a newer format);
// a bare config.json is validated the same way.
func parseBackup(data []byte) (*parsedBackup, error) {
	out := &parsedBackup{pics: map[string][]byte{}}
	raw := data
	if isZipData(data) {
		zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return nil, errors.New("这个压缩包打不开，不像是喵看的备份")
		}
		var infoRaw, cfgRaw []byte
		for _, f := range zr.File {
			name := strings.TrimPrefix(f.Name, "./")
			switch {
			case name == "config.json":
				b, err := readZipEntry(f, maxBackupConfigBytes)
				if err != nil {
					return nil, err
				}
				cfgRaw = b
			case name == "backup-info.json":
				b, err := readZipEntry(f, 1<<20)
				if err != nil {
					return nil, err
				}
				infoRaw = b
			case strings.HasPrefix(name, "homepics/"):
				base := filepath.Base(name)
				if base == "" || base == "." || base == ".." ||
					strings.ContainsAny(base, `/\`) || !isPicExt(base) {
					continue
				}
				if len(out.pics) >= maxBackupPics {
					continue
				}
				b, err := readZipEntry(f, maxBackupPicBytes)
				if err != nil {
					return nil, err
				}
				out.pics[base] = b
			}
		}
		if cfgRaw == nil {
			return nil, errors.New("这个压缩包里没有 config.json，不像是喵看的备份")
		}
		if infoRaw != nil {
			var info backupInfo
			if err := json.Unmarshal(infoRaw, &info); err == nil && info.Format > backupFormatVersion {
				return nil, errors.New("这份备份的格式太新啦，这个版本的喵看还读不了")
			}
		}
		raw = cfgRaw
	}
	cfg, err := validateBackupConfig(raw)
	if err != nil {
		return nil, err
	}
	out.cfg = cfg
	out.raw = raw
	return out, nil
}

// validateBackupConfig is the strict gate: the bytes must be a JSON
// object carrying a settings OBJECT and at least one of the list
// fields every real config has, and must decode into Config without
// a type error. Anything else is refused before live state is touched.
func validateBackupConfig(raw []byte) (*Config, error) {
	refuse := errors.New("这份文件不像喵看的配置，我没敢动你现在的设置")
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, refuse
	}
	settingsRaw, ok := probe["settings"]
	if !ok {
		return nil, refuse
	}
	var settingsProbe map[string]json.RawMessage
	if err := json.Unmarshal(settingsRaw, &settingsProbe); err != nil {
		return nil, refuse
	}
	hasList := false
	for _, key := range []string{"subscriptions", "sources", "favorites", "homePics"} {
		if _, ok := probe[key]; ok {
			hasList = true
			break
		}
	}
	if !hasList {
		return nil, refuse
	}
	cfg := &Config{}
	if err := json.Unmarshal(raw, cfg); err != nil {
		return nil, refuse
	}
	return cfg, nil
}

// ImportBackup replaces the live config with a validated backup.
// Order matters: validate first (live state untouched on refusal),
// then save the current config to config.backup-before-import.json,
// swap the home-picture files (the imported set replaces the old one
// wholesale — a bare config.json brings no pictures, so they end up
// empty), and finally run the imported config through the same load
// pipeline startup uses and persist.
func (s *Store) ImportBackup(data []byte) error {
	parsed, err := parseBackup(data)
	if err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	// 先把现在的配置另存一份，导错了还能找回来。
	current, err := os.ReadFile(s.path)
	if err != nil {
		if current, err = json.MarshalIndent(s.cfg, "", "  "); err != nil {
			return errors.New("导入前的备份没存下来，先停一停吧")
		}
	}
	if err := os.WriteFile(filepath.Join(s.dir, preImportBackupName), current, 0o644); err != nil {
		return errors.New("导入前的备份没存下来，先停一停吧")
	}

	// 图片整套换新：旧图清掉，备份里的图放回去。
	dir := s.homePicsDir()
	if entries, err := os.ReadDir(dir); err == nil {
		for _, e := range entries {
			_ = os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	if len(parsed.pics) > 0 {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return errors.New("图片放不回来，先停一停吧")
		}
		for name, content := range parsed.pics {
			if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil {
				return errors.New("图片放不回来，先停一停吧")
			}
		}
	}

	// 与启动完全同一条流水线：归一化＋设置迁移＋种子迁移，再对账图片。
	prepareConfig(parsed.cfg, parsed.raw)
	s.cfg = parsed.cfg
	s.pruneHomePicsLocked()
	return s.saveLocked()
}
