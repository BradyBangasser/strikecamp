//go:build integration

package integration

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/logins"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// The broker puts the Claude login on a sandbox's requests; the login shows
// up nowhere a container or podman inspect can see. The logins are fake, so
// Anthropic answers that the token is invalid, which shows it got there.
func TestAILogins(t *testing.T) {
	ctx, name := context.Background(), "t"+randHex(3)
	cfg, err := project.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	claude, copilot := "sk-ant-oat01-FAKESECRET-"+randHex(16), "github_pat_FAKESECRET"+randHex(16)
	if err := logins.Save(cfg, logins.Claude, claude); err != nil {
		t.Fatal(err)
	}
	if err := logins.Save(cfg, logins.Copilot, copilot); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(filepath.Join(cfg, "logins")) })
	if _, err := flow.Sandbox(ctx, flow.SandboxOptions{Name: name, OS: "fedora", Tools: []string{}, AI: []string{"claude", "copilot"}}); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteProject(ctx, p) })
	b, err := os.ReadFile(filepath.Join(p.Dir(), "ai-key"))
	if err != nil {
		t.Fatal(err)
	}
	key, url := string(b), "http://"+p.BrokerName()+":8787"
	sh := func(script string) string {
		o, err := podman.Run(ctx, "exec", "--env", "NO_PROXY="+p.BrokerName(), "--env", "no_proxy="+p.BrokerName(), p.ShellName(), "sh", "-c", script+" 2>&1; true")
		if err != nil {
			t.Errorf("%s: %v", script, err)
		}
		return o
	}
	msg := " -H 'anthropic-version: 2023-06-01' -d '{}' " + url + "/v1/messages"
	if o := sh("curl -s -m 20 -H 'Authorization: Bearer " + key + "'" + msg); !strings.Contains(o, "authentication_error") || !strings.Contains(o, "request_id") {
		t.Errorf("through the broker: %s", o)
	}
	if o := sh("curl -s -m 20 -H 'Authorization: Bearer wrong'" + msg); !strings.Contains(o, "not this project's key") {
		t.Errorf("wrong key: %s", o)
	}
	// Claude Code itself accepts the key and gets as far.
	if o := sh("cd /tmp; ANTHROPIC_BASE_URL=" + url + " CLAUDE_CODE_OAUTH_TOKEN=" + key + " timeout 60 claude -p hi"); !strings.Contains(o, "401") {
		t.Errorf("claude: %s", o)
	}
	if o, _ := podman.Run(ctx, "logs", p.BrokerName()); !strings.Contains(o, "ALLOW POST /v1/messages") || strings.Contains(o, "FAKESECRET") {
		t.Errorf("broker log: %s", o)
	}
	for _, c := range []string{p.ShellName(), p.BrokerName(), p.ProxyName()} {
		if o, err := podman.Run(ctx, "inspect", c); err != nil || strings.Contains(o, "FAKESECRET") {
			t.Errorf("%s: a login shows in inspect (%v)", c, err)
		}
	}
	if o := sh("env; grep -rs FAKESECRET /etc /home /root /tmp /work /opt"); strings.Contains(o, "FAKESECRET") {
		t.Errorf("a login is in the sandbox: %s", o)
	}
	// Off again, or logged out: no broker.
	if had, err := flow.Logout(ctx, logins.Claude); !had || err != nil {
		t.Error(had, err)
	}
	if ok, _ := podman.Exists(ctx, podman.Container, p.BrokerName()); ok {
		t.Error("broker still there after logout")
	}
	if err := flow.DeleteSandbox(ctx, name, nil); err != nil {
		t.Fatal(err)
	}
}

// VS Code's sidecar has a network, and so a broker, of its own. The logins
// reach its server's environment and no file or inspect output.
func TestAICode(t *testing.T) {
	ctx, name := context.Background(), "t"+randHex(3)
	cfg, err := project.ConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	prof, _ := project.LoadProfile()
	t.Cleanup(func() {
		os.RemoveAll(filepath.Join(cfg, "logins"))
		if prof != nil {
			project.SaveProfile(prof)
		} else {
			os.Remove(filepath.Join(cfg, "profile.json"))
		}
	})
	if err := project.SaveProfile(&project.Profile{VSCodeLicense: "accepted"}); err != nil {
		t.Fatal(err)
	}
	copilot := "github_pat_FAKESECRET" + randHex(16)
	if err := logins.Save(cfg, logins.Claude, "sk-ant-oat01-FAKESECRETCLAUDE-"+randHex(16)); err != nil {
		t.Fatal(err)
	}
	if err := logins.Save(cfg, logins.Copilot, copilot); err != nil {
		t.Fatal(err)
	}
	yes := true
	if _, err := flow.Sandbox(ctx, flow.SandboxOptions{Name: name, OS: "fedora", Tools: []string{}, Code: &yes, AI: []string{"claude", "copilot"}}); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteProject(ctx, p) })
	if _, err := flow.Code(ctx, name, flow.CodeOptions{NoOpen: true}); err != nil {
		t.Fatal(err)
	}
	c := p.Sidecar(project.SidecarCode)
	side := c.SidecarName()
	env, err := podman.Run(ctx, "exec", side, "sh", "-c", "cat /proc/[0-9]*/environ 2>/dev/null | tr '\\0' '\\n' | sort -u")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"ANTHROPIC_BASE_URL=http://" + c.BrokerName() + ":8787", "CLAUDE_CODE_OAUTH_TOKEN=", "COPILOT_GITHUB_TOKEN=" + copilot} {
		if !strings.Contains(env, want) {
			t.Errorf("sidecar environment lacks %s", want)
		}
	}
	if strings.Contains(env, "FAKESECRETCLAUDE") {
		t.Error("the Claude login is in the sidecar")
	}
	if o, _ := podman.Run(ctx, "exec", side, "sh", "-c", `ls -a "$HOME"; grep -rs FAKESECRET "$HOME" /tmp /etc /work; true`); strings.Contains(o, ".camp-env") || strings.Contains(o, "FAKESECRET") {
		t.Errorf("a login is left in a file: %s", o)
	}
	if o, err := podman.Run(ctx, "inspect", side, c.BrokerName()); err != nil || strings.Contains(o, "FAKESECRET") {
		t.Errorf("a login shows in inspect (%v)", err)
	}
	key, err := os.ReadFile(filepath.Join(p.Dir(), "ai-key"))
	if err != nil {
		t.Fatal(err)
	}
	if o, err := podman.Run(ctx, "exec", side, "curl", "-s", "-m", "20", "--noproxy", "*", "-H", "Authorization: Bearer "+string(key),
		"-H", "anthropic-version: 2023-06-01", "-d", "{}", "http://"+c.BrokerName()+":8787/v1/messages"); err != nil || !strings.Contains(o, "authentication_error") {
		t.Errorf("through the sidecar's broker: %v %s", err, o)
	}
	if err := flow.DeleteSandbox(ctx, name, nil); err != nil {
		t.Fatal(err)
	}
	for _, k := range podman.Kinds {
		if left, err := podman.ListOwned(ctx, k, name); err != nil || len(left) != 0 {
			t.Errorf("left %s %v (%v)", k, left, err)
		}
	}
}
