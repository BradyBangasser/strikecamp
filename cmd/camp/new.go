package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/gh"
	"strikecamp/internal/host/hostgit"
	"strikecamp/internal/host/project"
	"strikecamp/internal/host/review"
	"strikecamp/internal/host/templates"
	"strikecamp/internal/sanitize"
	"strikecamp/internal/validate"
)

func newCmd() *cobra.Command {
	var o project.NewOptions
	var g ghOptions
	var open bool
	c := &cobra.Command{
		Use:   "new [git-url | name]",
		Short: "Create a project; its push destination is fixed here",
		Long: `Create a project. The remote it pushes to is fixed at creation.

  camp new                 walk through it with prompts
  camp new myapp           prompts, with the name filled in
  camp new <git-url>       create it now, named after the repo (or --name)
  camp new myapp --create  also create the GitHub repo (private) with gh

--template writes a starter project into an empty remote's first commit:
` + templateHelp() + `
Flags fill in or skip prompts; with --remote or --create nothing is asked.`,
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 {
				if err := splitArg(args[0], &o); err != nil {
					return err
				}
			}
			ctx := cmd.Context()
			_, builtin := templates.Find(o.Template)
			wizardMenu := o.Template == "" && o.Remote == "" && !g.create
			if wizardMenu || (o.Template != "" && builtin != nil) {
				loadTemplates(ctx) // the menu, or a key that isn't built in
			}
			if _, err := project.ExpandAllowStrict(o.Allow); err != nil {
				return err
			}
			if g.create && o.Remote != "" {
				return errors.New("--create makes a new GitHub repo; don't also give a remote URL")
			}
			if o.Remote == "" && !(g.create && o.Name != "") {
				if !review.IsTerminal(os.Stdin.Fd()) {
					return errors.New("`camp new` needs a remote URL when it can't prompt (`camp new <git-url>`)")
				}
				if err := firstRun(ctx); err != nil {
					return err
				}
				w := &wizard{prompter: prompter{t: term, st: term.Style()}, probe: hostgit.Probe, exists: project.Exists, gh: gh.Available()}
				var err error
				if o, g, open, err = w.run(ctx, o, g); err != nil {
					return err
				}
			}
			p, err := create(ctx, o, g)
			if err != nil {
				return err
			}
			if !open {
				return nil
			}
			ok, err := term.Confirm("  Open it now?", true)
			if err != nil || !ok {
				return err
			}
			return flow.Open(ctx, p.Name, flow.OpenOptions{UI: term, Shell: true, Code: true})
		},
	}
	c.Flags().StringVar(&o.Remote, "remote", "", "git URL to push to (fixed at creation)")
	c.Flags().StringVar(&o.Name, "name", "", "project name (default: from the remote)")
	c.Flags().StringVar(&o.Branch, "branch", "", "default branch (default: the remote's, or main)")
	c.Flags().StringVar(&o.OS, "os", "", osFlagHelp())
	c.Flags().StringVar(&o.Image, "image", "", "a custom image instead of --os, pinned by digest (name@sha256:...)")
	c.Flags().StringSliceVar(&o.Allow, "allow", nil, "domains or presets the proxy lets through (repeatable; presets: "+project.PresetKeys()+")")
	c.Flags().StringVar(&o.Template, "template", "", "starter project for an empty remote: "+templates.Keys())
	c.Flags().BoolVar(&g.create, "create", false, "create the remote on GitHub with gh (private unless --public)")
	c.Flags().BoolVar(&g.public, "public", false, "with --create: make the GitHub repo public")
	c.Flags().StringVar(&g.owner, "owner", "", "with --create: the GitHub user or org (default: you)")
	c.Flags().BoolVar(&o.RepoEnv, "repo-env", false, "use the repo's devcontainer.json for the dev container, not your own environment")
	c.Flags().IntSliceVar(&o.Ports, "port", nil, "container port to publish on 127.0.0.1 (repeatable)")
	return c
}

