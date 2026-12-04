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
	"testing"
)

// 32 MB 的假安装包：足够触发多次 Read，又不至于让测试变慢。
const fakeSize = 32 << 20

func fakePayload() []byte {
	payload := make([]byte, fakeSize)
	for index := range payload {
		payload[index] = byte(index % 251)
	}
	return payload
}

// TestDownloadToResumesAfterConnectionDrop 验证断线后按 Range 续传，
// 而不是从头再下 300 MB。
func TestDownloadToResumesAfterConnectionDrop(t *testing.T) {
	payload := fakePayload()
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		start := 0
		if value := r.Header.Get("Range"); value != "" {
			fmt.Sscanf(value, "bytes=%d-", &start)
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(payload)-1, len(payload)))
			w.WriteHeader(http.StatusPartialContent)
		} else {
			w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		}
		// 第一次只给 4 MB 就断开，模拟代理掐连接。
		end := len(payload)
		if requests == 1 {
			end = 4 << 20
		}
		_, _ = w.Write(payload[start:end])
		if requests == 1 {
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			// 直接返回：Content-Length 与实际长度不符，客户端会读到提前 EOF。
		}
	}))
	defer server.Close()

	dir := t.TempDir()
	dst := filepath.Join(dir, "installer.exe")
	var lastDone int64
	done, err := downloadTo(context.Background(), server.URL, dst, func(done, total int64) {
		lastDone = done
	})
	if err != nil {
		t.Fatalf("下载失败：%v", err)
	}
	if done != int64(len(payload)) || lastDone != done {
		t.Fatalf("大小不对：done=%d last=%d 期望 %d", done, lastDone, len(payload))
	}
	if _, err := os.Stat(dst + ".part"); !os.IsNotExist(err) {
		t.Fatal(".part 应该被改名，不该残留")
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data[:64]) != string(payload[:64]) || len(data) != len(payload) {
		t.Fatal("内容与源不一致")
	}
	if requests < 2 {
		t.Fatalf("应该发生续传（至少两次请求），实际 %d 次", requests)
	}
}

// TestDownloadToRestartsWhenServerIgnoresRange 验证服务器不支持 Range 时从头再来，
// 而不是把第二份数据接在第一份后面（那样文件会变大且内容错位）。
func TestDownloadToRestartsWhenServerIgnoresRange(t *testing.T) {
	payload := []byte(strings.Repeat("0123456789abcdef", 4096)) // 64 KB
	hits := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		// 不处理 Range：永远返回 200 + 全量，且第一次故意截断。
		w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
		if hits == 1 {
			_, _ = w.Write(payload[:1024])
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()

	dir := t.TempDir()
	dst := filepath.Join(dir, "pkg.bin")
	if err := os.WriteFile(dst+".part", []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := downloadTo(context.Background(), server.URL, dst, func(int64, int64) {}); err != nil {
		t.Fatalf("下载失败：%v", err)
	}
	data, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(payload) {
		t.Fatalf("内容错位：长度 %d 期望 %d", len(data), len(payload))
	}
}

func TestFileSizeOfMissingFileIsZero(t *testing.T) {
	if got := fileSize(filepath.Join(t.TempDir(), "nope")); got != 0 {
		t.Fatalf("不存在的文件应为 0，实际 %d", got)
	}
}
