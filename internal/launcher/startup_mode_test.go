package launcher

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// useManagerSettingsFile redirects the settings path to a temp file and,
// when body is non-empty, writes it as the persisted settings.
func useManagerSettingsFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "settings.json")
	previous := settingsPathHook
	settingsPathHook = func() (string, error) { return path, nil }
	t.Cleanup(func() { settingsPathHook = previous })
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return path
}

func TestStartupModePresenceComesFromRawJSON(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		wantMode    string
		wantPresent bool
	}{
		{"legacy without key", `{"install_dir":"D:\\QSICK"}`, "", false},
		{"normal", `{"startup_mode":"normal"}`, StartupModeNormal, true},
		{"signature", `{"startup_mode":"signature"}`, StartupModeSignature, true},
		// An explicit empty/bogus value is still a present key; it must not be
		// rewritten into normal, but it is not a valid selected mode either.
		{"empty key", `{"startup_mode":""}`, "", true},
		{"bogus value", `{"startup_mode":"bogus"}`, "", true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			useManagerSettingsFile(t, testCase.body)
			settings := loadSettings()
			if settings.StartupMode != testCase.wantMode {
				t.Fatalf("StartupMode = %q, want %q", settings.StartupMode, testCase.wantMode)
			}
			if settings.startupModePresent != testCase.wantPresent {
				t.Fatalf("startupModePresent = %v, want %v", settings.startupModePresent, testCase.wantPresent)
			}
		})
	}
	if got := defaultSettings().StartupMode; got != "" {
		t.Fatalf("default settings must not pick a startup mode, got %q", got)
	}
}

func TestStartupModeOmittedUntilChosenThenSavedRoundtrip(t *testing.T) {
	path := useManagerSettingsFile(t, "")
	launcher := &Launcher{settings: loadSettings(), progress: newProgressState()}
	if !launcher.StartupModeMissing() || launcher.StartupModeKnown() {
		t.Fatal("fresh settings should be missing/unknown")
	}

	// Saving an unrelated setting before the user chooses must not materialize
	// startup_mode or default it to normal.
	settings := launcher.settings
	settings.Theme = ThemeDark
	if err := launcher.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["startup_mode"]; ok {
		t.Fatalf("startup_mode must stay omitted before the user chooses: %s", data)
	}
	if !launcher.StartupModeMissing() {
		t.Fatal("saving unrelated settings must keep startup_mode missing")
	}

	// Choosing a mode saves immediately.
	if err := launcher.SetStartupMode(StartupModeSignature); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["startup_mode"]) != `"signature"` {
		t.Fatalf("startup_mode not persisted: %s", data)
	}
	reloaded := loadSettings()
	if reloaded.StartupMode != StartupModeSignature || !reloaded.startupModePresent {
		t.Fatalf("roundtrip failed: %+v", reloaded)
	}
	if launcher.StartupModeMissing() {
		t.Fatal("chosen mode must count as present")
	}

	// The settings form sends the whole object. If it omits startup_mode (or
	// sends a bogus value), the already chosen mode must survive.
	settings = launcher.settings
	settings.Theme = ThemeLight
	settings.StartupMode = ""
	if err := launcher.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if launcher.settings.StartupMode != StartupModeSignature {
		t.Fatalf("SaveSettings wiped startup mode: %q", launcher.settings.StartupMode)
	}
	settings = launcher.settings
	settings.StartupMode = "bogus"
	if err := launcher.SaveSettings(settings); err != nil {
		t.Fatal(err)
	}
	if launcher.settings.StartupMode != StartupModeSignature {
		t.Fatalf("invalid form value wiped startup mode: %q", launcher.settings.StartupMode)
	}
	if got := loadSettings().StartupMode; got != StartupModeSignature {
		t.Fatalf("persisted mode = %q, want signature", got)
	}

	// SetDir is another settings save path; it must preserve the chosen mode.
	parent := t.TempDir()
	if err := launcher.SetDir(parent); err != nil {
		t.Fatal(err)
	}
	if got := loadSettings().StartupMode; got != StartupModeSignature {
		t.Fatalf("SetDir wiped startup mode: %q", got)
	}
	// Invalid explicit choices are rejected.
	if err := launcher.SetStartupMode("bogus"); err == nil {
		t.Fatal("invalid startup mode should be rejected")
	}
}

func TestStartupModeLaunchArgs(t *testing.T) {
	normalSource := []string{"run", "--no-sync", "python", "-m", "qsick"}
	if got := sourceLaunchArgs(StartupModeNormal); !reflect.DeepEqual(got, normalSource) {
		t.Fatalf("normal source args changed: %v", got)
	}
	if got := sourceLaunchArgs(""); !reflect.DeepEqual(got, normalSource) {
		t.Fatalf("unknown mode must keep normal source args: %v", got)
	}
	signatureSource := append(append([]string{}, normalSource...), "--signature")
	if got := sourceLaunchArgs(StartupModeSignature); !reflect.DeepEqual(got, signatureSource) {
		t.Fatalf("signature source args = %v, want %v", got, signatureSource)
	}

	if got := frozenLaunchArgs(StartupModeNormal, false); len(got) != 0 {
		t.Fatalf("normal frozen args without --no-browser support = %v", got)
	}
	if got := frozenLaunchArgs(StartupModeNormal, true); !reflect.DeepEqual(got, []string{"--no-browser"}) {
		t.Fatalf("normal frozen args changed: %v", got)
	}
	if got := frozenLaunchArgs(StartupModeSignature, false); !reflect.DeepEqual(got, []string{"--signature"}) {
		t.Fatalf("signature frozen args without --no-browser support = %v", got)
	}
	if got := frozenLaunchArgs(StartupModeSignature, true); !reflect.DeepEqual(got, []string{"--no-browser", "--signature"}) {
		t.Fatalf("signature frozen args = %v", got)
	}
}

