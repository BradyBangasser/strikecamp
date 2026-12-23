package flow

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
	"strikecamp/internal/sandbox/checks"
)

// CleanOptions control camp clean.
type CleanOptions struct {
	Force  bool // delete projects even if done's checks refuse
	DryRun bool // only report
	UI     UI
}

// CleanResult says what clean did (or would do, with DryRun).
type CleanResult struct {
	Deleted     []string            // projects removed
	Kept        map[string][]string // projects kept, with done's reasons
	Leftovers   []string            // camp resources of no current project, and package layers
	PodmanFreed int64               // bytes, from podman's own accounting
	HostFreed   int64               // bytes of host state (bare repos, config)
}

// Freed is the total.
func (r *CleanResult) Freed() int64 { return r.PodmanFreed + r.HostFreed }

// Clean deletes every project as camp done would: each must pass done's
// checks (nothing unsaved, unpushed or in a data volume) unless Force.
// Then camp resources no project owns (and package layers, rebuilt on
// demand) go too. Only resources with camp's labels are touched.
func Clean(ctx context.Context, o CleanOptions) (*CleanResult, error) {
	res := &CleanResult{Kept: map[string][]string{}}
	before, err := podman.DiskUsage(ctx)
	if err != nil {
		return nil, err
	}
	names, err := project.Names()
	if err != nil {
		return nil, err
	}
	for _, name := range names {
		s, err := loadAny(name)
		if err != nil {
			res.Kept[name] = []string{err.Error()}
			continue
		}
		header(o.UI, "🧹", "Cleaning "+name)
		size := dirSize(s.p.Dir())
		pr := step(o.UI, "Checking for unsaved work")
		var problems checks.Problems
		if s.p.Sandbox {
			problems = checks.Problems{{Msg: "it's a saved sandbox (`camp sandbox rm " + name + "` deletes it)"}}
		} else {
			problems, err = s.checkAll(ctx, DoneOptions{})
		}
		msgs := problems.Messages()
		if err != nil {
			msgs = append(msgs, "check failed: "+err.Error())
		}
		switch {
		case len(msgs) > 0 && !o.Force:
			pr.Done(errors.New("kept"))
			res.Kept[name] = msgs
			continue
		case len(msgs) > 0:
			pr.DoneWith("unsaved work, deleting anyway (--force)", nil)
		default:
			pr.DoneWith("nothing would be lost", nil)
		}
		if o.DryRun {
			res.Deleted = append(res.Deleted, name)
			res.HostFreed += size
			continue
		}
		if err := run1(o.UI, "Deleting containers, volumes, images and the host repo", func() error { return s.teardown(ctx, false) }); err != nil {
			res.Kept[name] = []string{"delete failed: " + err.Error()}
			continue
		}
		res.Deleted = append(res.Deleted, name)
		res.HostFreed += size
	}
	// Whatever camp made that no remaining project owns.
	remaining, _ := project.Names()
	for _, kind := range podman.Kinds {
		// Images stack (a package layer is built on another), and podman
		// won't delete one another is built on: repeat while that helps.
		for pass := 0; pass < 4; pass++ {
			found, err := podman.ListManaged(ctx, kind)
			if err != nil {
				return res, err
			}
			removed := false
			for _, name := range sortedKeys(found) {
				proj := found[name]
				if slices.Contains(remaining, proj) {
					continue
				}
				if pass == 0 {
					res.Leftovers = append(res.Leftovers, string(kind)+" "+name)
				}
				if !o.DryRun && podman.Remove(ctx, kind, name, proj) == nil {
					removed = true
				}
			}
			if o.DryRun || !removed || kind != podman.Image {
				break
			}
		}
	}
	if !o.DryRun {
		if after, err := podman.DiskUsage(ctx); err == nil && after < before {
			res.PodmanFreed = before - after
		}
	}
	return res, nil
}

func dirSize(dir string) int64 {
	var n int64
	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if i, err := d.Info(); err == nil {
				n += i.Size()
			}
		}
		return nil
	})
	return n
}

// UninstallOptions control Uninstall.
type UninstallOptions struct {
	Force bool // delete projects even with unsaved work
	Purge bool // also delete your settings (~/.config/strikecamp)
	UI    UI
}

// UninstallResult says what Uninstall removed.
type UninstallResult struct {
	Clean    *CleanResult
	Removed  []string // host folders deleted
	Leftover []string // camp's labeled resources still there (should be none)
}

// Uninstall deletes every project as camp clean does (refusing, unless
// Force, if any has unsaved work), then camp's state folder and, with
// Purge, your camp settings. Only resources with camp's labels are
// touched; the binary and completion files are the CLI's to remove.
func Uninstall(ctx context.Context, o UninstallOptions) (*UninstallResult, error) {
	res := &UninstallResult{}
	c, err := Clean(ctx, CleanOptions{Force: o.Force, UI: o.UI})
	res.Clean = c
	if err != nil {
		return res, err
	}
	if len(c.Kept) > 0 {
		return res, fmt.Errorf("%d %s with unsaved work kept, so camp isn't uninstalled (save them, or --force)",
			len(c.Kept), plural(len(c.Kept), "project", "projects"))
	}
	for _, kind := range podman.Kinds {
		found, err := podman.ListManaged(ctx, kind)
		if err != nil {
			return res, err
		}
		for _, name := range sortedKeys(found) {
			res.Leftover = append(res.Leftover, string(kind)+" "+name)
		}
	}
	if podman.Remote() {
		// macOS: camp's own VM (and the images in it) goes too.
		if err := podman.RemoveMachine(ctx); err != nil {
			return res, err
		}
		res.Removed = append(res.Removed, "camp's VM ("+podman.MachineName+")")
	}
	dirs := []func() (string, error){project.StateRoot}
	if o.Purge {
		dirs = append(dirs, project.ConfigDir)
	}
	for _, dir := range dirs {
		d, err := dir()
		if err != nil {
			return res, err
		}
		if _, err := os.Stat(d); err != nil {
			continue
		}
		c.HostFreed += dirSize(d)
		if err := os.RemoveAll(d); err != nil {
			return res, err
		}
		res.Removed = append(res.Removed, d)
	}
	return res, nil
}
