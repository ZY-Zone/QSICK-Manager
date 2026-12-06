package launcher

import (
	"archive/zip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeZip(t *testing.T, entries map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(file)
	for name, body := range entries {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestQSICKZipURLUsesTheSelectedProxy(t *testing.T) {
	if got := qsickZipURLFor(SourceGitHub); got != qsickZip {
		t.Fatalf("GitHub URL = %q", got)
	}
	if got := qsickZipURLFor(SourceGHV4); !strings.HasPrefix(got, ghProxyPrefixForSource(SourceGHV4)) {
		t.Fatalf("v4 URL = %q", got)
	}
	if got := qsickZipURLFor(SourceGHV6); !strings.HasPrefix(got, "https://v6.gh-proxy.org/") {
		t.Fatalf("v6 URL = %q", got)
	}
}

func TestExtractSourceZipStripsTheArchiveRootAndPreservesExistingFiles(t *testing.T) {
	archive := writeZip(t, map[string]string{
		"QSICK-main/pyproject.toml":        "[project]\n",
		"QSICK-main/src/qsick/__init__.py": "VERSION = 'x'\n",
		"QSICK-main/headlessClient/.keep":  "",
		"QSICK-main/README.md":             "readme\n",
	})
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "local.txt"), []byte("keep"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := extractSourceZip(archive, dir); err != nil {
		t.Fatal(err)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "pyproject.toml")); err != nil || string(body) != "[project]\n" {
		t.Fatalf("pyproject = %q, %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "src", "qsick", "__init__.py")); err != nil || !strings.Contains(string(body), "VERSION") {
		t.Fatalf("source = %q, %v", body, err)
	}
	if body, err := os.ReadFile(filepath.Join(dir, "local.txt")); err != nil || string(body) != "keep" {
		t.Fatalf("existing file = %q, %v", body, err)
	}
	if err := extractSourceZip(archive, dir); err != nil {
		t.Fatalf("second extract should be idempotent: %v", err)
	}
}

func TestExtractSourceZipRejectsTraversal(t *testing.T) {
	archive := writeZip(t, map[string]string{
		"QSICK-main/../../outside.txt": "bad",
	})
	if err := extractSourceZip(archive, t.TempDir()); err == nil {
		t.Fatal("traversal entry was accepted")
	}
}

func TestZipArchiveRoot(t *testing.T) {
	if got := zipArchiveRoot([]*zip.File{}); got != "" {
		t.Fatalf("empty root = %q", got)
	}
	if got := zipArchiveRoot([]*zip.File{{Name: "one/a"}}); got != "one" {
		t.Fatalf("single root = %q", got)
	}
	if got := zipArchiveRoot([]*zip.File{{Name: "one/a"}, {Name: "two/b"}}); got != "" {
		t.Fatalf("mixed root = %q", got)
	}
}
