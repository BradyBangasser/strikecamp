package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
)

// suggestKits looks at the files at the root of the commit being opened
// (in the host bare repo, never the volume) and, for each language it
// finds, offers its setup: tools in the container, extensions in VS Code
// and its registry on the allowlist. A no is remembered.
func (s *session) suggestKits(ctx context.Context, ui UI) error {
	if ui == nil || s.rev == "" || !podman.Supported("build") {
		return nil
	}
	out, err := s.g.Local(ctx, "ls-tree", "--name-only", s.rev)
	if err != nil {
		return nil
	}
	root := strings.Split(strings.TrimSpace(out), "\n")
	allow := s.allowlist()
	for _, pr := range project.Presets {
		marker := ""
		for _, m := range pr.Markers {
			if slices.Contains(root, m) {
				marker = m
				break
			}
		}
		if marker == "" || slices.Contains(s.p.DeclinedPresets, pr.Key) {
			continue
		}
		missing := pr.MissingDomains(allow)
		kit, hasKit := project.FindKit(pr.Key)
		wantKit := hasKit && !slices.Contains(s.p.Kits, pr.Key)
		if len(missing) == 0 && !wantKit {
			continue
		}
		var parts []string
		if wantKit {
			parts = append(parts, "in the container: "+kit.Label)
			if vscodeWanted() {
				parts = append(parts, "in VS Code: "+strings.Join(kit.Extensions, ", "))
			}
		}
		if len(missing) > 0 {
			parts = append(parts, "allowed: "+strings.Join(missing, ", "))
		}
		for _, l := range parts {
			info(ui, l)
		}
		lang, _, _ := strings.Cut(pr.Label, ":")
		ok, err := ui.Confirm(fmt.Sprintf("This repo has %s. Set up %s?", marker, lang), true)
		if err != nil {
			return err
		}
		if !ok {
			s.p.DeclinedPresets = append(s.p.DeclinedPresets, pr.Key)
			info(ui, fmt.Sprintf("not asking again; set it up later with camp tools %s %s", s.p.Name, pr.Key))
			if err := s.p.Save(); err != nil {
				return err
			}
			continue
		}
		if wantKit {
			s.p.Kits = append(s.p.Kits, pr.Key)
		}
		if err := s.p.SetAllowlist(append(slices.Clone(s.p.Allowlist), missing...)); err != nil {
			return err
		}
		allow = s.allowlist()
	}
	return nil
}

// kitSpecs are the package specs of the project's languages.
func kitSpecs(keys []string) []string {
	var specs []string
	for _, k := range keys {
		if kit, ok := project.FindKit(k); ok {
			for _, p := range kit.Packages {
				if !slices.Contains(specs, p) {
					specs = append(specs, p)
				}
			}
		}
	}
	slices.Sort(specs)
	return specs
}

// toolSpecs are the package specs of the project's own tools: its
// languages and, in a sandbox, the packages it was made with.
func (s *session) toolSpecs() []string {
	specs := append(kitSpecs(s.p.Kits), s.p.Packages...)
	slices.Sort(specs)
	return slices.Compact(specs)
}

// codeExtensions are what VS Code installs: the repo's own list
// (customizations.vscode.extensions, approved with its config) and the
// project's languages'.
func (s *session) codeExtensions() []string {
	var out []string
	if ap := s.approved(); ap != nil {
		out = append(out, ap.Plan.Extensions...)
	}
	for _, k := range s.p.Kits {
		if kit, ok := project.FindKit(k); ok {
			for _, e := range kit.Extensions {
				if !slices.Contains(out, e) {
					out = append(out, e)
				}
			}
		}
	}
	return out
}

const kitRepo = "localhost/camp-kit-"

// kitImage is from plus the project's language tools: an image of the
// project's own (kept through close, deleted by done), built through the
// package build proxy, which reaches only the distro's mirrors.
func (s *session) kitImage(ctx context.Context, from string, detail func(string)) (string, []string, bool, error) {
	specs := s.toolSpecs()
	if len(specs) == 0 {
		return from, nil, false, nil
	}
	user, err := podman.Run(ctx, "image", "inspect", "--format", "{{.Config.User}}", from)
	if err != nil {
		return from, nil, false, err
	}
	user = strings.TrimSpace(user)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00%s\x00%s", recipeVersion, from, user, strings.Join(specs, "\x00"))
	tag := kitRepo + s.p.Name + ":" + hex.EncodeToString(h.Sum(nil))[:16]
	built := false
	switch err := podman.CheckOwned(ctx, podman.Image, tag, s.p.Name); {
	case errors.Is(err, podman.ErrNotFound):
		if detail != nil {
			detail("building")
		}
		run, _ := json.Marshal(append([]string{"sh", "-c", installScript, "sh"}, specs...))
		b := &builder{ps: &session{p: &project.Project{Name: personalOwner}}}
		defer b.close(ctx)
		st := stage{name: "language tools", body: "RUN " + string(run) + "\n", key: strings.Join(specs, "\x00"),
			allow: mirrorHosts, owner: s.p.Name}
		if err := b.build(ctx, from, user, tag, "", st, specs); err != nil {
			return from, nil, false, err
		}
		built = true
		s.removeOldKits(ctx, tag)
	case err != nil:
		return from, nil, false, err
	}
	// Only this stage's misses: the layer below reports its own.
	had, _ := podman.Run(ctx, "image", "inspect", "--format", `{{index .Labels "strikecamp.missing"}}`, from)
	now, _ := podman.Run(ctx, "image", "inspect", "--format", `{{index .Labels "strikecamp.missing"}}`, tag)
	var missing []string
	for _, m := range strings.Fields(now) {
		if !slices.Contains(strings.Fields(had), m) {
			missing = append(missing, m)
		}
	}
	return tag, missing, built, nil
}

// removeOldKits deletes the project's other tools images (an earlier set
// of languages, or ones built on an older layer).
func (s *session) removeOldKits(ctx context.Context, keep string) {
	names, err := podman.ListOwned(ctx, podman.Image, s.p.Name)
	if err != nil {
		return
	}
	for _, n := range names {
		if n != keep && strings.HasPrefix(n, kitRepo+s.p.Name+":") {
			podman.Remove(ctx, podman.Image, n, s.p.Name)
		}
	}
}

// addKits is the open step for the project's languages. Like your
// packages, they never block opening.
func (s *session) addKits(ctx context.Context, ui UI, from string) string {
	if len(s.toolSpecs()) == 0 || !podman.Supported("build") {
		return from
	}
	pr := step(ui, "Adding tools")
	img, missing, built, err := s.kitImage(ctx, from, pr.Detail)
	if err != nil {
		pr.Done(err)
		review.WarnOn(ui, "the tools weren't added; opening without them: "+err.Error())
		return from
	}
	note := strings.Join(slices.Concat(s.p.Kits, s.p.Packages), ", ")
	if built {
		note += " (built)"
	}
	pr.DoneWith(note, nil)
	if len(missing) > 0 {
		review.WarnOn(ui, "not available from this image's distro, so not installed: "+strings.Join(missing, ", "))
	}
	return img
}
