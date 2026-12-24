package flow

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestReadMason(t *testing.T) {
	p := filepath.Join(t.TempDir(), "mason")
	if l, err := readMason(p); err != nil || l != nil {
		t.Fatal(l, err)
	}
	os.WriteFile(p, []byte("# x\nlua-language-server\nrust-analyzer@2024-01-01 # pin\nlua-language-server\n"), 0o600)
	l, err := readMason(p)
	if err != nil || !slices.Equal(l, []string{"lua-language-server", "rust-analyzer@2024-01-01"}) {
		t.Fatal(l, err)
	}
	for _, bad := range []string{"$(x)", "a b;c", "-y", "A'B"} {
		os.WriteFile(p, []byte(bad+"\n"), 0o600)
		if _, err := readMason(p); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
