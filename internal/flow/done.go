package flow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sandbox/checks"
	"strikecamp/internal/sanitize"
)

// DoneOptions lets the user explicitly accept specific losses. Nothing is
// discarded unless named here.
type DoneOptions struct {
	DiscardIgnored bool     // delete even if git-ignored files exist
	DiscardVolumes []string // data volumes the user accepts losing
	UI             UI       // optional: shows progress
}

// Refused is returned when any check fails or is unclear. Nothing has been
// deleted.
type Refused struct {
	Problems []string
}

func (e *Refused) Error() string {
	var b strings.Builder
	b.WriteString("kept the project; nothing was removed:\n")
	for _, p := range e.Problems {
		b.WriteString("  - " + sanitize.String(p) + "\n")
	}
	return b.String()
}

// Done verifies nothing in the project would be lost, then deletes its
// containers, volumes, network and all host state.
func Done(ctx context.Context, name string, o DoneOptions) error {
	s, err := load(name)
	if err != nil {
		return err
	}
	pr := step(o.UI, "Checking for unsaved work")
	problems, err := s.checkAll(ctx, o)
	if err != nil {
		pr.Done(err)
		return &Refused{Problems: []string{"check failed: " + err.Error()}}
	}
	if len(problems) > 0 {
		pr.Done(errors.New("refused"))
		return &Refused{Problems: problems.Messages()}
	}
	pr.DoneWith("nothing would be lost", nil)
	return run1(o.UI, "Deleting containers, volumes and the host repo", func() error { return s.teardown(ctx, false) })
}

// checkAll runs every done check. Volumes are inspected from fresh check
// containers (pinned project image, read-only, no network); every commit
// found in the volume or on staging must be reachable from the actual remote.
func (s *session) checkAll(ctx context.Context, o DoneOptions) (checks.Problems, error) {
	p, g := s.p, s.g
	// Stop the project's containers that write to its volume (the dev
	// container and the VS Code sidecar) so nothing changes while we look.
	if code := p.Sidecar("code").SidecarName(); podman.CheckOwned(ctx, podman.Container, code, p.Name) == nil {
		if _, err := podman.Run(ctx, "stop", "--time", "10", code); err != nil {
			return nil, err
		}
	}
	switch err := podman.CheckOwned(ctx, podman.Container, p.ShellName(), p.Name); {
	case err == nil:
		if _, err := podman.Run(ctx, "stop", "--time", "10", p.ShellName()); err != nil {
			return nil, err
		}
	case !errors.Is(err, podman.ErrNotFound):
		return nil, err
	}
	if p.IsClosed() {
		// Only host config exists, unless something is out of sync.
		if exists, err := podman.Exists(ctx, podman.Volume, p.WorkVolume()); err != nil || exists {
			return nil, errors.New("host bare repo missing but work volume exists")
		}
		return s.checkData(ctx, o)
	}

	var stagingRefs []checks.Ref
	if exists, err := podman.Exists(ctx, podman.Volume, p.StagingVolume()); err != nil {
		return nil, err
	} else if exists {
		if err := s.fetchStaging(ctx); err != nil {
			return nil, err
		}
		out, err := g.Local(ctx, "for-each-ref", "--format=%(objectname) %(refname)", hostgit.StagingRefs)
		if err != nil {
			return nil, err
		}
		if stagingRefs, err = checks.ParseRefs([]byte(out)); err != nil {
			return nil, err
		}
	}
	if err := s.fetchRemote(ctx); err != nil {
		return nil, err
	}

	var problems checks.Problems
	unpushed := func(hash, where string) {
		if !g.HasCommit(ctx, hash) {
			problems = append(problems, checks.Problem{Kind: checks.Unpushed, Msg: fmt.Sprintf("%s (%s) is not on staging or the remote", where, hash[:12])})
			return
		}
		ahead, err := g.NotOnRemote(ctx, hash)
		if err != nil {
			problems = append(problems, checks.Problem{Msg: fmt.Sprintf("%s (%s): could not compare with the remote: %v", where, hash[:12], err)})
		} else if ahead {
			problems = append(problems, checks.Problem{Kind: checks.Unpushed, Msg: fmt.Sprintf("%s has commits not on the remote (%s)", where, hash[:12])})
		}
	}
	for _, r := range stagingRefs {
		unpushed(r.Hash, "staging "+strings.TrimPrefix(r.Name, hostgit.StagingRefs))
	}

	if exists, err := podman.Exists(ctx, podman.Volume, p.WorkVolume()); err != nil {
		return nil, err
	} else if exists {
		out, err := podman.Run(ctx, checkArgs(p, map[string]string{p.WorkVolume(): "/work"}, checks.Script)...)
		if err != nil {
			return nil, fmt.Errorf("check container: %w", err)
		}
		secs, err := checks.ParseSections([]byte(out))
		if err != nil {
			return nil, err
		}
		rep, err := checks.Evaluate(secs, o.DiscardIgnored)
		if err != nil {
			return nil, err
		}
		problems = append(problems, rep.Problems...)
		for _, r := range rep.Refs {
			unpushed(r.Hash, "volume "+r.Name)
		}
	}

	dp, err := s.checkData(ctx, o)
	if err != nil {
		return nil, err
	}
	return append(problems, dp...), nil
}

