package flow

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

func proxyImage() string { return serverImage() }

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
	text, err := rewriteBuild(c, a.Pins, nil)
	if err != nil {
		return "", err
	}
	tree, err := s.g.TreeID(ctx, s.rev, c.Build.Context)
	if err != nil || tree == "" {
		return "", fmt.Errorf("%s: build context %q not in the repo", c.Name, c.Build.Context)
	}
	tag := s.p.BuildTag(buildHash(text, tree, c.Build))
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

// rewriteBuild is c's Dockerfile with every image it uses replaced by its
// approved pin, and labels (if any) on every layer.
func rewriteBuild(c *config.Container, pins map[string]string, labels []string) (string, error) {
	return config.RewriteBuild(c.Build.Text, config.Rewrite{
		Pin: func(img string) (string, error) {
			if pin := pins[img]; pin != "" {
				return pin, nil
			}
			return "", fmt.Errorf("%s: %s has no approved pin", c.Build.Dockerfile, img)
		},
		Labels:     labels,
		DropCaches: !podman.CachesPerProject(),
	})
}

// build builds an image from the approved commit: the context is its build
// directory, from the host bare repo.
func (s *session) build(ctx context.Context, tag, dockerfile string, b *config.Build) error {
	netns, ip, err := s.buildNet(ctx, s.allowlist(), false)
	if err != nil {
		return err
	}
	defer podman.Remove(context.WithoutCancel(ctx), podman.Container, s.p.BuildAnchor(), s.p.Name)
	dir, err := os.MkdirTemp("", "camp-build-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tarball, err := s.g.Archive(ctx, s.rev, b.Context)
	if err != nil {
		return err
	}
	if err := extract(tarball, dir); err != nil {
		return fmt.Errorf("build context: %w", err)
	}
	return buildImage(ctx, s.p, netns, ip, tag, dockerfile, dir, b, false, nil)
}

// buildNet starts the project's proxy and the anchor container whose
// network namespace a build joins, so the build's only way out is the
// proxy. reuse keeps an anchor that's already up.
func (s *session) buildNet(ctx context.Context, allow []string, reuse bool) (netns, proxyIP string, err error) {
	p := s.p
	if err := s.ensureProxyAllow(ctx, allow); err != nil {
		return "", "", fmt.Errorf("build proxy: %w", err)
	}
	if proxyIP, err = s.proxyIP(ctx); err != nil {
		return "", "", err
	}
	pid := 0
	if reuse {
		pid, _ = podman.Pid(ctx, p.BuildAnchor(), p.Name)
	}
	if pid == 0 {
		if err := podman.Remove(ctx, podman.Container, p.BuildAnchor(), p.Name); err != nil {
			return "", "", err
		}
		if _, err := podman.Run(ctx, anchorArgs(p)...); err != nil {
			return "", "", err
		}
		if pid, err = podman.Pid(ctx, p.BuildAnchor(), p.Name); err != nil || pid == 0 {
			return "", "", fmt.Errorf("build anchor not running: %v", err)
		}
	}
	return fmt.Sprintf("/proc/%d/ns/net", pid), proxyIP, nil
}

// buildImage runs one build in netns. cached keeps and reuses its layers,
// which needs a dockerfile labeled for the project (config.Rewrite).
func buildImage(ctx context.Context, p *project.Project, netns, proxyIP, tag, dockerfile, contextDir string, b *config.Build, cached bool, out io.Writer) error {
	if err := checkTriggers(ctx, dockerfile); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "camp-dockerfile-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	df := filepath.Join(dir, "Dockerfile") // outside the context
	if err := os.WriteFile(df, []byte(dockerfile), 0o600); err != nil {
		return err
	}
	args := buildArgs(p, netns, proxyIP, tag, df, contextDir, b)
	if cached {
		args = slices.DeleteFunc(args, func(a string) bool { return a == "--layers=false" || a == "--no-cache" })
		args = slices.Insert(args, 1, "--layers=true")
	}
	return podman.Build(ctx, p.CacheDir(), out, args...)
}

// checkTriggers refuses base images with ONBUILD instructions that name
// other images: the builder would run them, with images nobody approved.
// It reads the image's history, which an image's author could falsify; the
// names of other projects' images are hashes they can't know.
func checkTriggers(ctx context.Context, dockerfile string) error {
	imgs, err := config.FromImages(dockerfile)
	if err != nil {
		return err
	}
	for _, img := range imgs {
		if _, ok := triggerFree.Load(img); ok {
			continue // pinned by digest: its history can't change
		}
		out, err := podman.Run(ctx, "history", "--no-trunc", "--format", "{{.CreatedBy}}", img)
		if err != nil {
			return err
		}
		for _, l := range strings.Split(out, "\n") {
			if l = strings.ToLower(l); strings.Contains(l, "onbuild") && strings.Contains(l, "from=") {
				return fmt.Errorf("the image %s runs ONBUILD instructions that copy from other images; that isn't supported", img)
			}
		}
		triggerFree.Store(img, true)
	}
	return nil
}

var triggerFree sync.Map // images checkTriggers has passed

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
