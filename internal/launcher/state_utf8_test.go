package launcher

import (
	"encoding/json"
	"errors"
	"testing"
	"unicode/utf8"
)

// TestProgressSanitizesInvalidUTF8 验证子进程的 GBK 字节不会原样进入 IPC。
//
// 线上症状：控制台反复 "读取状态失败：cannot encode result: jsontext: invalid UTF-8"。
func TestProgressSanitizesInvalidUTF8(t *testing.T) {
	progress := newProgressState()
	progress.set("step", "label \xff", "detail \xfe", 0.2, 0.4, true)
	progress.logf("git 输出：%s", string([]byte{0xff, 0xfe, 0xfd}))
	progress.setError("step", errors.New("失败：\xff"))

	for _, line := range progress.logLines() {
		if !utf8.ValidString(line) {
			t.Fatalf("日志行非法 UTF-8：%q", line)
		}
	}
	snapshot := progress.snapshot()
	for name, value := range map[string]string{
		"Step": snapshot.Step, "Label": snapshot.Label,
		"Detail": snapshot.Detail, "Error": snapshot.Error,
	} {
		if !utf8.ValidString(value) {
			t.Fatalf("%s 非法 UTF-8：%q", name, value)
		}
	}
	if _, err := json.Marshal(snapshot); err != nil {
		t.Fatalf("进度快照无法编码：%v", err)
	}
}

// TestInfoSanitizesCommandOutput 验证 Info 里的子进程输出也会被清洗。
func TestInfoSanitizesCommandOutput(t *testing.T) {
	info := Info{}
	info.Python.Version = "Python \xff 3.14"
	info.UV.Version = "uv \xfe"
	info.System.OS = "Windows 11 \xff"
	info.Net.City = "秦虹 \xfe"
	sanitizeInfo(&info)
	if !utf8.ValidString(info.Python.Version) || !utf8.ValidString(info.UV.Version) ||
		!utf8.ValidString(info.System.OS) || !utf8.ValidString(info.Net.City) {
		t.Fatal("sanitizeInfo 没有清干净")
	}
	if _, err := json.Marshal(info); err != nil {
		t.Fatalf("Info 无法编码：%v", err)
	}
}


func TestTakeCompleteLinesKeepsSplitCharacters(t *testing.T) {
	zhong := []byte("中")
	// 第一次只写到多字节字符的前两字节，没有换行：不该切出半行。
	lines, rest := takeCompleteLines(append([]byte("a\n"), zhong[:2]...))
	if len(lines) != 1 || lines[0] != "a" || len(rest) != 2 {
		t.Fatalf("应只交付完整行，实际 lines=%q rest=%d 字节", lines, len(rest))
	}
	// 下一轮把剩下的字节和换行补齐。
	lines, rest = takeCompleteLines(append(append([]byte{}, rest...), zhong[2], '\n'))
	if len(lines) != 1 || lines[0] != "中" || len(rest) != 0 {
		t.Fatalf("补齐后应得到完整字符，实际 lines=%q rest=%d", lines, len(rest))
	}
}

func TestDecodeConsoleLineFallsBackToGBK(t *testing.T) {
	if got := decodeConsoleLine([]byte("中文")); got != "中文" {
		t.Fatalf("UTF-8 不该被改写：%q", got)
	}
	gbk := []byte{0xd6, 0xd0, 0xce, 0xc4} // GBK 的「中文」
	if got := decodeConsoleLine(gbk); got != "中文" {
		t.Fatalf("GBK 没解出来：%q", got)
	}
	if got := decodeConsoleLine([]byte{0xff, 0xfe}); !utf8.ValidString(got) {
		t.Fatalf("兜底结果不是合法 UTF-8：%q", got)
	}
}
