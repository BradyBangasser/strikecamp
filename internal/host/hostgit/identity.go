package hostgit

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"strikecamp/internal/host/run"
)

// Setting is one key and value from the user's global git config.
type Setting struct{ Key, Value string }

// UserConfig reads the user's global git config (~/.gitconfig and
// ~/.config/git/config under home), without system config and without
// following include directives. It never runs in a repo.
func UserConfig(ctx context.Context, home string) ([]Setting, error) {
	out, _, err := run.Run(ctx, run.Spec{Name: "git", Args: []string{"-C", os.TempDir(), "config", "--global", "--no-includes", "--list", "-z"},
		Env: []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"),
			"GIT_CONFIG_NOSYSTEM=1", "LC_ALL=C", "GIT_TERMINAL_PROMPT=0"}})
	if err != nil {
		// No global config at all is not an error.
		if _, e1 := os.Stat(filepath.Join(home, ".gitconfig")); os.IsNotExist(e1) {
			if _, e2 := os.Stat(filepath.Join(home, ".config", "git", "config")); os.IsNotExist(e2) {
				return nil, nil
			}
		}
		return nil, err
	}
	var s []Setting
	for _, rec := range strings.Split(string(out), "\x00") {
		k, v, _ := strings.Cut(rec, "\n")
		if k != "" {
			s = append(s, Setting{strings.ToLower(k), v})
		}
	}
	return s, nil
}

// Identity is a commit author.
type Identity struct{ Name, Email string }

// IdentityFrom picks user.name and user.email (last one wins, as in git).
func IdentityFrom(s []Setting) Identity {
	var id Identity
	for _, kv := range s {
		switch kv.Key {
		case "user.name":
			id.Name = kv.Value
		case "user.email":
			id.Email = kv.Value
		}
	}
	return id
}

// Env is the GIT_AUTHOR/COMMITTER environment for id, or camp's own
// identity when id is incomplete.
func (id Identity) Env() []string {
	if id.Name == "" || id.Email == "" || strings.ContainsAny(id.Name+id.Email, "\x00\n<>") {
		id = Identity{"strikecamp", "strikecamp@localhost"}
	}
	return []string{"GIT_AUTHOR_NAME=" + id.Name, "GIT_AUTHOR_EMAIL=" + id.Email,
		"GIT_COMMITTER_NAME=" + id.Name, "GIT_COMMITTER_EMAIL=" + id.Email}
}
