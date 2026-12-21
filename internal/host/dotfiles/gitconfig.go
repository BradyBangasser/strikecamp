package dotfiles

import (
	"sort"
	"strings"

	"strikecamp/internal/host/hostgit"
)

// gitKeys are the global git settings copied into containers: identity and
// harmless preferences. Credential helpers, url rewrites, signing keys,
// includes, hooks, ssh commands and http settings never are.
var gitKeys = map[string]bool{
	"user.name": true, "user.email": true, "core.editor": true, "core.pager": true,
	"core.autocrlf": true, "core.whitespace": true, "init.defaultbranch": true,
	"pull.rebase": true, "pull.ff": true, "push.default": true, "push.autosetupremote": true,
	"fetch.prune": true, "merge.conflictstyle": true, "rebase.autosquash": true,
	"rebase.autostash": true, "rerere.enabled": true, "diff.algorithm": true,
	"diff.colormoved": true, "branch.sort": true, "tag.sort": true, "column.ui": true,
	"help.autocorrect": true, "commit.verbose": true,
}

var gitPrefixes = []string{"color.", "alias."}

// GitConfigName is where the filtered git config goes in the container.
const GitConfigName = ".gitconfig"

// GitConfig renders the allowed subset of the user's global git settings
// as a .gitconfig, and lists the keys it left out.
func GitConfig(settings []hostgit.Setting) (data []byte, left []string) {
	type entry struct{ sec, sub, name, val string }
	var es []entry
	for _, s := range settings {
		ok := gitKeys[s.Key]
		for _, p := range gitPrefixes {
			ok = ok || strings.HasPrefix(s.Key, p)
		}
		first, last := strings.Index(s.Key, "."), strings.LastIndex(s.Key, ".")
		if !ok || first <= 0 || last == len(s.Key)-1 || strings.ContainsAny(s.Value, "\x00\n") || FindSecret([]byte(s.Value)) != "" {
			if !slicesContains(left, s.Key) {
				left = append(left, s.Key)
			}
			continue
		}
		e := entry{sec: s.Key[:first], name: s.Key[last+1:]}
		if last > first {
			e.sub = s.Key[first+1 : last]
		}
		e.val = s.Value
		es = append(es, e)
	}
	if len(es) == 0 {
		return nil, left
	}
	q := func(v string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\t", `\t`).Replace(v) + `"`
	}
	var b strings.Builder
	b.WriteString("# Copied by camp from your global git config (identity and preferences only).\n")
	cur := "\x00"
	sort.SliceStable(es, func(i, j int) bool { return es[i].sec+"\x00"+es[i].sub < es[j].sec+"\x00"+es[j].sub })
	for _, e := range es {
		head := "[" + e.sec + "]"
		if e.sub != "" {
			head = "[" + e.sec + " " + q(e.sub) + "]"
		}
		if head != cur {
			b.WriteString(head + "\n")
			cur = head
		}
		b.WriteString("\t" + e.name + " = " + q(e.val) + "\n")
	}
	sort.Strings(left)
	return []byte(b.String()), left
}

func slicesContains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
