package launcher

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed quick_connect.json
var quickConfigFS embed.FS

// QuickConfigOption is one item in the overview quick-connect dropdown.
// The profile itself stays in quick_connect.json and is never copied to AppData.
type QuickConfigOption struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

type quickConfigFile struct {
	Options []struct {
		ID          string         `json:"id"`
		Label       string         `json:"label"`
		Description string         `json:"description"`
		Profile     map[string]any `json:"profile"`
	} `json:"options"`
}

// QuickConfigAccount is a currently logged-in pipe session.
type QuickConfigAccount struct {
	UIN      string `json:"uin"`
	Nickname string `json:"nickname"`
	Port     int    `json:"port"`
	Session  string `json:"session"`
}

// QuickConfigResult reports which account file was changed.
type QuickConfigResult struct {
	Option   string `json:"option"`
	Account  string `json:"account"`
	Nickname string `json:"nickname"`
	Path     string `json:"path"`
	ID       string `json:"id"`
	Added    bool   `json:"added"`
	Updated  bool   `json:"updated"`
}

func loadQuickConfig() (quickConfigFile, error) {
	raw, err := quickConfigFS.ReadFile("quick_connect.json")
	if err != nil {
		return quickConfigFile{}, err
	}
	var data quickConfigFile
	if err := json.Unmarshal(raw, &data); err != nil {
		return quickConfigFile{}, fmt.Errorf("quick_connect.json: %w", err)
	}
	if len(data.Options) == 0 {
		return quickConfigFile{}, errors.New("quick_connect.json: no options")
	}
	return data, nil
}

// QuickConfigOptions returns the dropdown options. The source JSON is embedded
// in the manager binary; it is not extracted into AppData at runtime.
func (l *Launcher) QuickConfigOptions() []QuickConfigOption {
	data, err := loadQuickConfig()
	if err != nil {
		return nil
	}
	out := make([]QuickConfigOption, 0, len(data.Options))
	for _, item := range data.Options {
		out = append(out, QuickConfigOption{
			ID: item.ID, Label: item.Label, Description: item.Description,
		})
	}
	return out
}

func (l *Launcher) quickConfigOption(id string) (map[string]any, string, error) {
	data, err := loadQuickConfig()
	if err != nil {
		return nil, "", err
	}
	for _, item := range data.Options {
		if item.ID == strings.TrimSpace(id) {
			profile := make(map[string]any, len(item.Profile)+3)
			for key, value := range item.Profile {
				profile[key] = value
			}
			return profile, item.Label, nil
		}
	}
	return nil, "", fmt.Errorf("未知快速接入选项 %q", id)
}

func (l *Launcher) quickInstallDir() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.TrimSpace(l.settings.InstallDir)
}

