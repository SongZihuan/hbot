package botruntime

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/SongZihuan/hbot/hbot/internal/server/config"
)

// bundleTopEntries 列出轻状态包导出/导入白名单。
//
// `state.db` 内已包含 `bot_definitions` 表（保留 `${secret.名称}` 引用原文及期望启停状态），
// 因此导出/导入会自动携带对应 Bot 的定义。
var bundleTopEntries = []string{"manifest.json", "state.db", "memory"}

// ExportBotBundle 将指定 Bot 的轻状态包（含 `state.db` 中的 Bot 定义）流式写入 w。
//
// 若该 Bot 正在运行，会在打包期间短暂停止以保证 SQLite 一致性，完成后再自动重启。
func (r *Runtime) ExportBotBundle(botID string, w io.Writer) error {
	if _, err := r.lookupBotConfig(botID); err != nil {
		return err
	}
	unlock := r.lockBotOp(botID)
	defer unlock()
	wasRunning := r.isBotRunning(botID)
	if wasRunning {
		if err := r.stopActiveBot(botID); err != nil {
			return err
		}
	}
	exportErr := ExportBundleToWriter(r.cfg.BotDir(botID), w)
	if wasRunning {
		return r.restartAfterBundleLocked(botID, exportErr)
	}
	return exportErr
}

// ImportBotBundle 先将 rd 解压到临时目录校验，通过后再替换目标 Bot 目录并按数据库同步内存。
//
// 允许向尚无定义的 botID 导入，便于跨机迁移恢复。导入包缺少定义或定义无效时直接报错，
// 不替换既有状态，也不会拿旧定义重启 Bot。
func (r *Runtime) ImportBotBundle(botID string, rd io.Reader) error {
	if err := config.ValidateBotID(botID); err != nil {
		return err
	}
	unlock := r.lockBotOp(botID)
	defer unlock()
	wasRunning := r.isBotRunning(botID)
	if wasRunning {
		if err := r.stopActiveBot(botID); err != nil {
			return err
		}
	}
	botDir := r.cfg.BotDir(botID)
	tmpDir, err := extractBundleToTemp(rd, filepath.Dir(botDir))
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	if _, found, err := loadBotRecordFromPath(filepath.Join(tmpDir, botStateDBFileName), botID); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("botruntime: imported bundle for %q has no bot definition in state.db", botID)
	}
	if err := replaceBundleEntries(tmpDir, botDir); err != nil {
		return err
	}
	if err := r.reloadImportedDefinition(botID); err != nil {
		return err
	}
	if wasRunning {
		return r.restartAfterBundleLocked(botID, nil)
	}
	return nil
}

// reloadImportedDefinition 在状态包替换后重新读取并校验 `state.db` 中的定义，严格同步内存。
func (r *Runtime) reloadImportedDefinition(botID string) error {
	rec, found, err := loadBotRecord(r.cfg.HomeDir, botID)
	if err != nil {
		r.removeBotConfig(botID)
		r.setLoadError(botID, err)
		return err
	}
	if !found {
		r.removeBotConfig(botID)
		r.clearBotFailure(botID)
		return fmt.Errorf("botruntime: imported bundle for %q has no bot definition in state.db", botID)
	}
	r.upsertBotConfig(rec.cfg)
	r.setDesiredState(botID, rec.desired)
	r.clearBotFailure(botID)
	return nil
}

// setLoadError 记录单个 Bot 的定义加载或校验失败原因。
func (r *Runtime) setLoadError(botID string, err error) {
	reason := err.Error()
	r.mu.Lock()
	r.loadErrors[botID] = reason
	r.failed[botID] = reason
	r.mu.Unlock()
}

// restartAfterBundleLocked 在已持有该 Bot 操作锁时，于状态包操作后重新启动 Bot。
//
// prev 是导出或导入本身的错误；重启失败时仅在 prev 为空时返回重启错误。
func (r *Runtime) restartAfterBundleLocked(botID string, prev error) error {
	bc, err := r.lookupBotConfig(botID)
	if err != nil {
		if prev == nil {
			return err
		}
		return prev
	}
	if restartErr := r.startBotLocked(bc); restartErr != nil && prev == nil {
		return restartErr
	}
	return prev
}

// ExportBundleToWriter 将 botDir 下的白名单轻状态打包为 `.tar.gz` 流写入 w。
//
// 锁文件、SQLite WAL 附属文件与密钥凭据不会进入状态包。
func ExportBundleToWriter(botDir string, w io.Writer) error {
	if _, err := os.Stat(botDir); err != nil {
		return fmt.Errorf("botruntime: stat bot dir: %w", err)
	}
	gw := gzip.NewWriter(w)
	tw := tar.NewWriter(gw)

	var walkErr error
	for _, entry := range bundleTopEntries {
		if err := writeBundleEntry(tw, botDir, entry); err != nil {
			walkErr = err
			break
		}
	}

	closeTW := tw.Close()
	closeGW := gw.Close()
	if walkErr != nil {
		return fmt.Errorf("botruntime: export bundle: %w", walkErr)
	}
	if closeTW != nil {
		return closeTW
	}
	return closeGW
}

