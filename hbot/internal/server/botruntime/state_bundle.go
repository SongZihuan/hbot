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
)

// bundleTopEntries 列出轻状态包导出/导入白名单。
var bundleTopEntries = []string{"manifest.json", "state.db", "memory"}

// ExportBotBundle streams a bot's light state bundle to w. If the bot is running,
// it is stopped briefly for SQLite consistency and restarted afterwards.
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

// ImportBotBundle extracts a streamed light state bundle into botID's directory.
// If the bot is running, it is stopped during extraction and restarted afterwards.
func (r *Runtime) ImportBotBundle(botID string, rd io.Reader) error {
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
	importErr := ImportBundleFromReader(rd, r.cfg.BotDir(botID))
	if wasRunning {
		return r.restartAfterBundleLocked(botID, importErr)
	}
	return importErr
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

// ExportBundleToWriter streams a bot's light state bundle (.tar.gz) to w.
// Runtime lock files, SQLite WAL sidecars, and secret credentials are excluded.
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

// ImportBundleFromReader extracts a streamed .tar.gz light state bundle into botDir,
// guarding against path traversal and rejecting entries outside the bundle whitelist.
func ImportBundleFromReader(r io.Reader, botDir string) error {
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		return fmt.Errorf("botruntime: create bot dir: %w", err)
	}
	gr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("botruntime: gzip reader: %w", err)
	}
	defer func() { _ = gr.Close() }()

	tr := tar.NewReader(gr)
	cleanBase := filepath.Clean(botDir)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("botruntime: read tar: %w", err)
		}
		if err := extractBundleEntry(tr, hdr, cleanBase); err != nil {
			return err
		}
	}
}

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

func isAllowedBundlePath(rel string) bool {
	if rel == "manifest.json" || rel == "state.db" || rel == "memory" {
		return true
	}
	return strings.HasPrefix(rel, "memory"+string(os.PathSeparator))
}
