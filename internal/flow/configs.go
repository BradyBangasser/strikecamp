package flow

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strings"

	"strikecamp/internal/host/dotfiles"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/review"
)

// ConfigDir is camp's own config folder (the dotfiles list lives here):
// $STRIKECAMP_CONFIG_HOME, else ~/.config/strikecamp.
func ConfigDir() (string, error) { return project.ConfigDir() }

// dotfilesHome is where configs are copied from: your home, or
// $STRIKECAMP_DOTFILES_HOME (tests point it at a fake home).
func dotfilesHome() (string, error) { return project.UserHome() }

// loginReadsBashrc: camp's shell is a login shell, which reads only the
// first of ~/.bash_profile, ~/.bash_login and ~/.profile. Images without
// any (Arch's root) would never read the copied .bashrc.
const loginReadsBashrc = `{ [ ! -f "$HOME/.bashrc" ] || [ -e "$HOME/.bash_profile" ] || [ -e "$HOME/.bash_login" ] || [ -e "$HOME/.profile" ] || ` +
	`echo '[ -f ~/.bashrc ] && . ~/.bashrc  # added by camp' > "$HOME/.bash_profile"; }`

// configsMarker is created in the container's home once configs are in,
// so a kept container isn't overwritten on the next open.
const configsMarker = ".cache/strikecamp-configs"

// copyConfigs copies the listed host configs into the shell container's
// home, once per container. Problems are reported, never fatal.
func (s *session) copyConfigs(ctx context.Context, ui UI) {
	marker := `"$HOME"/` + configsMarker
	check := append([]string{"exec"}, s.execUser()...)
	check = append(check, s.p.ShellName(), "sh", "-c", "test -e "+marker)
	if _, err := podman.Run(ctx, check...); err == nil {
		return // already there
	}
	cfg, err := ConfigDir()
	if err != nil {
		return
	}
	listPath := dotfiles.ListPath(cfg)
	list, err := dotfiles.ReadList(listPath)
	if err != nil {
		review.WarnOn(ui, "configs not copied: "+err.Error())
		return
	}
	pr := step(ui, "Copying your configs")
	home, err := dotfilesHome()
	if err != nil {
		pr.Done(err)
		return
	}
	have := s.programs(ctx, dotfiles.Tools())
	extra := map[string][]byte{}
	if settings, err := hostgit.UserConfig(ctx, home); err == nil {
		extra[dotfiles.GitConfigName], _ = dotfiles.GitConfig(settings)
	}
	b, err := dotfiles.Collect(home, list, dotfiles.Options{
		Overlay: dotfiles.OverlayPath(cfg),
		Have:    func(t string) bool { return have[t] },
		Extra:   extra,
	})
	if err != nil {
		pr.Done(err)
		return
	}
	if len(b.Files) > 0 {
		args := append([]string{"exec", "-i"}, s.execUser()...)
		args = append(args, s.p.ShellName(), "sh", "-c",
			`mkdir -p "$HOME" && tar -xof - -C "$HOME" && mkdir -p "$HOME/.cache" && `+loginReadsBashrc+` && { `+nvimLink+`; } && : > `+marker)
		if _, err := podman.RunInput(ctx, b.Tar(), args...); err != nil {
			pr.Done(err)
			review.WarnOn(ui, "configs not copied (does the image have tar?)")
			return
		}
	}
	pr.DoneWith(summarize(b), nil)
	for _, sk := range b.Skipped {
		review.WarnOn(ui, fmt.Sprintf("skipped ~/%s: %s", sk.Path, sk.Reason))
	}
	if len(b.Overridden) > 0 {
		info(ui, "container-only versions: "+strings.Join(b.Overridden, ", "))
	}
	if len(b.Missing) > 0 {
		var parts []string
		for _, t := range sortedKeys(b.Missing) {
			parts = append(parts, t+" ("+strings.Join(b.Missing[t], ", ")+")")
		}
		info(ui, "not in the dev image, so their configs weren't copied: "+strings.Join(parts, "; "))
	}
	warned := s.startupWarnings(ctx, ui, b.Startup)
	if len(b.Skipped) > 0 || warned {
		info(ui, "what's copied: "+tilde(listPath)+"; container-only versions: "+tilde(dotfiles.OverlayPath(cfg))+"/")
	}
}

