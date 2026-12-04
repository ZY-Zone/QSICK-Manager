package launcher

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func useTempDownloadHistory(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "downloads.json")
	previous := downloadsPathHook
	downloadsPathHook = func() (string, error) { return path, nil }
	t.Cleanup(func() { downloadsPathHook = previous })
	return path
}

func TestDownloadHistoryRecordsStartAndFinish(t *testing.T) {
	useTempDownloadHistory(t)
	file := filepath.Join(t.TempDir(), "voice.amr")
	if err := os.WriteFile(file, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := newDownloadStore()
	store.begin("https://example.test/voice.amr", file)
	store.finish("https://example.test/voice.amr", file, nil)

	entries := store.list()
	if len(entries) != 1 {
		t.Fatalf("want one entry, got %+v", entries)
	}
	entry := entries[0]
	if entry.Status != "done" || entry.Size != 5 || !entry.Exists {
		t.Fatalf("entry not finished correctly: %+v", entry)
	}
	if entry.FinishedAt < entry.StartedAt {
		t.Fatalf("finished before started: %+v", entry)
	}

	// A fresh store reads the same file back, and marks a mid-flight record as interrupted.
	again := newDownloadStore()
	if got := again.list(); len(got) != 1 || got[0].Status != "done" {
		t.Fatalf("history did not persist: %+v", got)
	}
	store.begin("https://example.test/pending", filepath.Join(t.TempDir(), "pending.bin"))
	reloaded := newDownloadStore()
	found := false
	for _, item := range reloaded.list() {
		if item.URL == "https://example.test/pending" {
			found = true
			if item.Status != "interrupted" {
				t.Fatalf("mid-flight download should be interrupted, got %q", item.Status)
			}
		}
	}
	if !found {
		t.Fatal("pending record missing after reload")
	}
}

func TestDownloadHistoryMarksFailuresAndCanceled(t *testing.T) {
	useTempDownloadHistory(t)
	store := newDownloadStore()
	path := filepath.Join(t.TempDir(), "x.bin")
	store.begin("u1", path)
	store.finish("u1", path, os.ErrPermission)
	store.begin("u2", path)
	store.finish("u2", path, ErrTestCanceled{})

	entries := store.list()
	if len(entries) != 2 {
		t.Fatalf("want 2 entries, got %+v", entries)
	}
	if entries[0].Status != "canceled" {
		t.Fatalf("canceled record should be canceled: %+v", entries[0])
	}
	if entries[1].Status != "failed" || entries[1].Error == "" {
		t.Fatalf("failed record should carry the reason: %+v", entries[1])
	}
}

type ErrTestCanceled struct{}

func (ErrTestCanceled) Error() string { return "download canceled" }

func TestUniqueDownloadPathAvoidsCollisions(t *testing.T) {
	dir := t.TempDir()
	first := uniqueDownloadPath(dir, "report.pdf")
	if filepath.Base(first) != "report.pdf" {
		t.Fatalf("first name changed: %q", first)
	}
	if err := os.WriteFile(first, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	second := uniqueDownloadPath(dir, "report.pdf")
	if filepath.Base(second) != "report (2).pdf" {
		t.Fatalf("collision name wrong: %q", second)
	}
}

func TestSafeDownloadNameRejectsWindowsSpecials(t *testing.T) {
	if got := safeDownloadName(`a/b\c:d*e?f"g<h>i|j`); got != "a_b_c_d_e_f_g_h_i_j" {
		t.Fatalf("name not sanitized: %q", got)
	}
	if got := safeDownloadName("   "); got != "download" {
		t.Fatalf("empty name should fall back: %q", got)
	}
}

func TestDownloadHistoryIsCapped(t *testing.T) {
	useTempDownloadHistory(t)
	store := newDownloadStore()
	for i := 0; i < maxDownloadHistory+10; i++ {
		store.begin("https://example.test/"+time.Now().String(), filepath.Join(t.TempDir(), "f"))
	}
	if got := len(store.list()); got != maxDownloadHistory {
		t.Fatalf("history should be capped at %d, got %d", maxDownloadHistory, got)
	}
	// The file is valid JSON with the same count.
	path, _ := downloadsPathHook()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []DownloadEntry
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if len(decoded) != maxDownloadHistory {
		t.Fatalf("persisted count %d", len(decoded))
	}
}


func TestSaveSettingsPersistsDownloadDir(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	previous := settingsPathHook
	settingsPathHook = func() (string, error) { return path, nil }
	t.Cleanup(func() { settingsPathHook = previous })

	launcher := &Launcher{}
	if err := launcher.SaveSettings(Settings{DownloadDir: `D:\Downloads\QSICK`}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var saved Settings
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.DownloadDir != `D:\Downloads\QSICK` {
		t.Fatalf("download_dir not persisted: %+v", saved)
	}
}