// writeBundleEntry 将单个顶层白名单文件或目录递归写入 tar 流。
func writeBundleEntry(tw *tar.Writer, botDir, entry string) error {
	target := filepath.Join(botDir, entry)
	info, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return writeBundleFile(tw, target, entry, info)
	}
	return filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(botDir, p)
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		return writeBundleFile(tw, p, rel, fi)
	})
}

// writeBundleFile 写入单个 tar 条目头及普通文件内容。
func writeBundleFile(tw *tar.Writer, fullPath, relPath string, info fs.FileInfo) error {
	hdr, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	hdr.Name = filepath.ToSlash(relPath)
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	if info.IsDir() {
		return nil
	}
	f, err := os.Open(fullPath)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	_, err = io.Copy(tw, f)
	return err
}

// ImportBundleFromReader 先将 `.tar.gz` 轻状态包解压到临时目录，校验全部条目后再替换 botDir 中的白名单项。
//
// 会拦截路径穿越条目并忽略不在白名单中的文件；若中途解压失败，botDir 保持原样。
func ImportBundleFromReader(r io.Reader, botDir string) error {
	tmpDir, err := extractBundleToTemp(r, filepath.Dir(botDir))
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()
	return replaceBundleEntries(tmpDir, botDir)
}

// extractBundleToTemp 在 parentDir 下创建临时目录并解压校验白名单条目。
//
// 调用方负责在完成后删除返回的临时目录。
func extractBundleToTemp(r io.Reader, parentDir string) (string, error) {
	if err := os.MkdirAll(parentDir, 0o700); err != nil {
		return "", fmt.Errorf("botruntime: create bundle parent dir: %w", err)
	}
	tmpDir, err := os.MkdirTemp(parentDir, ".import-*")
	if err != nil {
		return "", fmt.Errorf("botruntime: create temp import dir: %w", err)
	}
	gr, err := gzip.NewReader(r)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", fmt.Errorf("botruntime: gzip reader: %w", err)
	}
	defer func() { _ = gr.Close() }()

	tr := tar.NewReader(gr)
	cleanBase := filepath.Clean(tmpDir)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return tmpDir, nil
		}
		if err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", fmt.Errorf("botruntime: read tar: %w", err)
		}
		if err := extractBundleEntry(tr, hdr, cleanBase); err != nil {
			_ = os.RemoveAll(tmpDir)
			return "", err
		}
	}
}

// replaceBundleEntries 用临时目录中已校验的白名单条目替换 botDir 内的对应项，保留 `.lock` 与事件日志。
func replaceBundleEntries(tmpDir, botDir string) error {
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		return fmt.Errorf("botruntime: create bot dir: %w", err)
	}
	for _, entry := range bundleTopEntries {
		src := filepath.Join(tmpDir, entry)
		info, err := os.Stat(src)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		dst := filepath.Join(botDir, entry)
		if entry == botStateDBFileName {
			if err := removeSQLiteSidecars(dst); err != nil {
				return err
			}
		}
		if info.IsDir() {
			if err := replaceDir(src, dst); err != nil {
				return err
			}
			continue
		}
		if err := os.Rename(src, dst); err != nil {
			return fmt.Errorf("botruntime: replace %s: %w", entry, err)
		}
	}
	return nil
}

// replaceDir 通过先备份旧目录再重命名的方式替换目录，失败时尝试恢复旧目录。
func replaceDir(src, dst string) error {
	backup := dst + ".bak-import"
	_ = os.RemoveAll(backup)
	hadOld := false
	if _, err := os.Stat(dst); err == nil {
		if err := os.Rename(dst, backup); err != nil {
			return fmt.Errorf("botruntime: backup %s: %w", dst, err)
		}
		hadOld = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := os.Rename(src, dst); err != nil {
		if hadOld {
			_ = os.Rename(backup, dst)
		}
		return fmt.Errorf("botruntime: replace dir %s: %w", dst, err)
	}
	if hadOld {
		_ = os.RemoveAll(backup)
	}
	return nil
}

// extractBundleEntry 校验单个 tar 条目路径安全性与白名单后按类型解压。
func extractBundleEntry(tr *tar.Reader, hdr *tar.Header, cleanBase string) error {
	name := filepath.Clean(filepath.FromSlash(hdr.Name))
	if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
		return fmt.Errorf("botruntime: illegal path in bundle: %q", hdr.Name)
	}
	if !isAllowedBundlePath(name) {
		return nil
	}
	dst := filepath.Join(cleanBase, name)
	if !strings.HasPrefix(dst, cleanBase+string(os.PathSeparator)) {
		return fmt.Errorf("botruntime: path escapes target dir: %q", hdr.Name)
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		return os.MkdirAll(dst, 0o700)
	case tar.TypeReg:
		return extractRegularFile(tr, dst)
	default:
		return nil
	}
}

// extractRegularFile 以 0600 权限将 tar 普通文件流式写入 dst。
func extractRegularFile(tr *tar.Reader, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, tr); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// isAllowedBundlePath 判断相对路径是否属于轻状态包白名单。
func isAllowedBundlePath(rel string) bool {
	if rel == "manifest.json" || rel == "state.db" || rel == "memory" {
		return true
	}
	return strings.HasPrefix(rel, "memory"+string(os.PathSeparator))
}
