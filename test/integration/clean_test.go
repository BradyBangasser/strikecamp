//go:build integration

package integration

import (
	"strings"
	"testing"

	"strikecamp/internal/flow"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/project"
)

// clean deletes projects that pass done's checks, keeps one with unsaved
// work (until --force), removes camp leftovers, and only camp's.
func TestClean(t *testing.T) {
	saved := newFixture(t)
	saved.pushAll()
	dirty := newFixture(t)
	dirty.pushAll()
	dirty.sh(`echo wip > unsaved.txt`)
	// A leftover: a labeled volume of a project that no longer exists.
	ghost := "camp-ghost" + randHex(3) + "-work"
	if err := podman.EnsureVolume(saved.ctx, ghost, "ghost"+randHex(2), podman.RoleWork); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if found, _ := podman.ListManaged(saved.ctx, podman.Volume); found[ghost] != "" {
			podman.Remove(saved.ctx, podman.Volume, ghost, found[ghost])
		}
	})

	// Dry run: reports, deletes nothing.
	res, err := flow.Clean(saved.ctx, flow.CleanOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !project.Exists(saved.name) || len(res.Deleted) != 1 || res.Deleted[0] != saved.name {
		t.Fatalf("dry run: %+v", res)
	}
	if found, _ := podman.ListManaged(saved.ctx, podman.Volume); found[ghost] == "" {
		t.Fatal("dry run removed the leftover")
	}

	res, err = flow.Clean(saved.ctx, flow.CleanOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if project.Exists(saved.name) || len(res.Deleted) != 1 {
		t.Errorf("saved project not deleted: %+v", res)
	}
	if left, _ := podman.ListOwned(saved.ctx, podman.Volume, saved.name); len(left) != 0 {
		t.Errorf("saved project's volumes left: %v", left)
	}
	why := strings.Join(res.Kept[dirty.name], "\n")
	if !project.Exists(dirty.name) || !strings.Contains(why, "unsaved.txt") {
		t.Errorf("dirty project not kept with a reason: %q", why)
	}
	if found, _ := podman.ListManaged(saved.ctx, podman.Volume); found[ghost] != "" {
		t.Error("leftover volume not removed")
	}
	if !strings.Contains(strings.Join(res.Leftovers, " "), ghost) || res.HostFreed <= 0 {
		t.Errorf("result: %+v", res)
	}
	t.Logf("freed %d bytes (podman %d, host %d)", res.Freed(), res.PodmanFreed, res.HostFreed)

	// --force deletes it anyway.
	if res, err = flow.Clean(saved.ctx, flow.CleanOptions{Force: true}); err != nil || project.Exists(dirty.name) {
		t.Fatalf("force: %v %+v", err, res)
	}
	if left, _ := podman.ListOwned(saved.ctx, podman.Volume, dirty.name); len(left) != 0 {
		t.Errorf("dirty project's volumes left: %v", left)
	}
}
