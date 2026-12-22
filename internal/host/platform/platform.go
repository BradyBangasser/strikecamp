// Package platform says what camp runs on: Linux, Linux inside WSL2 on
// Windows, or macOS (Apple silicon), and holds what differs between them
// on the host side (browsers, temp folders for a Windows browser).
package platform

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Kinds.
const (
	Linux = "linux"
	WSL   = "wsl"
	MacOS = "macos"
)

var procVersion = "/proc/version"

// Kind is the host camp runs on.
func Kind() string {
	if runtime.GOOS == "darwin" {
		return MacOS
	}
	if b, err := os.ReadFile(procVersion); err == nil && strings.Contains(strings.ToLower(string(b)), "microsoft") {
		return WSL
	}
	if _, err := os.Stat("/proc/sys/fs/binfmt_misc/WSLInterop"); err == nil {
		return WSL
	}
	return Linux
}

// Label names the host for messages.
func Label() string {
	switch Kind() {
	case MacOS:
		return "macOS"
	case WSL:
		return "WSL2 (Windows)"
	}
	return "Linux"
}

// Browsers are Chromium-family browsers outside PATH: the app bundles on
// macOS, the Windows installs on WSL (run through WSL's interop).
func Browsers() []string {
	switch Kind() {
	case MacOS:
		var out []string
		for _, app := range []string{"Brave Browser", "Google Chrome", "Chromium", "Microsoft Edge"} {
			for _, root := range []string{"/Applications", filepath.Join(os.Getenv("HOME"), "Applications")} {
				out = append(out, filepath.Join(root, app+".app", "Contents", "MacOS", app))
			}
		}
		return out
	case WSL:
		return []string{
			"/mnt/c/Program Files/BraveSoftware/Brave-Browser/Application/brave.exe",
			"/mnt/c/Program Files/Google/Chrome/Application/chrome.exe",
			"/mnt/c/Program Files (x86)/Microsoft/Edge/Application/msedge.exe",
			"/mnt/c/Program Files/Microsoft/Edge/Application/msedge.exe",
		}
	}
	return nil
}

// WindowsBrowser: bin is a Windows program (WSL), so its profile folder
// must be a Windows path.
func WindowsBrowser(bin string) bool {
	return Kind() == WSL && strings.HasSuffix(strings.ToLower(bin), ".exe")
}

// WindowsTemp makes a fresh folder in Windows' temp folder for a Windows
// browser's throwaway profile. It returns the WSL path (to delete it) and
// the Windows path (to give the browser).
func WindowsTemp(prefix string) (wslPath, winPath string, err error) {
	out, err := exec.Command("cmd.exe", "/c", "echo %TEMP%").Output()
	if err != nil {
		return "", "", err
	}
	win := strings.TrimSpace(string(out))
	u, err := exec.Command("wslpath", "-u", win).Output()
	if err != nil {
		return "", "", err
	}
	dir, err := os.MkdirTemp(strings.TrimSpace(string(u)), prefix)
	if err != nil {
		return "", "", err
	}
	w, err := exec.Command("wslpath", "-w", dir).Output()
	if err != nil {
		os.RemoveAll(dir)
		return "", "", err
	}
	return dir, strings.TrimSpace(string(w)), nil
}
