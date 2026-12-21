// Package gh creates a project's remote on GitHub with the gh CLI, on the
// host, logged in as the user. Its token never reaches a container: camp
// only gets back the new repo's URL.
package gh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"strikecamp/internal/host/run"
	"strikecamp/internal/validate"
)

// Available reports whether gh is installed.
func Available() bool {
	_, err := exec.LookPath("gh")
	return err == nil
}

// CreateOptions describe the new repo.
type CreateOptions struct {
	Name        string // repo name
	Owner       string // user or org; "" = the logged-in user
	Public      bool   // default private
	Description string
}

// Create makes an empty repo and returns the URL to push to: SSH unless
// gh is set to use https (gh config get git_protocol).
func Create(ctx context.Context, o CreateOptions) (string, error) {
	if !Available() {
		return "", errors.New("gh isn't installed; install it and run gh auth login, or create the repo yourself and pass its URL")
	}
	if err := validate.ProjectName(o.Name); err != nil {
		return "", err
	}
	full := o.Name
	if o.Owner != "" {
		if strings.ContainsAny(o.Owner, "/ \n") || strings.HasPrefix(o.Owner, "-") {
			return "", fmt.Errorf("invalid owner %q", o.Owner)
		}
		full = o.Owner + "/" + o.Name
	}
	vis := "--private"
	if o.Public {
		vis = "--public"
	}
	args := []string{"repo", "create", full, vis}
	if o.Description != "" {
		args = append(args, "--description", o.Description)
	}
	if _, _, err := run.Run(ctx, run.Spec{Name: "gh", Args: args}); err != nil {
		return "", fmt.Errorf("gh repo create %s: %w", full, err)
	}
	out, _, err := run.Run(ctx, run.Spec{Name: "gh", Args: []string{"repo", "view", full, "--json", "sshUrl,url"}})
	if err != nil {
		return "", fmt.Errorf("gh repo view %s: %w", full, err)
	}
	var v struct{ SSHURL, URL string }
	if err := json.Unmarshal(out, &v); err != nil {
		return "", fmt.Errorf("gh repo view %s: %w", full, err)
	}
	url := v.SSHURL
	if p, _, err := run.Run(ctx, run.Spec{Name: "gh", Args: []string{"config", "get", "git_protocol"}}); err == nil && strings.TrimSpace(string(p)) == "https" && v.URL != "" {
		url = strings.TrimSuffix(v.URL, "/") + ".git"
	}
	if err := validate.RemoteURL(url); err != nil {
		return "", fmt.Errorf("gh returned an unusable URL %q: %w", url, err)
	}
	return url, nil
}
