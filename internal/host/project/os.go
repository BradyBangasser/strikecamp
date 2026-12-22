package project

import (
	"fmt"
	"os"
	"runtime"
	"strings"
)

// OS is a base image you can pick for a new project. Each is pinned by
// digest here; camp never resolves a tag at creation time.
type OS struct {
	Key    string // for --os
	Label  string
	Family string // Toolbx or Dev Containers
	Image  string // pinned
	User   string // remoteUser for devcontainer.json, if not root
	Distro string // fedora, ubuntu, debian or arch: its package mirrors preset
}

// OSes are the choices, the default first. Toolbx images are made for
// interactive work (shell defaults, colors, man pages, sudo); Dev
// Containers images are the devcontainer.json standard (user vscode).
var OSes = forArch(allOSes, runtime.GOARCH)

// x86Only are images with no arm64 build.
var x86Only = map[string]bool{"arch": true}

func forArch(all []OS, arch string) []OS {
	var out []OS
	for _, o := range all {
		if arch == "amd64" || !x86Only[o.Key] {
			out = append(out, o)
		}
	}
	return out
}

var allOSes = []OS{
	{"fedora", "Fedora 45", "Toolbx", "registry.fedoraproject.org/fedora-toolbox@sha256:10cd3eb097ffab8f527f9a3ccb2190b4537063856d10b8864644f6b0896bf372", "", "fedora"},
	{"ubuntu", "Ubuntu 24.04", "Toolbx", "quay.io/toolbx/ubuntu-toolbox@sha256:9639e52d7df33ba2e1eed97d2469e9b5af47266ff3f5b0cf9fc6319899e4a76e", "", "ubuntu"},
	{"debian", "Debian 12", "Toolbx", "quay.io/toolbx-images/debian-toolbox@sha256:463a5c740ed90a4d2cd54d9876c4048e064aec870879771592cb9a4140dc23c7", "", "debian"},
	{"arch", "Arch Linux", "Toolbx", "quay.io/toolbx/arch-toolbox@sha256:70057f7e835987bb3ca0da7a056cf5f2b80ea0812d1d7d88e19abf99b1f0e3eb", "", "arch"},
	{"devcontainer-ubuntu", "Ubuntu 24.04", "Dev Containers", "mcr.microsoft.com/devcontainers/base@sha256:d94c97dd9cacf183d0a6fd12a8e87b526e9e928307674ae9c94139139c0c6eae", "vscode", "ubuntu"},
	{"devcontainer-debian", "Debian 12", "Dev Containers", "mcr.microsoft.com/devcontainers/base@sha256:23fa69fed758b7927c60061317d73baf7d66b9fca5c344e80bce3a940b229af0", "vscode", "debian"},
}

// DefaultOS is used when none is picked.
const DefaultOS = "fedora"

// FindOS looks up a choice by key.
func FindOS(key string) (OS, error) {
	for _, o := range OSes {
		if o.Key == key {
			return o, nil
		}
	}
	keys := make([]string, len(OSes))
	for i, o := range OSes {
		keys[i] = o.Key
	}
	return OS{}, fmt.Errorf("unknown OS %q (choose one of: %s)", key, strings.Join(keys, ", "))
}

// OSForImage is the choice an image belongs to, if any.
func OSForImage(img string) (OS, bool) {
	for _, o := range OSes {
		if o.Image == img {
			return o, true
		}
	}
	return OS{}, false
}

// osRelease is read to match the host's OS.
var osRelease = "/etc/os-release"

// HostOS is the catalog entry for the host's distribution (Fedora on a
// Fedora host, and so on), or DefaultOS.
func HostOS() string {
	b, err := os.ReadFile(osRelease)
	if err != nil {
		return DefaultOS
	}
	id := ""
	for _, l := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(l, "ID="); ok {
			id = strings.Trim(v, `"' `)
		}
	}
	for _, o := range OSes {
		if o.Family == "Toolbx" && o.Distro == id {
			return o.Key
		}
	}
	return DefaultOS
}
