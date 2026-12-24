package flow

import (
	"context"
	"regexp"
	"slices"
	"sort"
	"strings"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/validate"
)

// maxNewExtensions caps what one leave can offer; the list comes from the
// container, which is hostile.
const maxNewExtensions = 50

// extDirRE matches the sidecar's extension folders: publisher.name-1.2.3,
// optionally followed by a platform ("-linux-x64").
var extDirRE = regexp.MustCompile(`^([a-z0-9][a-z0-9-]*\.[a-z0-9][a-z0-9-]*?)-\d+\.\d+\.\d+(-[a-z0-9._-]+)?$`)

// parseExtensionDirs turns a listing of the sidecar's extensions folder
// into valid extension IDs, sorted, without those in have. Anything that
// isn't a plain folder name of that shape is dropped: the listing comes
// from the container.
func parseExtensionDirs(listing string, have []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(listing, "\n") {
		m := extDirRE.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil || validate.ExtensionID(m[1]) != nil || seen[m[1]] || slices.Contains(have, m[1]) {
			continue
		}
		seen[m[1]] = true
		out = append(out, m[1])
	}
	sort.Strings(out)
	if len(out) > maxNewExtensions {
		out = out[:maxNewExtensions]
	}
	return out
}

// offerExtensions asks, at the host terminal, whether to keep the
// extensions you installed in VS Code's window: only their IDs are saved
// (the next sidecar installs them through its proxy); nothing is copied
// out of the container.
func (s *session) offerExtensions(ctx context.Context, ui UI) {
	sc := s.p.Sidecar(project.SidecarCode).SidecarName()
	if podman.CheckOwned(ctx, podman.Container, sc, s.p.Name) != nil {
		return
	}
	if ok, _ := podman.Running(ctx, sc); !ok {
		return
	}
	out, err := podman.Run(ctx, "exec", sc, "ls", "-1", vscodeHome+"/.vscode-server-web/extensions")
	if err != nil {
		return
	}
	// Ones the project already installs (kits, repo config) aren't new.
	have := slices.Clone(s.codeExtensions())
	fresh := parseExtensionDirs(out, have)
	if len(fresh) == 0 {
		return
	}
	review.WarnOn(ui, "VS Code extensions you installed in the window: "+strings.Join(fresh, ", "))
	ok, err := ui.Confirm("Install them again in "+s.p.Name+" next time? (only the IDs are kept)", true)
	if err != nil || !ok {
		return
	}
	s.p.Extensions = append(s.p.Extensions, fresh...)
	if err := s.p.Save(); err != nil {
		review.WarnOn(ui, "couldn't save the extension list: "+err.Error())
	}
}
