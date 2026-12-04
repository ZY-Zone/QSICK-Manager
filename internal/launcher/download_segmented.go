package launcher

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

// 多线程下载。
//
// 单连接在国内链路上经常被限速（实测 gh-proxy 会掉到几十 KB/s），但同一台服务器
// 开五条连接各自跑反而能接近满速。所以大文件按字节区间切成 5 段并行拉，每段自己
// 带续传重试；服务器不支持 Range、或者任何一段最终失败，就退回单连接续传。
const (
	downloadSegments = 5
)

// downloadSegmentMinSize 是启用多线程的最小文件大小；测试里会改小它。
var downloadSegmentMinSize int64 = 8 << 20

// downloadTo 把 url 下载到 dst，大文件自动切成 5 段并行下载。
func downloadTo(ctx context.Context, url, dst string, report func(done, total int64)) (int64, error) {
	return downloadToWithSegments(ctx, url, dst, downloadSegments, report)
}

// downloadToWithSegments 与 downloadTo 相同，但允许调用方指定并发分段数。
// Manager 自更新固定使用 6 段；其它下载仍走 5 段的 downloadTo。
func downloadToWithSegments(ctx context.Context, url, dst string, segments int, report func(done, total int64)) (int64, error) {
	if segments < 1 {
		segments = 1
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	part := dst + ".part"

	if total, ok := probeRange(ctx, url); ok && total >= downloadSegmentMinSize {
		if err := downloadSegmentedN(ctx, url, part, total, segments, report); err == nil {
			report(total, total)
			return total, os.Rename(part, dst)
		}
		// 多线程没成功：清掉半成品，退回单连接（至少能下完）。
		_ = os.Remove(part)
	}
	return downloadSingle(ctx, url, dst, report)
}

// probeRange 用 `Range: bytes=0-0` 探一下总大小与是否支持分段。
func probeRange(ctx context.Context, url string) (int64, bool) {
	requestContext, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(requestContext, http.MethodGet, url, nil)
	if err != nil {
		return 0, false
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	req.Header.Set("Range", "bytes=0-0")
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return 0, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return 0, false
	}
	total, ok := contentRangeTotal(resp.Header.Get("Content-Range"))
	if !ok {
		return 0, false
	}
	return total, true
}

// downloadSegmented 把 [0,total) 均分成 downloadSegments 段并行写入 part。
//
// 先 Truncate 到目标大小：各段用 WriteAt 写自己的区间，不需要拼接临时文件。
func downloadSegmented(ctx context.Context, url, part string, total int64, report func(done, total int64)) error {
	return downloadSegmentedN(ctx, url, part, total, downloadSegments, report)
}

func downloadSegmentedN(ctx context.Context, url, part string, total int64, segments int, report func(done, total int64)) error {
	if segments < 1 {
		segments = 1
	}
	file, err := os.OpenFile(part, os.O_CREATE|os.O_RDWR|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	if err := file.Truncate(total); err != nil {
		file.Close()
		return err
	}

	downloadContext, cancel := context.WithCancel(ctx)
	defer cancel()

	var written int64
	var firstErr error
	var once sync.Once
	var wg sync.WaitGroup

	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(200 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				report(atomic.LoadInt64(&written), total)
			}
		}
	}()

	for index := 0; index < segments; index++ {
		start := total * int64(index) / int64(segments)
		end := total*int64(index+1)/int64(segments) - 1
		if end < start {
			continue
		}
		wg.Add(1)
		go func(start, end int64) {
			defer wg.Done()
			err := downloadSegment(downloadContext, url, file, start, end, func(n int64) {
				atomic.AddInt64(&written, n)
			})
			if err != nil {
				once.Do(func() {
					firstErr = err
					cancel()
				})
			}
		}(start, end)
	}

	wg.Wait()
	close(done)
	closeErr := file.Close()
	if firstErr != nil {
		_ = os.Remove(part)
		return firstErr
	}
	return closeErr
}

// downloadSegment 下载 [start,end] 这一段，失败按剩余区间重试。
func downloadSegment(ctx context.Context, url string, file *os.File, start, end int64, add func(int64)) error {
	offset := start
	var lastErr error
	for attempt := 0; attempt < downloadAttempts; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		err := downloadSegmentOnce(ctx, url, file, offset, end, add)
		if err == nil {
			return nil
		}
		lastErr = err
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	return fmt.Errorf("分段 %d-%d：%w", start, end, lastErr)
}

func downloadSegmentOnce(ctx context.Context, url string, file *os.File, offset, end int64, add func(int64)) error {
	if offset > end {
		return nil
	}
	requestContext, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(requestContext, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", offset, end))
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("分段请求返回 HTTP %d", resp.StatusCode)
	}

	idle := time.AfterFunc(downloadIdleTimeout, cancel)
	defer idle.Stop()

	buf := make([]byte, 256*1024)
	for offset <= end {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if remaining := end - offset + 1; int64(n) > remaining {
				n = int(remaining)
			}
			if _, err := file.WriteAt(buf[:n], offset); err != nil {
				return err
			}
			offset += int64(n)
			add(int64(n))
			idle.Reset(downloadIdleTimeout)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if requestContext.Err() != nil && ctx.Err() == nil {
				return fmt.Errorf("分段连接没有新数据")
			}
			return readErr
		}
	}
	if offset <= end {
		return fmt.Errorf("分段提前结束：%d / %d", offset, end)
	}
	return nil
}
