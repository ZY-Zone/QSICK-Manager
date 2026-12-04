package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// DownloadEntry is one row of the manager's download history.
type DownloadEntry struct {
	ID string `json:"id"`
	// Name is the file name shown in the list.
	Name string `json:"name"`
	URL  string `json:"url"`
	Path string `json:"path"`
	// StartedAt / FinishedAt are Unix milliseconds.
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at"`
	Size       int64  `json:"size"`
	Status     string `json:"status"` // downloading | done | failed | canceled | interrupted
	Error      string `json:"error"`
	// Exists is computed when the list is read; a record can outlive its file.
	Exists bool `json:"exists"`
}

const maxDownloadHistory = 200

var downloadsPathHook = func() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "QSICK-Manager", "downloads.json"), nil
}

type downloadStore struct {
	mu      sync.Mutex
	loaded  bool
	entries []DownloadEntry
}

func newDownloadStore() *downloadStore { return &downloadStore{} }

func (s *downloadStore) ensureLoadedLocked() {
	if s.loaded {
		return
	}
	s.loaded = true
	path, err := downloadsPathHook()
	if err != nil {
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return
	}
	var entries []DownloadEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return
	}
	// A process that died mid-download leaves "downloading" behind; it never ended.
	for i := range entries {
		if entries[i].Status == "downloading" {
			entries[i].Status = "interrupted"
		}
	}
	if len(entries) > maxDownloadHistory {
		entries = entries[:maxDownloadHistory]
	}
	s.entries = entries
}

