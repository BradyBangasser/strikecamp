package flow

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

func proxyImage() string { return project.DefaultImage }

// imageFor returns the image a container runs: its approved pin, or an
// image built from the approved commit.
func (s *session) imageFor(ctx context.Context, c *config.Container) (string, error) {
	a := s.approved()
	if c.Build == nil {
		pin := a.Pins[c.Image]
		if pin == "" {
			return "", fmt.Errorf("%s: image %s has no approved pin", c.Name, c.Image)
		}
		return pin, nil
	}
	text, err := config.RewriteFrom(c.Build.Text, func(img string) (string, error) {
		if pin := a.Pins[img]; pin != "" {
			return pin, nil
		}
		return "", fmt.Errorf("%s: FROM %s has no approved pin", c.Build.Dockerfile, img)
	})
	if err != nil {
		return "", err
	}
	tree, err := s.g.TreeID(ctx, s.rev, c.Build.Context)
	if err != nil || tree == "" {
		return "", fmt.Errorf("%s: build context %q not in the repo", c.Name, c.Build.Context)
	}
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00", text, tree, c.Build.Target)
	keys := make([]string, 0, len(c.Build.Args))
	for k := range c.Build.Args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\x00", k, c.Build.Args[k])
	}
	tag := s.p.BuildTag(hex.EncodeToString(h.Sum(nil))[:16])
	switch err := podman.CheckOwned(ctx, podman.Image, tag, s.p.Name); {
	case err == nil:
		return tag, nil
	case !errors.Is(err, podman.ErrNotFound):
		return "", err
	}
	if err := s.build(ctx, tag, text, c.Build); err != nil {
		return "", fmt.Errorf("build %s: %w", c.Name, err)
	}
	return tag, nil
}

// build runs podman build inside an anchor container's network namespace,
// so the build's only way out is the proxy. The context is the build
// directory of the approved commit, from the host bare repo.
func (s *session) build(ctx context.Context, tag, dockerfile string, b *config.Build) error {
	p := s.p
	if err := s.ensureProxy(ctx); err != nil {
		return err
	}
	ip, err := s.proxyIP(ctx)
	if err != nil {
		return err
	}
	if err := podman.Remove(ctx, podman.Container, p.BuildAnchor(), p.Name); err != nil {
		return err
	}
	if _, err := podman.Run(ctx, anchorArgs(p)...); err != nil {
		return err
	}
	defer podman.Remove(context.WithoutCancel(ctx), podman.Container, p.BuildAnchor(), p.Name)
	pid, err := podman.Run(ctx, "container", "inspect", "--format", "{{.State.Pid}}", p.BuildAnchor())
	pid = strings.TrimSpace(pid)
	if err != nil || pid == "" || pid == "0" {
		return fmt.Errorf("build anchor not running: %v", err)
	}
	dir, err := os.MkdirTemp("", "camp-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	df := filepath.Join(dir, "Dockerfile") // outside the context
	if err := os.WriteFile(df, []byte(dockerfile), 0o600); err != nil {
		return err
	}
	ctxDir := filepath.Join(dir, "context")
	if err := os.Mkdir(ctxDir, 0o700); err != nil {
		return err
	}
	tarball, err := s.g.Archive(ctx, s.rev, b.Context)
	if err != nil {
		return err
	}
	if err := extract(tarball, ctxDir); err != nil {
		return fmt.Errorf("build context: %w", err)
	}
	_, err = podman.Run(ctx, buildArgs(p, "/proc/"+pid+"/ns/net", ip, tag, df, ctxDir, b)...)
	return err
}

// extract unpacks a git archive into dir: directories and regular files
// only. Symlinks are skipped, so nothing written can point outside dir.
func extract(data []byte, dir string) error {
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := filepath.Clean(h.Name)
		if filepath.IsAbs(name) || name == ".." || strings.HasPrefix(name, "../") {
			return fmt.Errorf("unsafe path %q", h.Name)
		}
		target := filepath.Join(dir, name)
		switch h.Typeflag {
		case tar.TypeDir:
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			mode := os.FileMode(0o644)
			if h.Mode&0o111 != 0 {
				mode = 0o755
			}
			f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
			if err != nil {
				return err
			}
			_, err = io.Copy(f, tr)
			f.Close()
			if err != nil {
				return err
			}
		}
	}
}
