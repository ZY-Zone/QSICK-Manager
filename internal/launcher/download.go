package launcher

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 仓库与下载源。QSICK 本体只走 GitHub 直连或 gh-proxy（用户的要求）。
const (
	qsickRepo  = "ZY-Zone/QSICK--QQ_NT-Bridge"
	qsickZip   = "https://github.com/" + qsickRepo + "/archive/refs/heads/main.zip"
	githubAPI  = "https://api.github.com/repos/" + qsickRepo + "/releases/latest"
	// runtimeServer 是 QQNT 客户端的项目服务器（qqnt_get.py 的 SERVER_BASE_URL）。
	runtimeServer = "http://49.235.134.245/qq_got/QQNT-9.9.33-52230"
)

// mirrors 是 Python 包镜像；uv 自己也用同一组。
var mirrors = map[string]string{
	"tsinghua": "https://pypi.tuna.tsinghua.edu.cn/simple",
	"aliyun":   "https://mirrors.aliyun.com/pypi/simple",
	"ustc":     "https://pypi.mirrors.ustc.edu.cn/simple",
	"none":     "",
}

// rewrite 按下载源改写 URL。
//
// gh-proxy 只代理 GitHub 域名；其它地址原样返回 —— 把项目服务器也塞进代理里只会 404。
func rewrite(rawURL, source string) string {
	if !isProxySource(source) {
		return rawURL
	}
	if strings.HasPrefix(rawURL, "https://github.com/") ||
		strings.HasPrefix(rawURL, "https://raw.githubusercontent.com/") ||
		strings.HasPrefix(rawURL, "https://objects.githubusercontent.com/") {
		return ghProxyPrefixForSource(source) + rawURL
	}
	return rawURL
}

// newHTTPClient 返回下载/请求用的客户端。
//
// 刻意固定 HTTP/1.1 并关掉透明压缩：
//   - gh-proxy 这类反代的 h2 通道不稳定，实测同一条 300 MB 的包用 HTTP/1.1 能跑满
//     （PowerShell 32 MB / 6 s），走默认协商却会退化成每秒几十 KB——表现就是"进度条不动"；
//   - 二进制包不需要透明 gzip，关掉后 Content-Length 与实际字节一一对应，进度才准。
func newHTTPClient() *http.Client {
	transport := &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		ForceAttemptHTTP2:     false,
		TLSNextProto:          map[string]func(string, *tls.Conn) http.RoundTripper{},
		DisableCompression:    true,
		MaxIdleConns:          8,
		IdleConnTimeout:       60 * time.Second,
		TLSHandshakeTimeout:   20 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
	}
	return &http.Client{Transport: transport, Timeout: 0}
}

// 下载的容错参数。
//
// 实测（gh-proxy，2026-12）：连接会被限速到每秒几 KB，或者干脆停住不动。没有上限的
// 单连接读取会让界面上的进度条永远停在 0.1%，用户只能杀进程。所以：
//   - 单次连接 45 秒没有新字节就判定"卡死"，断开重来；
//   - 重试用 Range 续传，接着 .part 的长度继续写，不从头再来；
//   - 连续 8 次没有进展才报错（.part 保留，下次点下载可以接着传）。
const (
	downloadIdleTimeout = 45 * time.Second
	downloadAttempts    = 8
)

// downloadSingle 是单连接下载：先写 .part，成功后再改名。
//
// 卡住或断线时按 Range 续传重试（服务器不支持 Range 就从头再来）。小文件、或不支持
// Range 的服务器走这条路径；大文件由 downloadTo 分给多个连接。
func downloadSingle(ctx context.Context, url, dst string, report func(done, total int64)) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return 0, err
	}
	part := dst + ".part"
	var lastErr error
	for attempt := 0; attempt < downloadAttempts; attempt++ {
		if ctx.Err() != nil {
			return fileSize(part), ctx.Err()
		}
		done, total, err := downloadOnce(ctx, url, part, report)
		if err == nil {
			// 大小对得上才算完；服务端没给长度时只能信任 EOF。
			if total <= 0 || done == total {
				report(done, total)
				return done, os.Rename(part, dst)
			}
			lastErr = fmt.Errorf("下载不完整：%d / %d 字节", done, total)
			continue
		}
		lastErr = err
		// 卡死的连接不值得等下一次循环的退避，短暂停一下再续。
		select {
		case <-ctx.Done():
			return fileSize(part), ctx.Err()
		case <-time.After(time.Duration(attempt+1) * time.Second):
		}
	}
	return fileSize(part), fmt.Errorf("下载失败（已保留断点，可重试）：%w", lastErr)
}

// downloadOnce 发一次请求，把响应体续写到 part 文件末尾。
func downloadOnce(ctx context.Context, url, part string, report func(done, total int64)) (int64, int64, error) {
	offset := fileSize(part)
	requestContext, cancel := context.WithCancel(ctx)
	defer cancel()

	req, err := http.NewRequestWithContext(requestContext, http.MethodGet, url, nil)
	if err != nil {
		return offset, 0, err
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return offset, 0, err
	}
	defer resp.Body.Close()

	total := int64(0)
	switch resp.StatusCode {
	case http.StatusPartialContent:
		// Content-Range: bytes 100-999/1000（Go 的 fmt 不支持 C 的 %*d，自己解析）
		if parsed, ok := contentRangeTotal(resp.Header.Get("Content-Range")); ok {
			total = parsed
		} else {
			total = resp.ContentLength + offset
		}
	case http.StatusOK:
		// 服务器不支持 Range，或本来就是从头下：丢掉旧的 .part。
		offset = 0
		total = resp.ContentLength
		if err := os.Remove(part); err != nil && !os.IsNotExist(err) {
			return 0, 0, err
		}
	default:
		return offset, 0, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}

	flags := os.O_CREATE | os.O_WRONLY
	if offset > 0 {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	file, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return offset, total, err
	}
	defer file.Close()

	// 空闲超时：每读到一块就重置；卡住时取消这次请求，交给外层续传。
	idle := time.AfterFunc(downloadIdleTimeout, cancel)
	defer idle.Stop()

	written := offset
	buf := make([]byte, 256*1024)
	lastReport := time.Now()
	for {
		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			if _, err := file.Write(buf[:n]); err != nil {
				return written, total, err
			}
			written += int64(n)
			idle.Reset(downloadIdleTimeout)
			if time.Since(lastReport) > 200*time.Millisecond {
				report(written, total)
				lastReport = time.Now()
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			if requestContext.Err() != nil && ctx.Err() == nil {
				return written, total, fmt.Errorf("连接 %s 没有新数据", downloadIdleTimeout)
			}
			return written, total, readErr
		}
	}
	return written, total, nil
}

// contentRangeTotal 从 `bytes 100-999/1000` 里取出总长度。
func contentRangeTotal(value string) (int64, bool) {
	slash := strings.LastIndex(value, "/")
	if slash < 0 {
		return 0, false
	}
	tail := strings.TrimSpace(value[slash+1:])
	if tail == "" || tail == "*" {
		return 0, false
	}
	total, err := strconv.ParseInt(tail, 10, 64)
	if err != nil || total <= 0 {
		return 0, false
	}
	return total, true
}

// fileSize 返回文件大小，不存在时为 0。
func fileSize(path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	return info.Size()
}

// fetchBytes 取一小段文本（描述文件、API 响应）。
func fetchBytes(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "QSICK-Manager")
	resp, err := newHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("%s: HTTP %d", url, resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 8<<20))
}
