package flow

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"strikecamp/internal/host/logins"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sandbox/broker"
	"strikecamp/internal/sandbox/proxy"
)

// AI logins (camp login), per project and off until you say so. Claude's
// stays in a broker container beside the project; the dev container gets a
// key that only works there. Copilot has no such way in, so its token,
// which can do nothing but Copilot requests, goes into the dev shell's and
// VS Code's environment, where the project's code can read it. camp run,
// staging and builds get neither.

// aiLogins are the logins this project uses that exist.
func (s *session) aiLogins() map[string]string {
	out := map[string]string{}
	cfg, err := ConfigDir()
	if err != nil || !podman.Supported("ai") {
		return out
	}
	for _, a := range s.p.AI {
		if tok, err := logins.Load(cfg, a); err == nil && tok != "" {
			out[a] = tok
		}
	}
	return out
}

// aiKey is what the project's containers show the broker, kept on the host.
func aiKey(p *project.Project) (string, error) {
	path := filepath.Join(p.Dir(), "ai-key")
	if b, err := os.ReadFile(path); err == nil && len(b) == 64 {
		return string(b), nil
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	k := hex.EncodeToString(b)
	return k, os.WriteFile(path, []byte(k), 0o600)
}

// aiArgs: the broker. On the project's internal network only; it reaches
// Anthropic through the project's proxy.
func aiArgs(p *project.Project) []string {
	args := []string{"create", "--name", p.BrokerName()}
	args = append(args, podman.LabelArgs(p.Name, podman.RoleAI)...)
	args = append(args, podman.Hardening...)
	args = append(args, podman.Networked...)
	return append(args,
		"--network", p.NetworkName(),
		"--read-only", "--tmpfs", "/tmp",
		"--cap-drop", "all",
		"--init",
		"--env", aiProxyEnv(p),
		"--entrypoint", serverEntry(broker.BinPath),
		serverImage(), "_ai-serve")
}

func aiProxyEnv(p *project.Project) string {
	return broker.EnvProxy + "=http://" + p.ProxyName() + ":" + proxy.Port
}

// ensureBroker starts the broker and hands it the Claude login, or removes
// it if this project has none. s is the project or its VS Code sidecar,
// which has its own network and so its own broker.
func (s *session) ensureBroker(ctx context.Context) error {
	tok := s.aiLogins()[logins.Claude]
	if tok == "" {
		return podman.Remove(ctx, podman.Container, s.p.BrokerName(), s.p.Name)
	}
	key, err := aiKey(s.p)
	if err != nil {
		return err
	}
	if err := s.ensureContainer(ctx, aiArgs(s.p), serverImage(), nil, []string{aiProxyEnv(s.p)}); err != nil {
		return err
	}
	name := s.p.BrokerName()
	if up, err := podman.Running(ctx, name); err != nil {
		return err
	} else if !up {
		if err := installServer(ctx, name, broker.BinPath); err != nil {
			return err
		}
		if _, err := podman.Run(ctx, "start", name); err != nil {
			return err
		}
	}
	b, err := json.Marshal(broker.Login{Key: key, Credential: tok, OAuth: logins.IsOAuth(tok)})
	if err != nil {
		return err
	}
	_, err = podman.RunInput(ctx, bytes.NewReader(b), "exec", "-i", name, serverEntry(broker.BinPath), "_ai-login")
	return err
}

// aiEnv is the agents' environment for a shell on s's network. It's given
// as the shell starts, not when its container is made, so it isn't kept.
func (s *session) aiEnv() ([]string, error) {
	have := s.aiLogins()
	var env []string
	if tok := have[logins.Claude]; tok != "" {
		key, err := aiKey(s.p)
		if err != nil {
			return nil, err
		}
		as := "ANTHROPIC_AUTH_TOKEN"
		if logins.IsOAuth(tok) {
			as = "CLAUDE_CODE_OAUTH_TOKEN"
		}
		direct := append([]string{s.p.BrokerName()}, s.approved().Plan.ServiceNames()...)
		env = append(env, "ANTHROPIC_BASE_URL=http://"+s.p.BrokerName()+":"+broker.Port, as+"="+key)
		for _, kv := range proxyEnv(s.p, s.p.ProxyName(), direct...) {
			if strings.HasPrefix(strings.ToUpper(kv), "NO_PROXY=") {
				env = append(env, kv)
			}
		}
	}
	if tok := have[logins.Copilot]; tok != "" {
		env = append(env, "COPILOT_GITHUB_TOKEN="+tok)
	}
	return env, nil
}

// claudeFirstRun skips Claude Code's welcome, which would ask to log in,
// when camp logs it in.
const claudeFirstRun = `if [ -n "${ANTHROPIC_BASE_URL:-}" ] && [ ! -e "$HOME/.claude.json" ]; then echo '{"hasCompletedOnboarding":true}' > "$HOME/.claude.json"; fi; `

// aiStep starts the broker as part of opening. It never blocks opening.
func (s *session) aiStep(ctx context.Context, ui UI) {
	if len(s.p.AI) == 0 {
		s.ensureBroker(ctx) // removes one left from before
		return
	}
	pr := step(ui, "Logging in AI agents")
	have := s.aiLogins()
	if err := s.ensureBroker(ctx); err != nil {
		pr.Done(err)
		review.WarnOn(ui, "Claude isn't logged in: "+err.Error())
		return
	}
	var on []string
	for _, a := range s.p.AI {
		if have[a] != "" {
			on = append(on, a)
		} else {
			review.WarnOn(ui, fmt.Sprintf("no usable %s login; `camp login %s` saves one", a, a))
		}
	}
	pr.DoneWith(orNone(on), nil)
}

func orNone(l []string) string {
	if len(l) == 0 {
		return "none"
	}
	return strings.Join(l, ", ")
}

// SetAI chooses which logins a project uses: agents, or "none". The agents
// are added to its tools. It applies at the next open.
func SetAI(name string, agents []string) error {
	p, err := project.Load(name)
	if err != nil {
		return err
	}
	return setAI(p, agents)
}

func setAI(p *project.Project, agents []string) error {
	if slices.Equal(agents, []string{"none"}) {
		agents = nil
	}
	for _, a := range agents {
		if err := logins.Known(a); err != nil {
			return err
		}
	}
	if len(agents) > 0 && !podman.Supported("ai") {
		return errors.New("AI logins need Podman or Docker")
	}
	slices.Sort(agents)
	p.AI = slices.Compact(agents)
	_, err := p.AddTools(agents) // saves
	return err
}

// offerLogins asks, for agents just picked, whether this project may use
// the saved login.
func (s *session) offerLogins(ui UI, picked []string) error {
	cfg, err := ConfigDir()
	if err != nil || ui == nil || !podman.Supported("ai") {
		return nil
	}
	use := slices.Clone(s.p.AI)
	for _, a := range logins.Agents {
		if !slices.Contains(picked, a) || slices.Contains(use, a) {
			continue
		}
		if tok, _ := logins.Load(cfg, a); tok == "" {
			info(ui, fmt.Sprintf("`camp login %s` saves a login containers can use", a))
			continue
		}
		q := "Use your Claude login in " + s.p.Name + "? (its code can spend your quota while it's open, not take the login)"
		if a == logins.Copilot {
			q = "Use your Copilot token in " + s.p.Name + "? (its code can read the token, which only does Copilot requests)"
		}
		ok, err := ui.Confirm(q, true)
		if err != nil {
			return err
		}
		if ok {
			use = append(use, a)
		}
	}
	if len(use) == len(s.p.AI) {
		return nil
	}
	return setAI(s.p, use)
}

// LoginStatus describes a saved login for camp login.
func LoginStatus(agent string) (string, bool) {
	cfg, err := ConfigDir()
	if err != nil {
		return err.Error(), false
	}
	tok, err := logins.Load(cfg, agent)
	switch {
	case err != nil:
		return err.Error(), false
	case tok == "":
		return "none", false
	}
	at := logins.SavedAt(cfg, agent)
	msg := "saved " + at.Format(time.DateOnly)
	if logins.IsOAuth(tok) {
		msg += ", lasts a year from when it was made"
	} else if agent == logins.Claude {
		msg += ", an API key (billed per use)"
	}
	return msg, true
}

// Logout deletes a saved login, and the brokers holding it now.
func Logout(ctx context.Context, agent string) (bool, error) {
	cfg, err := ConfigDir()
	if err != nil {
		return false, err
	}
	had, err := logins.Delete(cfg, agent)
	if err != nil || agent != logins.Claude {
		return had, err
	}
	names, err := project.Names()
	if err != nil {
		return had, err
	}
	var errs []error
	for _, n := range names {
		p, err := project.Load(n)
		if err != nil {
			continue
		}
		for _, q := range []*project.Project{p, p.Sidecar(project.SidecarCode)} {
			errs = append(errs, podman.Remove(ctx, podman.Container, q.BrokerName(), p.Name))
		}
	}
	return had, errors.Join(errs...)
}
