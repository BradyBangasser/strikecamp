package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"strikecamp/internal/host/project"
)

// embeddedServer is a Linux build of camp carried inside camp on hosts
// whose own binary can't run in a Linux container (macOS). Nil on Linux.
var embeddedServer []byte

// writeEmbeddedServer writes the embedded build to camp's state (once per
// version) and returns its path.
func writeEmbeddedServer() (string, error) {
	root, err := project.StateRoot()
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(embeddedServer)
	path := filepath.Join(root, "server", hex.EncodeToString(h[:8]), "camp")
	if b, err := os.ReadFile(path); err == nil && sha256.Sum256(b) == h {
		return path, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", err
	}
	if err := os.WriteFile(path+".tmp", embeddedServer, 0o755); err != nil {
		return "", err
	}
	return path, os.Rename(path+".tmp", path)
}
