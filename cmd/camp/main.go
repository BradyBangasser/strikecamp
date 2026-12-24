// Command camp runs each dev project in a disposable rootless Podman
// container. See CLAUDE.md for the security rules.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/review"
	"strikecamp/internal/host/sshmux"
	"strikecamp/internal/sandbox/inner"
)

func main() { os.Exit(run()) }

func run() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// One SSH authentication per camp process (one security-key touch),
	// shared by every git call to the remote; closed when camp exits.
	// Not for the hidden commands, which run inside containers.
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "update") {
		// Work without an engine: a broken one must not block an update.
	} else if len(os.Args) < 2 || !strings.HasPrefix(os.Args[1], "_") {
		autoUpdate(os.Args[1:])
		if err := useEngine(); err != nil {
			printErr(err)
			return 1
		}
		ssh := &sshmux.Manager{Base: sshmux.BaseCommand(hostgit.UserSSHCommand(ctx)), Notice: os.Stderr, Pause: term.Pause}
		hostgit.RemoteAuth = ssh.Env
		defer ssh.Close()
	}
	if len(os.Args) > 1 && os.Args[1] == "_inner" { // the camp command in a dev container
		stop()
		return inner.Main(os.Args[2:], os.Stdout, os.Stderr)
	}
	if err := newRoot().ExecuteContext(ctx); err != nil {
		var code exitStatus
		if errors.As(err, &code) {
			return int(code)
		}
		printErr(err)
		return 1
	}
	return 0
}

// printErr shows an error with the commands it suggests in bold.
func printErr(err error) {
	fmt.Fprintln(os.Stderr, "camp:", review.StyleFor(os.Stderr).Rich(err.Error(), review.Plain))
}

// version is set at release build time (-ldflags "-X main.version=v1.2.3").
var version = "dev"

func newRoot() *cobra.Command {
	cobra.EnableCommandSorting = false // in the order you use them
	root := &cobra.Command{
		Use:   "camp",
		Short: "Run each dev project in a disposable rootless Podman sandbox",
		Long: `camp runs each project in a disposable rootless Podman container so a
malicious dependency can't steal your credentials or push code without your
approval. It limits damage; it doesn't detect malware.

Start with camp new (or camp open <git-url>). camp setup sets your defaults.`,
		Version:       version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.AddGroup(&cobra.Group{ID: "projects", Title: "Projects:"},
		&cobra.Group{ID: "settings", Title: "Settings:"},
		&cobra.Group{ID: "tools", Title: "Tools:"})
	add := func(group string, cmds ...*cobra.Command) {
		for _, c := range cmds {
			c.GroupID = group
			root.AddCommand(c)
		}
	}
	add("projects", newCmd(), openCmd(), sandboxCmd(), runCmd(), stopCmd(), pushCmd(), closeCmd(), discardCmd(), doneCmd(), cleanCmd(), uninstallCmd())
	add("settings", setupCmd(), loginCmd(), logoutCmd(), engineCmd(), envCmd(), osCmd(), extCmd(), allowCmd(), toolsCmd(), packagesCmd())
	add("tools", codeCmd(), browseCmd(), netlogCmd(), updateCmd())
	root.AddCommand(stagingServeCmd(), proxyServeCmd(), aiServeCmd(), aiLoginCmd(), relayServeCmd(), netRelayServeCmd(), ptyCmd(), innerSyncCmd(), innerAgentCmd(), updateBGCmd())
	root.SetHelpCommandGroupID("tools")
	root.SetCompletionCommandGroupID("tools")
	root.InitDefaultCompletionCmd()
	if comp, _, err := root.Find([]string{"completion"}); err == nil && comp != root {
		comp.Short = "Tab completion: camp completion install sets it up"
		comp.Long = "camp completion install puts camp's completion where your shell loads it.\n" +
			"The other subcommands print the script, to place it yourself."
		comp.AddCommand(completionInstallCmd(root))
	}
	addCompletions(root)
	boldHelp(root)
	return root
}

// term is the one terminal for the whole process, so typed-ahead input is
// never split between two readers.
var term = review.NewTerminal(os.Stdin, os.Stdout)

func terminal() flow.UI { return term }