// splitArg puts a positional argument into the options: a git URL becomes
// the remote, anything else must be a valid project name.
func splitArg(arg string, o *project.NewOptions) error {
	if validate.IsRemoteURL(arg) {
		if o.Remote != "" && o.Remote != arg {
			return fmt.Errorf("two remotes given: %s and --remote %s", arg, o.Remote)
		}
		o.Remote = arg
		return nil
	}
	if err := validate.ProjectName(arg); err != nil {
		return fmt.Errorf("%q is neither a git URL nor a valid project name (lowercase letters, digits and dashes)", arg)
	}
	if o.Name != "" && o.Name != arg {
		return fmt.Errorf("two names given: %s and --name %s", arg, o.Name)
	}
	o.Name = arg
	return nil
}

// ghOptions: create the remote with gh.
type ghOptions struct {
	create, public bool
	owner          string
}

// createRemote is gh.Create; tests replace it.
var createRemote = gh.Create

// create records the project. Missing name and branch come from the remote.
func create(ctx context.Context, o project.NewOptions, g ghOptions) (*project.Project, error) {
	if g.create {
		if o.Name == "" {
			return nil, errors.New("--create needs a project name (`camp new <name> --create`)")
		}
		if project.Exists(o.Name) {
			return nil, fmt.Errorf("a camp named %s already exists", o.Name)
		}
		st := term.Style()
		vis := "private"
		if g.public {
			vis = "public"
		}
		stop := term.Spin("  ", "creating a "+vis+" GitHub repo "+o.Name+" with gh")
		url, err := createRemote(ctx, gh.CreateOptions{Name: o.Name, Owner: g.owner, Public: g.public,
			Description: "Created with camp"})
		stop()
		if err != nil {
			return nil, err
		}
		fmt.Printf("  %s created the %s GitHub repo %s\n", st.Green("✓"), vis, st.Bold(url))
		o.Remote = url
		p, err := create(ctx, o, ghOptions{})
		if err != nil {
			return nil, fmt.Errorf("%w\n(the GitHub repo %s was created; reuse it with `camp new %s`)", err, url, url)
		}
		return p, nil
	}
	if o.Name == "" {
		if o.Name = validate.NameFromRemote(o.Remote); o.Name == "" {
			return nil, fmt.Errorf("can't make a project name from %s; pass --name", o.Remote)
		}
	}
	if project.Exists(o.Name) {
		return nil, fmt.Errorf("a camp named %s already exists; pass --name to pick another", o.Name)
	}
	if o.Branch == "" {
		if info, err := hostgit.Probe(ctx, o.Remote); err == nil && info.DefaultBranch != "" {
			o.Branch = info.DefaultBranch
		}
	}
	p, err := project.New(ctx, o)
	if err != nil {
		return nil, err
	}
	st := term.Style()
	fmt.Printf("  ⛺  %s %s %s\n", st.Green("Pitched"), st.Bold(p.Name), st.Dim(fmt.Sprintf("(pushes to %s, branch %s)", p.Remote, p.Branch)))
	if p.Template != "" && p.Template != templates.Blank && p.InitCommit == "" {
		fmt.Printf("     %s\n", st.Dim("the remote already has commits, so the "+p.Template+" template wasn't written"))
	}
	return p, nil
}

func templateHelp() string {
	var b strings.Builder
	for _, t := range templates.All() {
		fmt.Fprintf(&b, "  %-8s %s\n", t.Key, t.Label)
	}
	return b.String()
}

func osFlagHelp() string {
	keys := make([]string, len(project.OSes))
	for i, o := range project.OSes {
		keys[i] = o.Key
	}
	return "base image: " + strings.Join(keys, ", ") + " (default: your host's, else " + project.DefaultOS + ")"
}

// loadTemplates adds the templates fetched from the strikecamp repo (or
// kept from last time) to the built-in ones.
func loadTemplates(ctx context.Context) {
	ts, err := templates.Load(ctx)
	templates.Register(ts)
	if err != nil {
		fmt.Printf("     %s\n", term.Style().Dim("couldn't fetch the latest templates ("+sanitize.String(err.Error())+"); using "+fmt.Sprint(len(templates.All()))+" known"))
	}
}