// dataVolumes are the project's volumes other than work and staging
// (databases and other service state).
func (s *session) dataVolumes(ctx context.Context) ([]string, error) {
	vols, err := podman.ListOwned(ctx, podman.Volume, s.p.Name)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(vols, func(v string) bool {
		return v == s.p.WorkVolume() || v == s.p.StagingVolume()
	}), nil
}

func (s *session) checkData(ctx context.Context, o DoneOptions) (checks.Problems, error) {
	vols, err := s.dataVolumes(ctx)
	if err != nil || len(vols) == 0 {
		return nil, err
	}
	mounts := map[string]string{}
	for _, v := range vols {
		mounts[v] = "/data/" + v
	}
	out, err := podman.Run(ctx, checkArgs(s.p, mounts, checks.DataScript)...)
	if err != nil {
		return nil, fmt.Errorf("data volume check: %w", err)
	}
	var problems checks.Problems
	for _, v := range strings.Fields(out) {
		if !slices.Contains(vols, v) {
			return nil, errors.New("data check reported an unknown volume")
		}
		if !slices.Contains(o.DiscardVolumes, v) {
			problems = append(problems, checks.Problem{Kind: checks.Data, Volume: v,
				Msg: fmt.Sprintf("data volume %s is not empty (export it, or pass --discard-volume %s)", v, v)})
		}
	}
	return problems, nil
}

// teardown removes only resources labeled for this project, then the host
// bare repo. With keepConfig the approved host config (a few KB) stays so
// the project can be reopened; otherwise the whole host state folder goes.
func (s *session) teardown(ctx context.Context, keepConfig bool) error {
	s.stagingURL = ""
	for _, kind := range podman.Kinds {
		if kind == podman.Image && keepConfig {
			// Built dev images stay until camp done, so reopening a
			// closed project doesn't rebuild its toolchain.
			continue
		}
		names, err := podman.ListOwned(ctx, kind, s.p.Name)
		if err != nil {
			return err
		}
		if kind == podman.Image {
			// The unnamed layers of camp run's build cache: dropLayers.
			names = slices.DeleteFunc(names, func(n string) bool { return !strings.Contains(n, "/") })
		}
		// A tools image is built on the package layer, which is built on
		// the project's dev image: delete from the top down.
		slices.SortStableFunc(names, func(a, b string) int {
			return boolCmp(strings.HasPrefix(b, kitRepo), strings.HasPrefix(a, kitRepo))
		})
		for _, n := range names {
			if kind == podman.Image {
				removePersonalOn(ctx, n)
			}
			if err := podman.Remove(ctx, kind, n, s.p.Name); err != nil {
				return err
			}
		}
	}
	if keepConfig {
		return s.p.RemoveBare()
	}
	s.dropLayers(ctx)
	if err := podman.RemoveDir(ctx, s.p.CacheDir()); err != nil {
		return err
	}
	return s.p.RemoveAll()
}

// dropLayers deletes the project's unnamed image layers, from the top down.
func (s *session) dropLayers(ctx context.Context) {
	for range 50 {
		names, err := podman.ListOwned(ctx, podman.Image, s.p.Name)
		if err != nil {
			return
		}
		removed := false
		for _, n := range names {
			if !strings.Contains(n, "/") && podman.Remove(ctx, podman.Image, n, s.p.Name) == nil {
				removed = true
			}
		}
		if !removed {
			return
		}
	}
}

// stopAll stops this project's containers (keeping all data) so a kept
// project uses no CPU.
func (s *session) stopAll(ctx context.Context) {
	s.stagingURL = ""
	names, err := podman.ListOwned(ctx, podman.Container, s.p.Name)
	if err != nil {
		return
	}
	for _, n := range names {
		podman.Run(ctx, "stop", "--time", "10", n)
	}
}

func boolCmp(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	}
	return -1
}
