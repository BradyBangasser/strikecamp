package platform

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestKindReadsWSLKernel(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip()
	}
	f := filepath.Join(t.TempDir(), "version")
	old := procVersion
	defer func() { procVersion = old }()
	procVersion = f
	os.WriteFile(f, []byte("Linux version 6.6.87.2-microsoft-standard-WSL2 (root@x)"), 0o644)
	if Kind() != WSL {
		t.Error("WSL kernel not seen")
	}
	if !WindowsBrowser("/mnt/c/Program Files/Google/Chrome/Application/chrome.exe") || WindowsBrowser("/usr/bin/chromium") {
		t.Error("windows browser detection")
	}
}
