package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeManagerDigest(t *testing.T) {
	want := "6b02cb8867cdd5201b03ced57250df29f8c628ca2bf27328af7effbf70d3ae92"
	for _, input := range []string{want, "SHA256:" + want, " sha256:" + want + " "} {
		if got := normalizeManagerDigest(input); got != want {
			t.Fatalf("normalize %q = %q, want %q", input, got, want)
		}
	}
	for _, input := range []string{"", "sha256:", "not-a-digest", want + "0"} {
		if got := normalizeManagerDigest(input); got != "" {
			t.Fatalf("normalize %q = %q, want empty", input, got)
		}
	}
}

func TestManagerFileSHA256MatchesStandardLibrary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manager.exe")
	data := []byte("manager self hash test")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	want := sha256.Sum256(data)
	got, err := managerFileSHA256(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != hex.EncodeToString(want[:]) {
		t.Fatalf("hash = %q, want %q", got, hex.EncodeToString(want[:]))
	}
}
