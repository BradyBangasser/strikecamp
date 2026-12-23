package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"

	"strikecamp/internal/host/project"
)

// embeddedServer is a Linux build of camp carried inside camp on hosts
// whose own binary can't run in a Linux container (macOS). Nil on Linux.
var embeddedServer []byte

// writeEmbeddedServer writes the embedded build to camp's state (once per
// version) and returns its path.
func writeEmbeddedServer() (string, error) { return writeServer(embeddedServer) }

// ownBinary is the program this process runs. If camp was updated while it
// runs (camp update renames a new binary over it), os.Executable names the
// new version, so the old one, which the kernel still has, is written to
// camp's state and used from there.
func ownBinary() (string, error) {
	if l, err := os.Readlink("/proc/self/exe"); err == nil && strings.HasSuffix(l, " (deleted)") {
		b, err := os.ReadFile("/proc/self/exe")
		if err != nil {
			return "", err
		}
		return writeServer(b)
	}
	return os.Executable()
}

func writeServer(bin []byte) (string, error) {
	root, err := project.StateRoot()
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(bin)
	path := filepath.Join(root, "server", hex.EncodeToString(h[:8]), "camp")
	if b, err := os.ReadFile(path); err == nil && sha256.Sum256(b) == h {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path+".tmp", bin, 0o755); err != nil {
		return "", err
	}
	return path, os.Rename(path+".tmp", path)
}