func TestSignatureModeSkipsRuntimeChecksFetchAndPipeScan(t *testing.T) {
	dir := t.TempDir()
	signature := &Launcher{
		settings: Settings{InstallDir: dir, QSICKSource: SourceGitHub, StartupMode: StartupModeSignature},
		progress: newProgressState(),
	}
	runtime := stepByKey(signature.Check(), "runtime")
	if runtime == nil || runtime.State != "ok" ||
		!strings.Contains(runtime.Detail, "签名模式") || !strings.Contains(runtime.Detail, "跳过") {
		t.Fatalf("signature mode runtime step should be satisfied/skipped: %+v", runtime)
	}

	normal := &Launcher{
		settings: Settings{InstallDir: dir, QSICKSource: SourceGitHub},
		progress: newProgressState(),
	}
	if step := stepByKey(normal.Check(), "runtime"); step == nil || step.State == "ok" {
		t.Fatalf("normal mode must still require the runtime: %+v", step)
	}

	if got := signature.FetchRuntime(); got != "skipped" {
		t.Fatalf("signature FetchRuntime = %q, want skipped", got)
	}
	if _, err := signature.QuickConfigAccounts(); err == nil || !strings.Contains(err.Error(), "签名模式") {
		t.Fatalf("signature QuickConfigAccounts should skip pipe scan: %v", err)
	}
}

func TestAutoStartWaitsForKnownStartupMode(t *testing.T) {
	launcher := &Launcher{
		settings: Settings{AutoStartQSICK: true},
		progress: newProgressState(),
	}
	launcher.MaybeAutoStartQSICK()
	logs := strings.Join(launcher.Console(), "\n")
	if !strings.Contains(logs, "尚未选择启动模式") {
		t.Fatalf("auto-start should wait for a selected mode, logs: %q", logs)
	}
}

func TestRestartReReadsPersistedStartupMode(t *testing.T) {
	useManagerSettingsFile(t, `{"install_dir":"","startup_mode":"signature"}`)
	launcher := &Launcher{
		settings: Settings{StartupMode: StartupModeNormal},
		progress: newProgressState(),
	}
	// In-memory says normal, disk says signature. Restart must use the disk
	// value; with no QSICK installed it should fail on the install, not on the
	// missing mode.
	if _, err := launcher.Restart(); errors.Is(err, ErrStartupModeRequired) {
		t.Fatalf("Restart ignored persisted signature mode: %v", err)
	}
	if launcher.settings.StartupMode != StartupModeSignature {
		t.Fatalf("Restart did not refresh mode from disk: %q", launcher.settings.StartupMode)
	}

	// Disk now lacks the key while memory still says signature: restart must
	// refuse to launch until the user chooses.
	useManagerSettingsFile(t, `{"install_dir":""}`)
	launcher.settings.StartupMode = StartupModeSignature
	if _, err := launcher.Restart(); !errors.Is(err, ErrStartupModeRequired) {
		t.Fatalf("Restart launched without a persisted mode: %v", err)
	}
	if launcher.settings.StartupMode != "" {
		t.Fatalf("mode should be unknown after re-reading legacy settings: %q", launcher.settings.StartupMode)
	}
}

func TestEnsureStartupModeSelectedPromptsOnceAndPersists(t *testing.T) {
	path := useManagerSettingsFile(t, `{"theme":"system"}`)
	launcher := &Launcher{settings: loadSettings(), progress: newProgressState()}
	previous := startupModeChooser
	calls := 0
	startupModeChooser = func() (string, bool) {
		calls++
		return StartupModeSignature, true
	}
	t.Cleanup(func() { startupModeChooser = previous })

	if !launcher.EnsureStartupModeSelected() {
		t.Fatal("selecting a mode should succeed")
	}
	if calls != 1 {
		t.Fatalf("startup selector called %d times, want 1", calls)
	}
	if launcher.settings.StartupMode != StartupModeSignature {
		t.Fatalf("selected mode not kept in memory: %q", launcher.settings.StartupMode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if string(raw["startup_mode"]) != `"signature"` {
		t.Fatalf("selected mode not persisted: %s", data)
	}
	if !launcher.EnsureStartupModeSelected() {
		t.Fatal("a known mode should need no prompt")
	}
	if calls != 1 {
		t.Fatalf("known mode prompted again, calls=%d", calls)
	}
}

func TestEnsureStartupModeSelectedCancelLeavesModeUnset(t *testing.T) {
	path := useManagerSettingsFile(t, `{"theme":"system"}`)
	launcher := &Launcher{settings: loadSettings(), progress: newProgressState()}
	previous := startupModeChooser
	startupModeChooser = func() (string, bool) { return "", false }
	t.Cleanup(func() { startupModeChooser = previous })

	if launcher.EnsureStartupModeSelected() {
		t.Fatal("dismissing the selector must not report a selected mode")
	}
	if launcher.StartupModeKnown() {
		t.Fatalf("dismissing the selector changed the mode: %q", launcher.settings.StartupMode)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["startup_mode"]; ok {
		t.Fatalf("dismissing the selector persisted a mode: %s", data)
	}
}

func stepByKey(steps []Step, key string) *Step {
	for index := range steps {
		if steps[index].Key == key {
			return &steps[index]
		}
	}
	return nil
}
