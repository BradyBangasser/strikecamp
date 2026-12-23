// Package logins keeps the AI agents' logins made for camp on the host.
// They're entered by you with camp login; camp never takes the agents' own
// (~/.claude, gh's token).
package logins

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// The agents camp can log in.
const (
	Claude  = "claude"
	Copilot = "copilot"
)

// Agents lists them.
var Agents = []string{Claude, Copilot}

// Known checks an agent's name.
func Known(agent string) error {
	if !slices.Contains(Agents, agent) {
		return fmt.Errorf("unknown agent %q (agents: %s)", agent, strings.Join(Agents, ", "))
	}
	return nil
}

var tokenRE = regexp.MustCompile(`^[A-Za-z0-9_-]{20,500}$`)

// Check refuses tokens of the wrong kind, above all ones that could do
// more than run the agent.
func Check(agent, tok string) error {
	if err := Known(agent); err != nil {
		return err
	}
	if !tokenRE.MatchString(tok) {
		return errors.New("that isn't a token (paste it as one line)")
	}
	switch {
	case agent == Claude && !strings.HasPrefix(tok, "sk-ant-oat") && !strings.HasPrefix(tok, "sk-ant-api"):
		return errors.New("a Claude token starts with sk-ant-oat (from `claude setup-token`) or sk-ant-api (an API key)")
	case agent == Copilot && !strings.HasPrefix(tok, "github_pat_"):
		return errors.New("use a fine-grained token (github_pat_…): containers can read this one, and other kinds reach your repos")
	}
	return nil
}

// IsOAuth: a Claude subscription token rather than an API key.
func IsOAuth(tok string) bool { return strings.HasPrefix(tok, "sk-ant-oat") }

func path(cfgDir, agent string) string { return filepath.Join(cfgDir, "logins", agent) }

// Save stores a login, readable by you only.
func Save(cfgDir, agent, tok string) error {
	if err := Check(agent, tok); err != nil {
		return err
	}
	p := path(cfgDir, agent)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), "."+agent+"-") // 0600
	if err != nil {
		return err
	}
	_, err = f.WriteString(tok)
	if err := errors.Join(err, f.Close()); err != nil {
		os.Remove(f.Name())
		return err
	}
	return os.Rename(f.Name(), p)
}

// Load returns a login, "" if there is none.
func Load(cfgDir, agent string) (string, error) {
	if err := Known(agent); err != nil {
		return "", err
	}
	b, err := os.ReadFile(path(cfgDir, agent))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	tok := string(b)
	if err := Check(agent, tok); err != nil {
		return "", fmt.Errorf("the saved %s login is damaged; run `camp login %s` again", agent, agent)
	}
	return tok, nil
}

// SavedAt is when a login was saved (zero if there is none).
func SavedAt(cfgDir, agent string) time.Time {
	fi, err := os.Stat(path(cfgDir, agent))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}

// Delete removes a login and reports whether there was one.
func Delete(cfgDir, agent string) (bool, error) {
	if err := Known(agent); err != nil {
		return false, err
	}
	err := os.Remove(path(cfgDir, agent))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}
