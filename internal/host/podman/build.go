package podman

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"

	"strikecamp/internal/host/run"
)

// CachesPerProject reports whether a build's RUN --mount=type=cache folders
// can be kept apart per project. Podman keeps them under TMPDIR, which
// camp sets per project; a podman in a VM has its own TMPDIR, and Docker's
// classic builder has no cache mounts.
func CachesPerProject() bool { return engine == EnginePodman && !remote }

// Build runs a build ("build", ...) with its cache folders in cacheDir and
// its output going to out as it comes. cacheDir is created if needed and
// removed again if the build left nothing in it.
func Build(ctx context.Context, cacheDir string, out io.Writer, args ...string) error {
	cmd, err := Command(ctx, args...)
	if err != nil {
		return err
	}
	if CachesPerProject() {
		if err := os.MkdirAll(cacheDir, 0o700); err != nil {
			return err
		}
		defer os.Remove(cacheDir) // fails, as it should, unless empty
		if cmd.Env == nil {
			cmd.Env = os.Environ()
		}
		cmd.Env = append(cmd.Env, "TMPDIR="+cacheDir)
	}
	tail := &tailBuf{max: 4000}
	w := io.Writer(tail)
	if out != nil {
		w = io.MultiWriter(tail, out)
	}
	cmd.Stdout, cmd.Stderr = w, w
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return &run.Error{Name: "podman", Args: args, Stderr: tail.String(), Err: err}
	}
	return nil
}

type tailBuf struct {
	b   []byte
	max int
}

func (t *tailBuf) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > t.max {
		t.b = append([]byte(nil), t.b[len(t.b)-t.max:]...)
	}
	return len(p), nil
}

// String is the end of the output: what failed is there, not at the start.
func (t *tailBuf) String() string {
	s := strings.TrimSpace(string(t.b))
	if len(s) > 1900 {
		s = "..." + s[len(s)-1900:]
	}
	return s
}

// RemoveDir deletes a folder of camp's own. Builds write files as the
// container's other users, which the host sees as subordinate IDs you can't
// delete directly; Podman's user namespace can.
func RemoveDir(ctx context.Context, dir string) error {
	err := os.RemoveAll(dir)
	if err == nil || !errors.Is(err, os.ErrPermission) || !CachesPerProject() {
		return err
	}
	_, _, err = run.Run(ctx, run.Spec{Name: "podman", Args: []string{"unshare", "rm", "-rf", "--", dir}})
	return err
}