func (s *downloadStore) saveLocked() {
	path, err := downloadsPathHook()
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	data, err := json.MarshalIndent(s.entries, "", "  ")
	if err != nil {
		return
	}
	temp := path + ".tmp"
	if err := os.WriteFile(temp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(temp, path)
}

func (s *downloadStore) begin(url, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	name := filepath.Base(path)
	if name == "" || name == "." {
		name = "download"
	}
	now := time.Now().UnixMilli()
	entry := DownloadEntry{
		ID:        fmt.Sprintf("%d", now),
		Name:      name,
		URL:       url,
		Path:      path,
		StartedAt: now,
		Status:    "downloading",
	}
	// Same-millisecond starts need distinct ids for the UI's buttons.
	for i := 1; ; i++ {
		clash := false
		for _, existing := range s.entries {
			if existing.ID == entry.ID {
				clash = true
				break
			}
		}
		if !clash {
			break
		}
		entry.ID = fmt.Sprintf("%d-%d", now, i)
	}
	s.entries = append([]DownloadEntry{entry}, s.entries...)
	if len(s.entries) > maxDownloadHistory {
		s.entries = s.entries[:maxDownloadHistory]
	}
	s.saveLocked()
}

func (s *downloadStore) finish(url, path string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	for i := range s.entries {
		entry := &s.entries[i]
		if entry.Status != "downloading" || entry.URL != url || entry.Path != path {
			continue
		}
		entry.FinishedAt = time.Now().UnixMilli()
		if err != nil {
			entry.Status = "failed"
			entry.Error = err.Error()
			if strings.Contains(err.Error(), "canceled") {
				entry.Status = "canceled"
			}
		} else {
			entry.Status = "done"
			if info, statErr := os.Stat(path); statErr == nil {
				entry.Size = info.Size()
			}
		}
		s.saveLocked()
		return
	}
}

func (s *downloadStore) list() []DownloadEntry {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	out := make([]DownloadEntry, len(s.entries))
	copy(out, s.entries)
	for i := range out {
		if _, err := os.Stat(out[i].Path); err == nil {
			out[i].Exists = true
		}
	}
	return out
}

func (s *downloadStore) get(id string) (DownloadEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ensureLoadedLocked()
	for _, entry := range s.entries {
		if entry.ID == id {
			_, err := os.Stat(entry.Path)
			entry.Exists = err == nil
			return entry, true
		}
	}
	return DownloadEntry{}, false
}

var downloadUnsafe = regexp.MustCompile(`[<>:"/\\|?*\x00-\x1f]`)

func safeDownloadName(name string) string {
	cleaned := strings.TrimSpace(downloadUnsafe.ReplaceAllString(name, "_"))
	cleaned = strings.Trim(cleaned, ". ")
	if cleaned == "" {
		return "download"
	}
	if len(cleaned) > 120 {
		ext := filepath.Ext(cleaned)
		if len(ext) <= 8 {
			cleaned = cleaned[:120-len(ext)] + ext
		} else {
			cleaned = cleaned[:120]
		}
	}
	return cleaned
}

func uniqueDownloadPath(dir, suggested string) string {
	name := safeDownloadName(suggested)
	candidate := filepath.Join(dir, name)
	if _, err := os.Lstat(candidate); err != nil {
		return candidate
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 2; ; i++ {
		candidate = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		if _, err := os.Lstat(candidate); err != nil {
			return candidate
		}
	}
}

// downloadDir is the effective destination: the configured directory, or the
// system Downloads folder when the setting is empty.
func (l *Launcher) downloadDir() (string, error) {
	l.mu.Lock()
	dir := l.settings.DownloadDir
	l.mu.Unlock()
	if dir != "" {
		if err := os.MkdirAll(dir, 0o755); err == nil {
			return dir, nil
		}
	}
	return mygo.App.Path(mygo.PathDownloads)
}

// DownloadDir returns the directory new downloads go to.
func (l *Launcher) DownloadDir() string {
	dir, err := l.downloadDir()
	if err != nil {
		return ""
	}
	return dir
}

// Downloads returns the persisted history, newest first.
func (l *Launcher) Downloads() []DownloadEntry {
	return l.downloads.list()
}

// OpenDownloadsFolder reveals the download directory in Explorer.
func (l *Launcher) OpenDownloadsFolder() error {
	dir, err := l.downloadDir()
	if err != nil {
		return err
	}
	return mygo.Shell.OpenPath(dir)
}

// OpenDownload opens one downloaded file with its default application.
func (l *Launcher) OpenDownload(id string) error {
	entry, ok := l.downloads.get(id)
	if !ok {
		return fmt.Errorf("找不到这条下载记录")
	}
	if !entry.Exists {
		return fmt.Errorf("文件已不存在：%s", entry.Path)
	}
	return mygo.Shell.OpenPath(entry.Path)
}

// RevealDownload shows the file in Explorer with the item selected.
func (l *Launcher) RevealDownload(id string) error {
	entry, ok := l.downloads.get(id)
	if !ok {
		return fmt.Errorf("找不到这条下载记录")
	}
	if !entry.Exists {
		return fmt.Errorf("文件已不存在：%s", entry.Path)
	}
	mygo.Shell.ShowItemInFolder(entry.Path)
	return nil
}

// SaveDownloadAs asks where to put a copy of a downloaded file and copies it.
func (l *Launcher) SaveDownloadAs(id string) (string, error) {
	entry, ok := l.downloads.get(id)
	if !ok {
		return "", fmt.Errorf("找不到这条下载记录")
	}
	if !entry.Exists {
		return "", fmt.Errorf("文件已不存在：%s", entry.Path)
	}
	return mygo.Dialog.SaveCopy(entry.Path, entry.Name)
}

// ChooseDownloadDir lets the user pick the folder future downloads go to.
func (l *Launcher) ChooseDownloadDir() (string, error) {
	current, _ := l.downloadDir()
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Title:       "选择下载文件夹",
		DefaultPath: current,
		Directory:   true,
		ButtonLabel: "使用此文件夹",
	})
	if err != nil {
		return "", err
	}
	if len(paths) == 0 {
		return "", nil
	}
	dir := paths[0]
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("无法创建下载目录：%w", err)
	}
	l.mu.Lock()
	l.settings.DownloadDir = dir
	settings := l.settings
	l.mu.Unlock()
	if err := saveSettings(settings); err != nil {
		return "", err
	}
	return dir, nil
}

// AttachDownloads wires one window's page to the manager's download history.
// package-level rather than a method so the IPC surface does not gain a page
// argument it can never receive from the page itself.
func AttachDownloads(l *Launcher, page *mygo.Page) {
	if l == nil || page == nil {
		return
	}
	page.OnWillDownload(func(event *mygo.DownloadEvent) {
		dir, err := l.downloadDir()
		if err != nil {
			return
		}
		path := uniqueDownloadPath(dir, event.SuggestedName)
		event.Path = path
		l.downloads.begin(event.URL, path)
	})
	page.OnDownloadDone(func(download *mygo.Download) {
		l.downloads.finish(download.URL, download.Path, download.Err)
	})
}
