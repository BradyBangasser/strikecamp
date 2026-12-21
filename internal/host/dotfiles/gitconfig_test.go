package dotfiles

import (
	"strings"
	"testing"

	"strikecamp/internal/host/hostgit"
)

func TestGitConfigFiltered(t *testing.T) {
	in := []hostgit.Setting{
		{Key: "user.name", Value: "Fake \"Q\" User"}, {Key: "user.email", Value: "fake@example.com"},
		{Key: "core.editor", Value: "nvim"}, {Key: "alias.lg", Value: "log --oneline"}, {Key: "color.diff.meta", Value: "yellow"},
		{Key: "credential.helper", Value: "store"}, {Key: "url.https://ghp_abcdefghijklmnopqrstuvwxyz0123456789@github.com/.insteadof", Value: "https://github.com/"},
		{Key: "user.signingkey", Value: "ABC"}, {Key: "core.sshcommand", Value: "ssh -i ~/.ssh/key"}, {Key: "include.path", Value: "~/.gitconfig.local"},
		{Key: "core.hookspath", Value: "/x"}, {Key: "alias.leak", Value: "!echo ghp_abcdefghijklmnopqrstuvwxyz0123456789"}, {Key: "http.extraheader", Value: "Authorization: x"},
	}
	data, left := GitConfig(in)
	out := string(data)
	for _, want := range []string{"[user]\n\tname = \"Fake \\\"Q\\\" User\"\n\temail = \"fake@example.com\"", "[alias]\n\tlg = \"log --oneline\"",
		"[color \"diff\"]\n\tmeta = \"yellow\"", "[core]\n\teditor = \"nvim\""} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, bad := range []string{"store", "ghp_", "signingkey", "ssh", "include", "hookspath", "Authorization"} {
		if strings.Contains(out, bad) {
			t.Errorf("%s copied:\n%s", bad, out)
		}
	}
	if len(left) != 8 {
		t.Errorf("left out %v", left)
	}
	if hostgit.IdentityFrom(in).Name != "Fake \"Q\" User" {
		t.Error("identity")
	}
	if env := strings.Join((hostgit.Identity{}).Env(), " "); !strings.Contains(env, "strikecamp@localhost") {
		t.Error("fallback identity", env)
	}
}
