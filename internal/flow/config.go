package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strikecamp/internal/host/project"
	"strings"

	"strikecamp/internal/config"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

// repoAt reads config files from one commit of the host bare repo, never
// from the work volume.
type repoAt struct {
	ctx context.Context
	g   hostgit.Repo
	rev string
}

func (r repoAt) ReadFile(p string) ([]byte, bool, error) { return r.g.ReadFile(r.ctx, r.rev, p) }

// approved returns the approved plan (the default plan if none yet).
func (s *session) approved() *config.Approved {
	if s.ap == nil {
		if a, err := s.p.LoadApproved(); err == nil && a != nil {
			s.ap = a
		} else {
			s.ap = &config.Approved{Plan: *config.Default(s.p.Image), Pins: map[string]string{s.p.Image: s.p.Image}}
		}
	}
	return s.ap
}

// configRev is the commit config comes from: the remote's default branch,
// or camp's initial commit for a new repo.
func (s *session) configRev(ctx context.Context) (string, error) {
	for _, ref := range []string{hostgit.RemoteRefs + "heads/" + s.p.Branch, hostgit.InitRefs + "heads/" + s.p.Branch} {
		if h, err := s.g.RevParse(ctx, ref); err != nil || h != "" {
			return h, err
		}
	}
	return "", errors.New("no commit to read the dev container config from")
}

// ErrNotApproved means the user declined a config change.
var ErrNotApproved = errors.New("dev container config not approved; nothing was started")

// approve reads the repo's dev container config from the host bare repo
// and compares it with the approved copy (rule 7). A changed config is
// shown as a diff and needs a yes; images are pinned by digest then.
func (s *session) approve(ctx context.Context, ui UI) error {
	pr := step(ui, "Reading the dev container config")
	rev, err := s.configRev(ctx)
	if err != nil {
		pr.Done(err)
		return err
	}
	s.rev = rev
	plan, err := config.Load(repoAt{ctx, s.g, rev}, s.p.Name, s.p.Image)
	if err != nil {
		pr.Done(err)
		return err
	}
	old, err := s.p.LoadApproved()
	if err != nil {
		pr.Done(err)
		return err
	}
	if old != nil && config.Equal(&old.Plan, plan) {
		pr.DoneWith("unchanged", nil)
		s.ap = old
		return run1(ui, "Checking pinned images", func() error { return s.pullPinned(ctx) })
	}
	// camp's own first commit (a template) was made on the host, so it
	// needs no review either.
	trivial := s.trivial(plan) || (s.p.InitCommit != "" && rev == s.p.InitCommit)
	if trivial {
		pr.Done(nil)
	} else {
		pr.DoneWith("changed; review it below", nil)
	}
	if !trivial {
		if ui == nil {
			return fmt.Errorf("the dev container config of %s changed; run camp open %s in a terminal to review it", s.p.Name, s.p.Name)
		}
		before := ""
		if old != nil {
			before = old.Plan.Render()
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Dev container config for %s (commit %s):\n\n", s.p.Name, rev[:12])
		b.WriteString(config.Diff(before, plan.Render()))
		var unpinned []string
		for _, img := range plan.Images() {
			if !config.Pinned(img) && (old == nil || old.Pins[img] == "") {
				unpinned = append(unpinned, img)
			}
		}
		if len(unpinned) > 0 {
			fmt.Fprintf(&b, "\nThese images will be pinned to their current digest (pulled if missing):\n  %s\n", strings.Join(unpinned, "\n  "))
		}
		if d, ok := ui.(interface{ ShowDiff(string) }); ok {
			d.ShowDiff(b.String())
		} else {
			ui.Say(sanitize.String(b.String()))
		}
		ok, err := ui.Confirm("Apply this dev container config?", false)
		if err != nil {
			return err
		}
		if !ok {
			return ErrNotApproved
		}
	}
	a := &config.Approved{Plan: *plan, Pins: map[string]string{}}
	for _, img := range plan.Images() {
		switch {
		case config.Pinned(img):
			a.Pins[img] = img
		case old != nil && old.Pins[img] != "":
			a.Pins[img] = old.Pins[img]
		default:
			pin, err := resolvePin(ctx, img)
			if err != nil {
				return err
			}
			a.Pins[img] = pin
		}
	}
	if err := s.p.SaveApproved(a); err != nil {
		return err
	}
	s.ap = a
	return run1(ui, "Checking pinned images", func() error { return s.pullPinned(ctx) })
}

// trivial: nothing but camp's own default image, so no prompt is needed.
func (s *session) trivial(plan *config.Plan) bool {
	cp := *plan
	cp.Source = ""
	return config.Equal(&cp, config.Default(s.p.Image))
}

// resolvePin pins ref to the digest of the local image, pulling it first if
// it isn't present.
func resolvePin(ctx context.Context, ref string) (string, error) {
	if ok, err := podman.Exists(ctx, podman.Image, ref); err != nil {
		return "", err
	} else if !ok {
		if _, err := podman.Run(ctx, "pull", "--quiet", ref); err != nil {
			return "", fmt.Errorf("pull %s: %w", ref, err)
		}
	}
	out, err := podman.Run(ctx, "image", "inspect", "--format", "{{json .RepoDigests}}", ref)
	if err != nil {
		return "", err
	}
	var digests []string
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &digests); err != nil {
		return "", err
	}
	name := ref
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		name = ref[:i]
	}
	for _, d := range digests {
		if strings.HasPrefix(d, name+"@") && validate.Image(d) == nil {
			return d, nil
		}
	}
	return "", fmt.Errorf("no digest for %s (digests: %v)", ref, digests)
}

// pullPinned makes sure every pinned image is present.
func (s *session) pullPinned(ctx context.Context) error {
	// camp's own image (staging, proxies, build anchors) comes first.
	pins := []string{project.DefaultImage}
	for _, pin := range s.approved().Pins {
		pins = append(pins, pin)
	}
	for _, pin := range pins {
		ok, err := podman.Exists(ctx, podman.Image, pin)
		if err != nil {
			return err
		}
		if !ok {
			if _, err := podman.Run(ctx, "pull", "--quiet", pin); err != nil {
				return fmt.Errorf("pull %s: %w", pin, err)
			}
		}
	}
	return nil
}
