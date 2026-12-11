package launcher

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestQuickConfigApplyWritesSelectedAccount(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "qsick.json"), []byte(`{"data_dir":"data"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Launcher{settings: Settings{InstallDir: root}}
	result, err := l.QuickConfigApply("maimai", "3905548034")
	if err != nil {
		t.Fatal(err)
	}
	if !result.Added || result.Option != "麦麦" {
		t.Fatalf("unexpected result: %+v", result)
	}
	path := filepath.Join(root, "data", "network_profiles", "3905548034.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var profiles []map[string]any
	if err := json.Unmarshal(raw, &profiles); err != nil {
		t.Fatal(err)
	}
	if len(profiles) != 1 {
		t.Fatalf("expected one profile, got %d", len(profiles))
	}
	profile := profiles[0]
	if profile["kind"] != "ws_server" || profile["port"] != float64(5154) ||
		profile["instance"] != "3905548034" || profile["report_self_message"] != true {
		t.Fatalf("unexpected profile: %#v", profile)
	}

	result, err = l.QuickConfigApply("yunzai", "3905548034")
	if err != nil || !result.Added {
		t.Fatalf("yunzai apply: %+v %v", result, err)
	}
	if raw, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &profiles); err != nil || len(profiles) != 2 {
		t.Fatalf("expected two profiles: %s %v", raw, err)
	}
}

func TestQuickPortAvailableRejectsBoundPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	if err := quickPortAvailable("127.0.0.1", listener.Addr().(*net.TCPAddr).Port); err == nil {
		t.Fatal("expected an occupied port to be rejected")
	}
}

func TestQuickConfigApplyRejectsOccupiedPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:5154")
	if err != nil {
		t.Skipf("port 5154 is already occupied: %v", err)
	}
	defer listener.Close()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "qsick.json"), []byte(`{"data_dir":"data"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	l := &Launcher{settings: Settings{InstallDir: root}}
	if _, err := l.QuickConfigApply("maimai", "3905548034"); err == nil {
		t.Fatal("expected occupied port to abort the write")
	}
	path := filepath.Join(root, "data", "network_profiles", "3905548034.json")
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("profile should not be written when precheck fails: %v", err)
	}
}
