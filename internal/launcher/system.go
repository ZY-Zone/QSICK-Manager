package launcher

import (
	"encoding/json"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// 系统信息与磁盘占用：概览页"系统信息""磁盘占用"两张卡。

// SystemSnapshot 是操作系统版本信息（会话内基本不变，取一次就够）。
type SystemSnapshot struct {
	Ready    bool   `json:"ready"`
	OS       string `json:"os"`
	Version  string `json:"version"`
	Build    string `json:"build"`
	Arch     string `json:"arch"`
	WebView2 string `json:"webview2"`
}

// DiskSnapshot 是安装目录占用与所在盘容量。
type DiskSnapshot struct {
	Measured bool   `json:"measured"`
	Bytes    int64  `json:"bytes"`
	Files    int    `json:"files"`
	Free     int64  `json:"free"`
	Total    int64  `json:"total"`
	Drive    string `json:"drive"`
}

type systemState struct {
	mu   sync.Mutex
	info SystemSnapshot
}

// StartSystemProbe 后台取一次系统信息（Win32_OperatingSystem 一次约 1 秒，不能放在首屏）。
func (l *Launcher) StartSystemProbe() {
	go func() {
		snapshot := SystemSnapshot{Ready: true, Arch: "x64", WebView2: webView2Version()}
		if caption, version, build, arch, err := osCaption(); err == nil {
			snapshot.OS = caption
			snapshot.Version = version
			snapshot.Build = build
			if arch != "" {
				snapshot.Arch = arch
			}
		} else {
			snapshot.OS = "Windows"
		}
		l.sys.mu.Lock()
		l.sys.info = snapshot
		l.sys.mu.Unlock()
	}()
}

func (l *Launcher) systemSnapshot() SystemSnapshot {
	l.sys.mu.Lock()
	defer l.sys.mu.Unlock()
	return l.sys.info
}

// osCaption 用 Win32_OperatingSystem 拿本地化的系统名称（注册表 ProductName 在
// Windows 11 上仍写着 "Windows 10"，不能直接用）。
func osCaption() (caption, version, build, arch string, err error) {
	// 先切 UTF-8 输出：PowerShell 5.1 默认按 OEM 代码页写 stdout，中文会变成 GBK 字节，
	// Go 按 UTF-8 读就成了乱码（"家庭版" 变 "������"）。
	script := "[Console]::OutputEncoding = [System.Text.UTF8Encoding]::new($false); " +
		"Get-CimInstance Win32_OperatingSystem | Select-Object Caption,Version,BuildNumber,OSArchitecture | ConvertTo-Json -Compress"
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Command", script)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return "", "", "", "", err
	}
	var result struct {
		Caption        string `json:"Caption"`
		Version        string `json:"Version"`
		BuildNumber    string `json:"BuildNumber"`
		OSArchitecture string `json:"OSArchitecture"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(out))), &result); err != nil {
		return "", "", "", "", err
	}
	return strings.TrimPrefix(result.Caption, "Microsoft "), result.Version, result.BuildNumber, normalizeArch(result.OSArchitecture), nil
}

// normalizeArch 把本地化的架构名统一成 x64 / x86 / ARM64。
func normalizeArch(raw string) string {
	lower := strings.ToLower(raw)
	switch {
	case strings.Contains(lower, "arm"):
		return "ARM64"
	case strings.Contains(raw, "64"), strings.Contains(lower, "x64"):
		return "x64"
	case strings.Contains(raw, "32"), strings.Contains(lower, "x86"):
		return "x86"
	}
	return raw
}

// webView2Version 从注册表读 WebView2 运行时版本（没有就返回空）。
func webView2Version() string {
	return regQuery(
		`HKLM\SOFTWARE\WOW6432Node\Microsoft\EdgeUpdate\Clients\{F3017226-FE2A-4295-8BDF-00C3A9A7E4C5}`,
		"pv",
	)
}

// regQuery 读一个注册表字符串值；失败返回空串。
func regQuery(path, name string) string {
	cmd := exec.Command("reg", "query", path, "/v", name)
	hideWindow(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 3 && fields[0] == name {
			return strings.Join(fields[2:], " ")
		}
	}
	return ""
}

// diskUsage 统计安装目录体积；和 runtimeUsage 一样后台做、带缓存。
func (l *Launcher) diskUsage(dir string) (bytes int64, files int, measured bool) {
	if dir == "" {
		return 0, 0, false
	}
	cache := &l.disk

	cache.mu.Lock()
	if cache.dir == dir && cache.ready && time.Since(cache.at) < 60*time.Second {
		bytes, files, measured = cache.bytes, cache.files, true
		cache.mu.Unlock()
		return
	}
	if cache.dir == dir && cache.ready {
		bytes, files, measured = cache.bytes, cache.files, true
	}
	start := cache.dir != dir || !cache.running
	if start {
		cache.dir = dir
		cache.ready = false
		cache.running = true
	}
	cache.mu.Unlock()

	if start {
		go func() {
			b, f := dirUsage(dir)
			cache.mu.Lock()
			cache.bytes, cache.files, cache.at, cache.ready, cache.running = b, f, time.Now(), true, false
			cache.mu.Unlock()
		}()
	}
	return
}

// diskFree 返回安装目录所在盘的可用空间与总容量。
func diskFree(dir string) (int64, int64, bool) {
	if dir == "" {
		return 0, 0, false
	}
	return diskSpace(resolveDiskTarget(dir))
}

var (
	kernel32               = syscall.NewLazyDLL("kernel32.dll")
	procGetDiskFreeSpaceEx = kernel32.NewProc("GetDiskFreeSpaceExW")
)

// diskSpace 调 GetDiskFreeSpaceExW；目录不存在时返回 false，由调用方换路径重试。
func diskSpace(path string) (free, total int64, ok bool) {
	pointer, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	var freeBytesAvailable, totalBytes, totalFreeBytes uint64
	result, _, _ := procGetDiskFreeSpaceEx.Call(
		uintptr(unsafe.Pointer(pointer)),
		uintptr(unsafe.Pointer(&freeBytesAvailable)),
		uintptr(unsafe.Pointer(&totalBytes)),
		uintptr(unsafe.Pointer(&totalFreeBytes)),
	)
	if result == 0 {
		return 0, 0, false
	}
	return int64(freeBytesAvailable), int64(totalBytes), true
}

// resolveDiskTarget 找一个存在的路径来取盘容量（安装目录可能还没创建）。
func resolveDiskTarget(dir string) string {
	candidates := []string{dir}
	if len(dir) > 3 {
		candidates = append(candidates, dir[:3]) // "D:\"
	}
	for _, candidate := range candidates {
		if _, _, ok := diskSpace(candidate); ok {
			return candidate
		}
	}
	return ""
}


// diskSnapshot 组装磁盘卡的数据（容量每次实时取，占用走缓存）。
func (l *Launcher) diskSnapshot(dir string) DiskSnapshot {
	bytes, files, measured := l.diskUsage(dir)
	free, total, _ := diskFree(dir)
	drive := ""
	if len(dir) >= 2 && dir[1] == ':' {
		drive = strings.ToUpper(dir[:2])
	}
	return DiskSnapshot{Measured: measured, Bytes: bytes, Files: files, Free: free, Total: total, Drive: drive}
}