// startupWarnings warns about programs the copied shell files run at
// startup that the image doesn't have. It reports whether it warned.
func (s *session) startupWarnings(ctx context.Context, ui UI, uses []dotfiles.Use) bool {
	if len(uses) == 0 {
		return false
	}
	var names []string
	for _, u := range uses {
		names = append(names, u.Cmd)
	}
	have := s.programs(ctx, names)
	missing := map[string][]dotfiles.Use{} // file -> uses
	var files []string
	for _, u := range uses {
		if have[u.Cmd] {
			continue
		}
		if missing[u.File] == nil {
			files = append(files, u.File)
		}
		missing[u.File] = append(missing[u.File], u)
	}
	for _, f := range files {
		var lines []string
		exec := false
		for _, u := range missing[f] {
			lines = append(lines, fmt.Sprintf("line %d %s", u.Line, u.Cmd))
			exec = exec || u.Exec
		}
		msg := fmt.Sprintf("~/%s runs programs the dev image doesn't have (%s)", f, strings.Join(lines, ", "))
		if exec && f == ".bashrc" {
			msg += `; camp keeps the shell open past the failed exec. To skip it in containers: [ -z "$STRIKECAMP" ] && exec …`
		} else {
			msg += "; expect errors when the shell starts"
		}
		review.WarnOn(ui, msg)
	}
	return len(files) > 0
}

// programs reports which of names the shell container has on its PATH.
// The answer comes from the container, so it only decides which configs
// to copy and what to warn about.
func (s *session) programs(ctx context.Context, names []string) map[string]bool {
	asked := map[string]bool{}
	var uniq []string
	for _, n := range names {
		if !asked[n] {
			asked[n] = true
			uniq = append(uniq, n)
		}
	}
	args := append([]string{"exec"}, s.execUser()...)
	args = append(args, s.p.ShellName(), "sh", "-c",
		`for c do command -v "$c" >/dev/null 2>&1 && echo "$c"; done; true`, "sh")
	out, err := podman.Run(ctx, append(args, uniq...)...)
	have := map[string]bool{}
	if err != nil {
		for _, n := range uniq { // can't tell: copy everything, warn about nothing
			have[n] = true
		}
		return have
	}
	for _, l := range strings.Split(out, "\n") {
		if l = strings.TrimSpace(l); asked[l] {
			have[l] = true
		}
	}
	return have
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func summarize(b *dotfiles.Bundle) string {
	if len(b.Files) == 0 {
		return "nothing to copy"
	}
	tops := map[string]bool{}
	var names []string
	for _, f := range b.Files {
		top := f
		for _, pre := range []string{".config/", ".claude/"} {
			if strings.HasPrefix(f, pre) {
				rest := strings.TrimPrefix(f, pre)
				if i := strings.IndexByte(rest, '/'); i > 0 {
					rest = rest[:i]
				}
				top = pre + rest
			}
		}
		if !tops[top] {
			tops[top] = true
			names = append(names, top)
		}
	}
	if len(names) > 4 {
		names = append(names[:4], fmt.Sprintf("+%d more", len(names)-4))
	}
	return fmt.Sprintf("%d %s: %s", len(b.Files), plural(len(b.Files), "file", "files"), strings.Join(names, ", "))
}

func tilde(p string) string {
	if h, err := os.UserHomeDir(); err == nil && strings.HasPrefix(p, h+"/") {
		return "~/" + strings.TrimPrefix(p, h+"/")
	}
	return p
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// step starts a progress step on ui (a no-op for UIs without steps).
func step(ui UI, title string) review.Progress {
	if ui == nil {
		return review.StartStep(nil, title)
	}
	return review.StartStep(ui, title)
}

// info shows a dim note if ui supports it.
func info(ui UI, msg string) {
	if ui == nil {
		return
	}
	if i, ok := ui.(interface{ Info(string) }); ok {
		i.Info(msg)
		return
	}
	ui.Say(msg)
}
