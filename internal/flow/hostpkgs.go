package flow

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"strikecamp/internal/host/project"
	"strikecamp/internal/host/run"
)

// officialRepos are the Fedora repos the package layer can reach.
var officialRepos = map[string]bool{"fedora": true, "updates": true, "updates-testing": true}

var nevraRE = regexp.MustCompile(`^(.+)-[^-]+-[^-]+$`)

// parseHistory picks, from `dnf history info` output, the packages you
// asked for by name in `dnf install` commands, from official repos.
// Kernels and dependencies are left out.
func parseHistory(text string) []string {
	var out []string
	install := false
	for _, l := range strings.Split(text, "\n") {
		if d, ok := strings.CutPrefix(l, "Description"); ok {
			_, cmd, _ := strings.Cut(d, ":")
			install = isInstallCommand(cmd)
			continue
		}
		f := strings.Fields(l)
		if !install || len(f) != 4 || f[0] != "Install" || f[2] != "User" || !officialRepos[f[3]] {
			continue
		}
		m := nevraRE.FindStringSubmatch(f[1])
		if m == nil || strings.HasPrefix(m[1], "kernel") || !project.ValidPackage(m[1]) {
			continue
		}
		if !slices.Contains(out, m[1]) {
			out = append(out, m[1])
		}
	}
	slices.Sort(out)
	return out
}

// isInstallCommand: "dnf install x", "sudo dnf -y install x" and the like.
func isInstallCommand(cmd string) bool {
	f := strings.Fields(cmd)
	for i, w := range f {
		base := w[strings.LastIndex(w, "/")+1:]
		if base != "dnf" && base != "dnf5" && base != "yum" {
			continue
		}
		for _, a := range f[i+1:] {
			if strings.HasPrefix(a, "-") {
				continue
			}
			return a == "install"
		}
	}
	return false
}

// HostPackages lists packages you installed on this Fedora host with dnf
// install (official repos only, no desktop apps), still installed.
func HostPackages(ctx context.Context) ([]string, error) {
	if _, err := exec.LookPath("dnf"); err != nil {
		return nil, errors.New("only Fedora hosts (dnf) are supported for now")
	}
	list, _, err := run.Run(ctx, run.Spec{Name: "dnf", Args: []string{"history", "list"}, Timeout: time.Minute})
	if err != nil {
		return nil, fmt.Errorf("dnf history list: %w", err)
	}
	last := ""
	for _, l := range strings.Split(string(list), "\n") {
		if f := strings.Fields(l); len(f) > 0 && regexp.MustCompile(`^[0-9]+$`).MatchString(f[0]) {
			last = f[0]
			break
		}
	}
	if last == "" {
		return nil, nil
	}
	hist, _, err := run.Run(ctx, run.Spec{Name: "dnf", Args: []string{"history", "info", "1.." + last}, Timeout: 2 * time.Minute})
	if err != nil {
		return nil, fmt.Errorf("dnf history info: %w", err)
	}
	names := parseHistory(string(hist))
	if len(names) == 0 {
		return nil, nil
	}
	// Still installed, and not a desktop app.
	files, _, _ := run.Run(ctx, run.Spec{Name: "rpm", Args: append([]string{"-q", "--qf", "[%{=NAME}\t%{FILENAMES}\n]"}, names...), Timeout: time.Minute})
	have, gui := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(string(files), "\n") {
		n, f, ok := strings.Cut(l, "\t")
		if !ok {
			continue
		}
		have[n] = true
		if strings.HasPrefix(f, "/usr/share/applications/") && strings.HasSuffix(f, ".desktop") {
			// A desktop entry for a terminal program (htop) isn't a GUI app.
			if b, err := os.ReadFile(f); err != nil || !strings.Contains(string(b), "\nTerminal=true") {
				gui[n] = true
			}
		}
	}
	return slices.DeleteFunc(names, func(n string) bool { return !have[n] || gui[n] }), nil
}

// ImportHostPackages adds HostPackages to the package list (as dnf: entries,
// so other OSes skip them) and returns the names it added.
func ImportHostPackages(ctx context.Context) ([]string, string, error) {
	cfg, err := ConfigDir()
	if err != nil {
		return nil, "", err
	}
	path := PackagesPath(cfg)
	cur, err := readPackages(path)
	if err != nil {
		return nil, path, err
	}
	names, err := HostPackages(ctx)
	if err != nil {
		return nil, path, err
	}
	var add []string
	for _, n := range names {
		if !slices.Contains(cur, n) && !slices.Contains(cur, "dnf:"+n) {
			add = append(add, n)
		}
	}
	if len(add) == 0 {
		return nil, path, nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n# Imported from this host's dnf install history on %s (Fedora images only).\n", time.Now().Format("2006-01-02"))
	for _, n := range add {
		b.WriteString("dnf:" + n + "\n")
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, path, err
	}
	defer f.Close()
	_, err = f.WriteString(b.String())
	return add, path, err
}
