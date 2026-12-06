package launcher

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// GitHub ZIP fallback for machines without a git executable.
//
// The normal install path remains git clone/fetch: it keeps the source
// updatable with git. This fallback is deliberately a separate path: the
// manager downloads the branch archive, extracts the repository's top-level
// directory into the chosen install directory, and then runs the same uv sync
// step as the git path.

// qsickZipURLFor returns the branch archive URL through the selected source.
// gh-proxy supports GitHub archive URLs just like repository URLs.
func qsickZipURLFor(source string) string {
	return rewrite(qsickZip, source)
}

// installFromZIP is used when git is unavailable. It preserves an existing
// source install (and its .venv/runtime/data) and refreshes tracked source
// files from GitHub's archive.
func (l *Launcher) installFromZIP(ctx context.Context, dir, source string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(entries) > 0 && !isQSICKSourceDir(dir) {
		return fmt.Errorf("安装目录不是空目录，也不是 QSICK 源码目录（%d 项）；请选择一个空目录", len(entries))
	}

	url := qsickZipURLFor(source)
	l.progress.logf("没有找到 git，改用 GitHub ZIP 兜底：%s", url)
	l.progress.set("qsick", "下载源码", "ZIP 兜底", 0.1, 0.15, true)

	temp, err := os.CreateTemp("", "qsick-source-*.zip")
	if err != nil {
		return err
	}
	zipPath := temp.Name()
	if err := temp.Close(); err != nil {
		_ = os.Remove(zipPath)
		return err
	}
	// downloadTo atomically renames its .part file onto the destination. It
	// expects that destination to be absent (Windows os.Rename semantics), so
	// remove the placeholder CreateTemp made before starting the download.
	if err := os.Remove(zipPath); err != nil {
		return err
	}
	defer os.Remove(zipPath)

	report := func(done, total int64) {
		item := 0.1
		detail := "ZIP 下载中"
		if total > 0 {
			item += float64(done) / float64(total) * 0.4
			detail = fmt.Sprintf("%.1f%%", float64(done)/float64(total)*100)
		}
		l.progress.set("qsick", "下载源码", detail, item, 0.55, true)
	}
	if _, err := downloadTo(ctx, url, zipPath, report); err != nil {
		return fmt.Errorf("下载源码 ZIP 失败：%w", err)
	}

	l.progress.set("qsick", "解压源码", "ZIP 解压", 0.5, 0.55, true)
	l.progress.logf("解压源码 ZIP：%s", zipPath)
	if err := extractSourceZip(zipPath, dir); err != nil {
		return fmt.Errorf("解压源码 ZIP 失败：%w", err)
	}
	if !isQSICKSourceDir(dir) {
		return fmt.Errorf("ZIP 解压完成，但没有找到 pyproject.toml 与 src/qsick")
	}
	return nil
}

// extractSourceZip extracts GitHub's archive format. GitHub puts every file
// under one top-level directory (`<repo>-main/`); that directory is stripped so
// the result has the same layout as a git clone.
func extractSourceZip(zipPath, dir string) error {
	reader, err := zip.OpenReader(zipPath)
	if err != nil {
		return err
	}
	defer reader.Close()

	root := zipArchiveRoot(reader.File)
	base, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	base = filepath.Clean(base)
	prefix := base + string(filepath.Separator)

	for _, entry := range reader.File {
		name := strings.TrimSuffix(entry.Name, "/")
		if root != "" {
			if name == root {
				continue
			}
			if !strings.HasPrefix(name, root+"/") {
				continue
			}
			name = strings.TrimPrefix(name, root+"/")
		}
		if name == "" {
			continue
		}
		clean := path.Clean(strings.ReplaceAll(name, "\\", "/"))
		if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
			return fmt.Errorf("ZIP 包含非法路径：%q", entry.Name)
		}
		target := filepath.Join(base, filepath.FromSlash(clean))
		if target != base && !strings.HasPrefix(target, prefix) {
			return fmt.Errorf("ZIP 路径逃逸：%q", entry.Name)
		}
		if entry.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		source, err := entry.Open()
		if err != nil {
			return err
		}
		mode := entry.Mode()
		if mode == 0 {
			mode = 0o644
		}
		mode = mode.Perm()
		destination, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
		if err != nil {
			source.Close()
			return err
		}
		_, copyErr := io.Copy(destination, source)
		closeErr := destination.Close()
		source.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// zipArchiveRoot returns the single top-level directory used by GitHub's
// archive, or "" when the archive is already rooted at the repository files.
func zipArchiveRoot(files []*zip.File) string {
	root := ""
	for _, entry := range files {
		name := strings.TrimPrefix(entry.Name, "./")
		name = strings.TrimSuffix(name, "/")
		if name == "" {
			continue
		}
		part := strings.SplitN(name, "/", 2)[0]
		if part == "" {
			continue
		}
		if root == "" {
			root = part
			continue
		}
		if part != root {
			return ""
		}
	}
	return root
}
