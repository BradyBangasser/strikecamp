package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"time"

	"github.com/spf13/cobra"

	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/host/update"
)

func updateCmd() *cobra.Command {
	var check bool
	var auto string
	c := &cobra.Command{
		Use:   "update",
		Short: "Update camp to the latest release (it also does so by itself, once a day)",
		Long: `Downloads the latest release from github.com/` + update.Repo + `, checks its
SHA-256 against the release's checksums.txt, and replaces this binary.

camp also does this by itself: at most once a day, in the background, when you
run it in a terminal. The new version is used from the next command on; open
projects aren't affected. --auto off turns that off (so does setting
STRIKECAMP_NO_UPDATE=1).`,
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			out := cmd.OutOrStdout()
			switch auto {
			case "":
			case "on", "off":
				if err := update.SetAuto(auto == "on"); err != nil {
					return err
				}
				fmt.Fprintln(out, "automatic updates are "+auto)
				return nil
			default:
				return fmt.Errorf("--auto takes on or off, not %q", auto)
			}
			u, err := update.New()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
			defer cancel()
			latest, err := u.Latest(ctx)
			if err != nil {
				return fmt.Errorf("look for a release: %w", err)
			}
			if update.IsRelease(version) && !update.Newer(latest, version) {
				fmt.Fprintf(out, "camp %s is the latest\n", version)
				return nil
			}
			source := update.InCheckout(u.Exe) || !update.IsRelease(version)
			if check {
				how := "`camp update` installs it"
				if source {
					how = "install.sh installs it"
				}
				fmt.Fprintln(out, term.Style().Rich(fmt.Sprintf("camp %s is available (this is %s); %s", latest, version, how), review.Plain))
				return nil
			}
			if source {
				return fmt.Errorf("this camp was built from source (%s), so it isn't updated; install.sh installs release %s", tildePath(u.Exe), latest)
			}
			stop := term.Spin("  ", "downloading camp "+latest)
			err = u.Install(ctx, latest)
			stop()
			if err != nil {
				return err
			}
			fmt.Fprintf(out, "camp %s → %s\n", version, latest)
			return nil
		},
	}
	c.Flags().BoolVar(&check, "check", false, "only say whether there's a newer release")
	c.Flags().StringVar(&auto, "auto", "", "turn automatic updates on or off")
	c.RegisterFlagCompletionFunc("auto", cobra.FixedCompletions([]string{"on", "off"}, cobra.ShellCompDirectiveNoFileComp))
	return c
}

// updateBGCmd is the background update autoUpdate starts. Whatever goes
// wrong, camp keeps working as it is and tries again a day later.
func updateBGCmd() *cobra.Command {
	return &cobra.Command{Use: "_update", Hidden: true, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		u, err := update.New()
		if err != nil || !update.IsRelease(version) || update.InCheckout(u.Exe) {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Minute)
		defer cancel()
		latest, err := u.Latest(ctx)
		if err != nil || !update.Newer(latest, version) {
			return err
		}
		if err := u.Install(ctx, latest); err != nil {
			return err
		}
		s := update.LoadState()
		s.Installed = latest
		return s.Save()
	}}
}

// autoUpdate announces an update installed in the background, and once a
// day starts looking for the next one, detached, so no command waits for
// it. Only release builds in a terminal do this.
func autoUpdate(args []string) {
	if !update.IsRelease(version) || !update.Auto() || !review.IsTerminal(os.Stderr.Fd()) ||
		len(args) == 0 || slices.Contains([]string{"update", "uninstall", "completion", "help"}, args[0]) {
		return
	}
	s := update.LoadState()
	if s.Installed != "" {
		if s.Installed == version {
			fmt.Fprintln(os.Stderr, review.StyleFor(os.Stderr).Rich("camp: updated to "+version+" (`camp update --auto off` stops automatic updates)", review.Plain))
		}
		s.Installed = ""
		s.Save()
	}
	if since := time.Since(s.Checked); since >= 0 && since < update.Every {
		return
	}
	u, err := update.New()
	if err != nil || update.InCheckout(u.Exe) || u.Writable() != nil {
		return
	}
	root, err := project.StateRoot()
	if err != nil || os.MkdirAll(root, 0o700) != nil {
		return
	}
	s.Checked = time.Now().UTC()
	if s.Save() != nil {
		return // can't remember it: don't look on every command
	}
	cmd := exec.Command(u.Exe, "_update")
	cmd.Dir = "/"
	cmd.SysProcAttr = detached()
	if cmd.Start() == nil {
		cmd.Process.Release()
	}
}
