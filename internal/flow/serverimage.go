package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// On Docker, camp's servers (staging, proxy, port relays) run from an
// image holding camp's own binary, because Docker can't copy files into a
// read-only container. The image is built from the pinned helper image
// with no network and nothing but the binary; it's owned by _personal
// (shared, read-only, like the package layer) and rebuilt when camp
// changes. On Podman the binary is copied in instead and this is unused.

const serverBin = podman.ServerBin

var serverOnce sync.Once
var serverErr error

// ensureServerImage builds or finds the server image (Docker only).
func ensureServerImage(ctx context.Context) error {
	if podman.Engine() != podman.EngineDocker {
		return nil
	}
	serverOnce.Do(func() { serverErr = buildServerImage(ctx) })
	return serverErr
}

func buildServerImage(ctx context.Context) error {
	bin, err := staticBinary()
	if err != nil {
		return err
	}
	f, err := os.Open(bin)
	if err != nil {
		return err
	}
	h := sha256.New()
	io.WriteString(h, project.DefaultImage+"\n")
	_, err = io.Copy(h, f)
	f.Close()
	if err != nil {
		return err
	}
	tag := "localhost/camp-server:" + hex.EncodeToString(h.Sum(nil))[:16]
	if ok, err := podman.Exists(ctx, podman.Image, tag); err != nil {
		return err
	} else if !ok {
		dir, err := os.MkdirTemp("", "camp-server-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		data, err := os.ReadFile(bin)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, "camp"), data, 0o755); err != nil {
			return err
		}
		df := "FROM " + project.DefaultImage + "\nCOPY camp " + serverBin + "\n"
		if err := os.WriteFile(filepath.Join(dir, "Containerfile"), []byte(df), 0o644); err != nil {
			return err
		}
		args := []string{"build", "--network", "none", "--pull=never", "--file", filepath.Join(dir, "Containerfile"), "--tag", tag}
		args = append(args, podman.LabelArgs(personalOwner, podman.RoleImage)...)
		if _, err := podman.Run(ctx, append(args, dir)...); err != nil {
			return err
		}
	}
	podman.ServerImage = tag
	// Older server images (from an earlier camp) aren't needed.
	if old, err := podman.ListOwned(ctx, podman.Image, personalOwner); err == nil {
		for _, o := range old {
			if o != tag && strings.HasPrefix(o, "localhost/camp-server:") {
				podman.Remove(ctx, podman.Image, o, personalOwner)
			}
		}
	}
	return nil
}

// serverImage is the image a camp server container runs.
func serverImage() string {
	if podman.ServerImage != "" {
		return podman.ServerImage
	}
	return project.DefaultImage
}

func init() { podman.AppBinary = staticBinary }

// serverEntry is the server binary's path in its container.
func serverEntry(path string) string {
	if podman.Engine() == podman.EngineApptainer {
		return podman.AppBinPath // camp binds its binary into every container
	}
	if podman.ServerImage != "" {
		return serverBin
	}
	return path
}

// installServer copies camp's binary into a server container (Podman).
func installServer(ctx context.Context, name, path string) error {
	if podman.ServerImage != "" || podman.Engine() == podman.EngineApptainer {
		return nil // already in the image
	}
	bin, err := staticBinary()
	if err != nil {
		return err
	}
	_, err = podman.Run(ctx, "cp", bin, name+":"+path)
	return err
}