func quickSessionPort(raw []byte) int {
	var cfg struct {
		NowPort int `json:"nowport"`
		Port    int `json:"port"`
		Session struct {
			NowPort int `json:"nowport"`
			Port    int `json:"port"`
		} `json:"session"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return 0
	}
	for _, candidate := range []int{cfg.Session.NowPort, cfg.NowPort, cfg.Session.Port, cfg.Port} {
		if candidate > 0 {
			return candidate
		}
	}
	return 0
}

func probeQuickAccount(port int) (QuickConfigAccount, bool) {
	if port <= 0 {
		return QuickConfigAccount{}, false
	}
	body := strings.NewReader(`{"op":"login.info","params":{}}`)
	request, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://127.0.0.1:%d/action", port), body)
	if err != nil {
		return QuickConfigAccount{}, false
	}
	request.Header.Set("Content-Type", "application/json")
	client := &http.Client{
		Timeout: 2500 * time.Millisecond,
		Transport: &http.Transport{
			Proxy: nil,
			DialContext: (&net.Dialer{
				Timeout: 700 * time.Millisecond,
			}).DialContext,
		},
	}
	response, err := client.Do(request)
	if err != nil {
		return QuickConfigAccount{}, false
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, 256*1024))
	if err != nil {
		return QuickConfigAccount{}, false
	}
	var payload struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
		Data  struct {
			UIN      any    `json:"uin"`
			UserID   any    `json:"user_id"`
			Nickname string `json:"nickname"`
		} `json:"data"`
	}
	if json.Unmarshal(raw, &payload) != nil || !payload.OK {
		return QuickConfigAccount{}, false
	}
	uin := quickUIN(payload.Data.UIN)
	if uin == "" {
		uin = quickUIN(payload.Data.UserID)
	}
	return QuickConfigAccount{
		UIN: uin, Nickname: strings.TrimSpace(payload.Data.Nickname), Port: port,
	}, true
}

func quickUIN(value any) string {
	switch item := value.(type) {
	case string:
		return strings.TrimSpace(item)
	case float64:
		if item == 0 {
			return ""
		}
		return strconv.FormatFloat(item, 'f', -1, 64)
	case json.Number:
		return item.String()
	default:
		return ""
	}
}

func isUIN(value string) bool {
	if value == "" || len(value) > 20 {
		return false
	}
	for _, char := range value {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// QuickConfigAccounts probes every Pipe/dll session on its current nowport.
// A session only counts when its own DLL answers login.info with a real uin.
func (l *Launcher) QuickConfigAccounts() ([]QuickConfigAccount, error) {
	if l.signatureMode() {
		return nil, errors.New("签名模式不依赖 QQ 客户端，已跳过 Pipe 会话扫描")
	}
	installDir := l.quickInstallDir()
	if installDir == "" {
		return nil, errors.New("还没有选择 QSICK 安装目录")
	}
	sessionRoot := filepath.Join(installDir, "headlessClient", "Pipe", "dll")
	entries, err := os.ReadDir(sessionRoot)
	if err != nil {
		return nil, fmt.Errorf("读取 Pipe 会话目录失败：%w", err)
	}
	seen := map[string]bool{}
	accounts := make([]QuickConfigAccount, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(sessionRoot, entry.Name(), "qsick_pipe.json"))
		if err != nil {
			continue
		}
		account, ok := probeQuickAccount(quickSessionPort(raw))
		if !ok || seen[account.UIN] {
			continue
		}
		seen[account.UIN] = true
		account.Session = entry.Name()
		if account.Nickname == "" {
			account.Nickname = account.UIN
		}
		accounts = append(accounts, account)
	}
	sort.Slice(accounts, func(i, j int) bool {
		return accounts[i].UIN < accounts[j].UIN
	})
	return accounts, nil
}

func quickDataDir(installDir string) string {
	dataDir := "data"
	raw, err := os.ReadFile(filepath.Join(installDir, "qsick.json"))
	if err == nil {
		var cfg struct {
			DataDir string `json:"data_dir"`
		}
		if json.Unmarshal(raw, &cfg) == nil && strings.TrimSpace(cfg.DataDir) != "" {
			dataDir = strings.TrimSpace(cfg.DataDir)
		}
	}
	if filepath.IsAbs(dataDir) {
		return dataDir
	}
	return filepath.Join(installDir, dataDir)
}

func quickProfileID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 16)
}

func quickProfileMatches(existing, wanted map[string]any) bool {
	if str(existing["kind"]) != str(wanted["kind"]) {
		return false
	}
	if str(existing["kind"]) == "ws_client" {
		return str(existing["url"]) == str(wanted["url"])
	}
	return str(existing["port"]) == str(wanted["port"]) &&
		str(existing["host"]) == str(wanted["host"])
}

func str(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

func quickProfilePort(profile map[string]any) (string, int, bool) {
	if str(profile["kind"]) != "ws_server" {
		return "", 0, false
	}
	host := strings.TrimSpace(str(profile["host"]))
	if host == "" {
		host = "127.0.0.1"
	}
	var port int
	switch value := profile["port"].(type) {
	case float64:
		port = int(value)
	case int:
		port = value
	case json.Number:
		port, _ = strconv.Atoi(value.String())
	case string:
		port, _ = strconv.Atoi(value)
	}
	return host, port, port > 0
}

func quickPortAvailable(host string, port int) error {
	listener, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(port)))
	if err != nil {
		return fmt.Errorf("端口 %s:%d 已被占用：%v", host, port, err)
	}
	_ = listener.Close()
	return nil
}

// QuickConfigApply adds (or re-enables) the selected profile under the given
// account's network_profiles/<uin>.json. It never touches another account's file.
func (l *Launcher) QuickConfigApply(optionID, uin string) (QuickConfigResult, error) {
	result := QuickConfigResult{Option: optionID, Account: uin}
	uin = strings.TrimSpace(uin)
	if !isUIN(uin) {
		return result, errors.New("账号 uin 无效")
	}
	profile, label, err := l.quickConfigOption(optionID)
	if err != nil {
		return result, err
	}
	installDir := l.quickInstallDir()
	if installDir == "" {
		return result, errors.New("还没有选择 QSICK 安装目录")
	}
	result.Option = label
	path := filepath.Join(quickDataDir(installDir), "network_profiles", uin+".json")
	var profiles []map[string]any
	if raw, readErr := os.ReadFile(path); readErr == nil {
		if json.Unmarshal(raw, &profiles) != nil {
			return result, fmt.Errorf("网络配置文件不是 JSON 数组：%s", path)
		}
	} else if !os.IsNotExist(readErr) {
		return result, fmt.Errorf("读取网络配置失败：%w", readErr)
	}

	now := time.Now().Unix()
	profile["instance"] = uin
	profile["enabled"] = true
	profile["protocol"] = "onebotv11"
	profile["updated_at"] = now
	matchIndex := -1
	for index, existing := range profiles {
		if quickProfileMatches(existing, profile) {
			matchIndex = index
			break
		}
	}
	// A new server listener must not silently take a port that something else
	// is already listening on. Updating an existing matching profile keeps its
	// own listener, so it is allowed.
	if matchIndex < 0 {
		if host, port, ok := quickProfilePort(profile); ok {
			if err := quickPortAvailable(host, port); err != nil {
				return result, err
			}
		}
	}
	for index, existing := range profiles {
		if index != matchIndex {
			continue
		}
		profile["id"] = str(existing["id"])
		if profile["id"] == "" {
			profile["id"] = quickProfileID()
		}
		for key, value := range profile {
			existing[key] = value
		}
		profiles[index] = existing
		result.Updated = true
		result.ID = str(profile["id"])
		break
	}
	if result.ID == "" {
		profile["id"] = quickProfileID()
		profiles = append(profiles, profile)
		result.Added = true
		result.ID = str(profile["id"])
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return result, err
	}
	raw, err := json.MarshalIndent(profiles, "", "  ")
	if err != nil {
		return result, err
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return result, err
	}
	result.Path = path
	result.Nickname = uin
	return result, nil
}
