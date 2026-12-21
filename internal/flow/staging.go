package flow

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/sandbox/staging"
)

// ensureStaging creates (if needed) and starts the staging server and
// returns its host URL, which is always on 127.0.0.1.
func (s *session) ensureStaging(ctx context.Context) (string, error) {
	if s.stagingURL != "" {
		return s.stagingURL, nil
	}
	p := s.p
	tok, err := p.Token()
	if err != nil {
		return "", err
	}
	if err := podman.EnsureInternalNetwork(ctx, p.NetworkName(), p.Name); err != nil {
		return "", err
	}
	if err := podman.EnsureVolume(ctx, p.StagingVolume(), p.Name, podman.RoleStaging); err != nil {
		return "", err
	}
	err = podman.CheckOwned(ctx, podman.Container, p.StagingName(), p.Name)
	if errors.Is(err, podman.ErrNotFound) {
		_, err = podman.Run(ctx, stagingArgs(p, tok)...)
	}
	if err != nil {
		return "", err
	}
	if err := podman.Verify(ctx, p.StagingName(), project.DefaultImage,
		map[string]string{staging.Root: p.StagingVolume()}, stagingEnv(p, tok)); err != nil {
		return "", err
	}
	running, err := podman.Running(ctx, p.StagingName())
	if err != nil {
		return "", err
	}
	if !running {
		bin, err := staticBinary()
		if err != nil {
			return "", err
		}
		if _, err := podman.Run(ctx, "cp", bin, p.StagingName()+":"+staging.BinPath); err != nil {
			return "", err
		}
		if err := startPorts(ctx, p, p.StagingName(), func() error {
			if _, err := podman.Run(ctx, stagingArgs(p, tok)...); err != nil {
				return err
			}
			_, err := podman.Run(ctx, "cp", bin, p.StagingName()+":"+staging.BinPath)
			return err
		}); err != nil {
			return "", err
		}
	}
	out, err := podman.Run(ctx, "port", p.StagingName(), staging.Port+"/tcp")
	if err != nil {
		return "", err
	}
	host, port, err := net.SplitHostPort(strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]))
	if err != nil || host != "127.0.0.1" {
		return "", fmt.Errorf("staging port is not bound to 127.0.0.1: %q", out)
	}
	url := "http://127.0.0.1:" + port + "/repo.git"
	deadline := time.Now().Add(20 * time.Second)
	for {
		_, err := s.g.Staging(ctx, tok, "ls-remote", url)
		if err == nil {
			s.stagingURL = url
			return url, nil
		}
		if time.Now().After(deadline) {
			logs, _ := podman.Run(ctx, "logs", "--tail", "20", p.StagingName())
			return "", fmt.Errorf("staging server did not become ready: %v\n%s", err, logs)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

// fetchStaging starts staging if needed and copies its refs to the host.
func (s *session) fetchStaging(ctx context.Context) error {
	url, err := s.ensureStaging(ctx)
	if err != nil {
		return err
	}
	tok, err := s.p.Token()
	if err != nil {
		return err
	}
	if err := s.g.FetchStaging(ctx, url, tok); err != nil {
		return fmt.Errorf("fetch from staging: %w", err)
	}
	return nil
}

func (s *session) fetchRemote(ctx context.Context) error {
	if err := s.g.FetchRemote(ctx, s.p.Remote); err != nil {
		return fmt.Errorf("fetch %s: %w", s.p.Remote, err)
	}
	return nil
}

// seedStaging pushes the remote's branches and tags (or the initial commit)
// from the host bare repo into an empty staging repo.
func (s *session) seedStaging(ctx context.Context) error {
	url, err := s.ensureStaging(ctx)
	if err != nil {
		return err
	}
	tok, err := s.p.Token()
	if err != nil {
		return err
	}
	refs, err := s.g.Staging(ctx, tok, "ls-remote", url)
	if err != nil || strings.TrimSpace(refs) != "" {
		return err
	}
	if !s.fetched {
		if err := s.fetchRemote(ctx); err != nil {
			return err
		}
	}
	var specs []string
	for ns, dst := range map[string]string{
		hostgit.RemoteRefs + "heads/": "refs/heads/",
		hostgit.RemoteRefs + "tags/":  "refs/tags/",
		hostgit.InitRefs + "heads/":   "refs/heads/",
	} {
		out, err := s.g.Local(ctx, "for-each-ref", "--format=%(refname)", ns)
		if err != nil {
			return err
		}
		if strings.TrimSpace(out) != "" {
			specs = append(specs, ns+"*:"+dst+"*")
		}
	}
	if len(specs) == 0 {
		return errors.New("nothing to seed staging with: remote is empty and there is no initial commit")
	}
	_, err = s.g.Staging(ctx, tok, append([]string{"push", "--quiet", url}, specs...)...)
	return err
}
