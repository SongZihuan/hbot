package bots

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

// bundleTopEntries 列出轻状态包导出/导入白名单；保留 todo.json、workboard.json 与 clock.json 以兼容旧版数据自动迁移。
var bundleTopEntries = []string{"manifest.json", "state.db", "memory", "todo.json", "workboard.json", "clock.json"}

// ExportBundle packs a bot's light state bundle into outTarGz.
// Runtime lock files, SQLite WAL sidecars, and secret credentials are excluded.
func ExportBundle(botDir, outTarGz string) error {
	if err := os.MkdirAll(filepath.Dir(outTarGz), 0o700); err != nil {
		return fmt.Errorf("bots: create output dir: %w", err)
	}
	outFile, err := os.OpenFile(outTarGz, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("bots: create bundle: %w", err)
	}
	exportErr := ExportBundleToWriter(botDir, outFile)
	closeErr := outFile.Close()
	if exportErr != nil {
		return exportErr
	}
	return closeErr
}

// ExportBundleToWriter streams a bot's light state bundle (.tar.gz) to w.
func ExportBundleToWriter(botDir string, w io.Writer) error {
	if _, err := os.Stat(botDir); err != nil {
		return fmt.Errorf("bots: stat bot dir: %w", err)
	}
	gw := gzip.NewWriter(w)
	tw := tar.NewWriter(gw)

	writeFile := func(fullPath, relPath string, info fs.FileInfo) error {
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

	var walkErr error
	for _, entry := range bundleTopEntries {
		target := filepath.Join(botDir, entry)
		info, err := os.Stat(target)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			walkErr = err
			break
		}
		if !info.IsDir() {
			if err := writeFile(target, entry, info); err != nil {
				walkErr = err
				break
			}
			continue
		}
		walkErr = filepath.WalkDir(target, func(p string, d fs.DirEntry, err error) error {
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
			return writeFile(p, rel, fi)
		})
		if walkErr != nil {
			break
		}
	}

	closeTW := tw.Close()
	closeGW := gw.Close()
	if walkErr != nil {
		return fmt.Errorf("bots: export bundle: %w", walkErr)
	}
	if closeTW != nil {
		return closeTW
	}
	return closeGW
}

// ImportBundle extracts a light state bundle archive from inTarGz into botDir.
func ImportBundle(inTarGz, botDir string) error {
	f, err := os.Open(inTarGz)
	if err != nil {
		return fmt.Errorf("bots: open bundle: %w", err)
	}
	defer func() { _ = f.Close() }()
	return ImportBundleFromReader(f, botDir)
}

// ImportBundleFromReader extracts a streamed .tar.gz light state bundle into botDir,
// guarding against path traversal and rejecting entries outside the bundle whitelist.
func ImportBundleFromReader(r io.Reader, botDir string) error {
	if err := os.MkdirAll(botDir, 0o700); err != nil {
		return fmt.Errorf("bots: create bot dir: %w", err)
	}
	gr, err := gzip.NewReader(r)
	if err != nil {
		return fmt.Errorf("bots: gzip reader: %w", err)
	}
	defer func() { _ = gr.Close() }()

	tr := tar.NewReader(gr)
	cleanBase := filepath.Clean(botDir)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("bots: read tar: %w", err)
		}
		name := filepath.Clean(filepath.FromSlash(hdr.Name))
		if name == "." || strings.HasPrefix(name, "..") || filepath.IsAbs(name) {
			return fmt.Errorf("bots: illegal path in bundle: %q", hdr.Name)
		}
		if !isAllowedBundlePath(name) {
			continue
		}
		dst := filepath.Join(cleanBase, name)
		if !strings.HasPrefix(dst, cleanBase+string(os.PathSeparator)) {
			return fmt.Errorf("bots: path escapes target dir: %q", hdr.Name)
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(dst, 0o700); err != nil {
				return err
			}
		case tar.TypeReg:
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
			if err := out.Close(); err != nil {
				return err
			}
		}
	}
	return nil
}

func isAllowedBundlePath(rel string) bool {
	if rel == "manifest.json" || rel == "state.db" || rel == "memory" || rel == "todo.json" || rel == "workboard.json" || rel == "clock.json" {
		return true
	}
	return strings.HasPrefix(rel, "memory"+string(os.PathSeparator))
}
