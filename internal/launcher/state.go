package launcher

import (
	"fmt"
	"strings"
	"sync"
)

// cleanUTF8 把非法 UTF-8 字节换成 U+FFFD。
//
// 子进程（git / uv / QSICK）在中文 Windows 上可能按 GBK 输出；这些字节一旦进了 Go
// 字符串，mygo 的 IPC 在 JSON 编码时就会报 "invalid UTF-8"，界面会刷"读取状态失败"。
func cleanUTF8(value string) string {
	return strings.ToValidUTF8(value, "\uFFFD")
}

// Progress 是界面进度条的唯一数据源。
//
// 两级：Item 是"当前这一步"（uv 下载 / QSICK 解压 / QQ 客户端下载），Total 是整条
// 安装流程的总进度。下载类步骤按字节算，步骤切换时给个整数推进。
type Progress struct {
	Step    string  `json:"step"`
	Label   string  `json:"label"`
	Item    float64 `json:"item"`
	Total   float64 `json:"total"`
	Running bool    `json:"running"`
	Error   string  `json:"error"`
	Detail  string  `json:"detail"`
}

// progressState 管进度与日志，所有后台任务通过它汇报。
type progressState struct {
	mu     sync.Mutex
	value  Progress
	lines  []string
	maxLen int
}

func newProgressState() *progressState {
	return &progressState{maxLen: 400}
}

func (p *progressState) set(step, label, detail string, item, total float64, running bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.value = Progress{Step: cleanUTF8(step), Label: cleanUTF8(label), Item: clamp01(item),
		Total: clamp01(total), Running: running, Detail: cleanUTF8(detail)}
}

func (p *progressState) setError(step string, err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.value.Running = false
	p.value.Error = cleanUTF8(err.Error())
	p.value.Step = step
}

func (p *progressState) finish(label string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.value = Progress{Step: "done", Label: cleanUTF8(label), Item: 1, Total: 1, Running: false}
}

func (p *progressState) snapshot() Progress {
	p.mu.Lock()
	defer p.mu.Unlock()
	value := p.value
	value.Step = cleanUTF8(value.Step)
	value.Label = cleanUTF8(value.Label)
	value.Detail = cleanUTF8(value.Detail)
	value.Error = cleanUTF8(value.Error)
	return value
}

func (p *progressState) logf(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	line := cleanUTF8(fmt.Sprintf(format, args...))
	p.lines = append(p.lines, line)
	if len(p.lines) > p.maxLen {
		p.lines = p.lines[len(p.lines)-p.maxLen:]
	}
}

func (p *progressState) logLines() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.lines))
	for index, line := range p.lines {
		out[index] = cleanUTF8(line)
	}
	return out
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
