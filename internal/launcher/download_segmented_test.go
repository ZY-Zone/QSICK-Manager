package launcher

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDownloadToUsesFiveParallelSegments 验证大文件会被切成 5 段并行下载，
// 且拼出来的内容和源一致。
func TestDownloadToUsesFiveParallelSegments(t *testing.T) {
	payload := make([]byte, 12<<20)
	for index := range payload {
		payload[index] = byte(index % 251)
	}

	var mu sync.Mutex
	var segmentRanges []string
	concurrent, maxConcurrent := 0, 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rangeHeader := r.Header.Get("Range")
		if rangeHeader == "" {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
			_, _ = w.Write(payload)
			return
		}
		// probeRange 用 bytes=0-0 探总大小，不算分段。
		if rangeHeader == "bytes=0-0" {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes 0-0/%d", len(payload)))
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write(payload[:1])
			return
		}
		var start, end int
		if _, err := fmt.Sscanf(rangeHeader, "bytes=%d-%d", &start, &end); err != nil {
			http.Error(w, "bad range", http.StatusBadRequest)
			return
		}
		mu.Lock()
		segmentRanges = append(segmentRanges, rangeHeader)
		concurrent++
		if concurrent > maxConcurrent {
			maxConcurrent = concurrent
		}
		mu.Unlock()
		time.Sleep(60 * time.Millisecond) // 让 5 段有机会重叠
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(payload)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(payload[start : end+1])
		mu.Lock()
		concurrent--
		mu.Unlock()
	}))
	defer server.Close()

	previous := downloadSegmentMinSize
	downloadSegmentMinSize = 1 << 20
	t.Cleanup(func() { downloadSegmentMinSize = previous })

	dst := filepath.Join(t.TempDir(), "setup.exe")
	var lastDone, lastTotal int64
	if _, err := downloadTo(context.Background(), server.URL, dst, func(done, total int64) {
		lastDone, lastTotal = done, total
	}); err != nil {
		t.Fatalf("下载失败：%v", err)
	}
	if lastDone != int64(len(payload)) || lastTotal != int64(len(payload)) {
		t.Fatalf("进度不对：%d / %d", lastDone, lastTotal)
	}
	mu.Lock()
	count := len(segmentRanges)
	peak := maxConcurrent
	mu.Unlock()
	if count != downloadSegments {
		t.Fatalf("应发出 %d 个分段请求，实际 %d：%v", downloadSegments, count, segmentRanges)
	}
	if peak < 2 {
		t.Fatalf("分段没有并行执行（峰值并发 %d）", peak)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) != len(payload) || string(data[:64]) != string(payload[:64]) {
		t.Fatal("拼接结果与源不一致")
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatal(".part 应该被改名")
	}
}

// TestDownloadToFallsBackWhenServerIgnoresRange 验证不支持 Range 的服务器仍走单连接。
func TestDownloadToFallsBackWhenServerIgnoresRange(t *testing.T) {
	payload := []byte(strings.Repeat("qsick", 2048))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	previous := downloadSegmentMinSize
	downloadSegmentMinSize = 1
	t.Cleanup(func() { downloadSegmentMinSize = previous })

	dst := filepath.Join(t.TempDir(), "small.bin")
	if _, err := downloadTo(context.Background(), server.URL, dst, func(int64, int64) {}); err != nil {
		t.Fatalf("下载失败：%v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(payload) {
		t.Fatal("内容不一致")
	}
}
