package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/logins"
	"strikecamp/internal/host/review"
)

func loginCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "login [claude|copilot]",
		Short: "Save a login that AI agents in your containers can use",
		Long: `Saves a login made just for camp, readable by you only. camp never uses the
agents' own logins or gh's. Without an agent, shows what's saved.

  camp login claude                  a token from claude setup-token, or an API key
  camp login copilot                 a fine-grained GitHub token for Copilot only
  camp sandbox demo --ai claude      use it in a sandbox
  camp open myapp --ai claude        or in a project (remembered; --ai none stops)

Claude's login stays outside the container, in a broker that only passes on model
requests: code in the container can spend your quota while it's open, but can't
take the login. Copilot's token goes into the container, where code can read it.`,
		Args:      cobra.MaximumNArgs(1),
		ValidArgs: logins.Agents,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				for _, a := range logins.Agents {
					st, _ := flow.LoginStatus(a)
					fmt.Fprintf(cmd.OutOrStdout(), "%-8s %s\n", a, st)
				}
				return nil
			}
			if err := logins.Known(args[0]); err != nil {
				return err
			}
			if !term.Interactive() {
				return errors.New("`camp login` needs a terminal")
			}
			return saveLogin(term, args[0])
		},
	}
}

func logoutCmd() *cobra.Command {
	return &cobra.Command{
		Use:       "logout <claude|copilot>",
		Short:     "Delete a login saved with camp login",
		Args:      cobra.ExactArgs(1),
		ValidArgs: logins.Agents,
		RunE: func(cmd *cobra.Command, args []string) error {
			had, err := flow.Logout(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			if !had {
				term.Info("there was no " + args[0] + " login")
				return nil
			}
			where := "claude.ai (settings) or the Claude Console"
			if args[0] == logins.Copilot {
				where = "https://github.com/settings/personal-access-tokens"
			}
			term.Info("deleted. The token itself still works until you revoke it at " + where)
			if args[0] == logins.Copilot {
				term.Info("shells that are open keep it until they end")
			}
			return nil
		},
	}
}

// saveLogin explains how to make the token, reads it hidden and saves it.
func saveLogin(t *review.Terminal, agent string) error {
	lines := []string{"run `claude setup-token` in another terminal and sign in", "copy the token it prints (sk-ant-oat…), then paste it here",
		"an API key (sk-ant-api…) works too, and is billed per use"}
	if agent == logins.Copilot {
		lines = []string{"open https://github.com/settings/personal-access-tokens/new", "Resource owner: you. Repository access: Public repositories",
			"Permissions, Account: add **Copilot Requests** and nothing else", "generate it, copy it (github_pat_…), then paste it here"}
	}
	t.Banner("A "+agent+" login for your containers", lines)
	cfg, err := flow.ConfigDir()
	if err != nil {
		return err
	}
	for range 3 {
		tok, err := t.Secret("  Token (hidden): ")
		if err != nil || tok == "" {
			return errCancelled
		}
		if err := logins.Save(cfg, agent, strings.TrimSpace(tok)); err != nil {
			t.Warn(err.Error())
			continue
		}
		t.Info("saved. `camp sandbox --ai " + agent + "` or `camp open <name> --ai " + agent + "` uses it")
		return nil
	}
	return errors.New("no login saved")
}

// offerLogin asks at the end of setup.
func offerLogin(w *prompter) {
	if !w.t.Interactive() {
		return
	}
	for _, a := range logins.Agents {
		if _, ok := flow.LoginStatus(a); ok {
			continue
		}
		name := map[string]string{logins.Claude: "Claude Code", logins.Copilot: "Copilot CLI"}[a]
		ok, err := w.t.Confirm("  Save a "+name+" login for your containers? (`camp login "+a+"` does it later)", false)
		if err != nil {
			return
		}
		if ok {
			if err := saveLogin(w.t, a); err != nil {
				w.bad(err.Error())
			}
		}
	}
}

// aiFlag adds --ai to c.
func aiFlag(c *cobra.Command, to *[]string) {
	c.Flags().StringSliceVar(to, "ai", nil, "let these agents use their saved login here: claude, copilot (remembered; none stops)")
	c.RegisterFlagCompletionFunc("ai", func(*cobra.Command, []string, string) ([]string, cobra.ShellCompDirective) {
		return append(slices.Clone(logins.Agents), "none"), cobra.ShellCompDirectiveNoFileComp
	})
}
