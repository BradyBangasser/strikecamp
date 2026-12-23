package flow

import (
	"archive/tar"
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"strikecamp/internal/config"
	"strikecamp/internal/host/podman"
	"strikecamp/internal/sandbox/inner"
	"strikecamp/internal/validate"
)

// What a container may hand over. Its working files are hostile data: the
// host stores regular files under checked names in a folder of camp's own
// and never runs or interprets them, except the run config, which the
// user approves (config.go).
const (
	maxSyncFiles = 50_000
	maxSyncFile  = 128 << 20
	maxSyncTotal = 512 << 20
	scanTimeout  = 2 * time.Minute
)

// syncer keeps a copy of the container's working files in dir/files.
type syncer struct {
	dir   string
	root  *os.Root
	have  map[string]inner.Entry
	links int // left out by the last round

	in  io.WriteCloser
	out *bufio.Reader
	cmd *exec.Cmd
}

const (
	syncFiles = "files"
	syncTmp   = "tmp"
	syncState = "state.json"
)

// openSync opens the host's copy, empty if there's none or the last sync
// didn't finish.
func openSync(dir string) (*syncer, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	y := &syncer{dir: dir, root: root, have: map[string]inner.Entry{}}
	if b, err := root.ReadFile(syncState); err != nil || json.Unmarshal(b, &y.have) != nil {
		y.have = map[string]inner.Entry{}
		if err := root.RemoveAll(syncFiles); err != nil {
			root.Close()
			return nil, err
		}
	}
	if err := root.MkdirAll(syncFiles, 0o755); err != nil {
		root.Close()
		return nil, err
	}
	return y, nil
}

// connect starts the container's side of the protocol as user.
func (y *syncer) connect(ctx context.Context, container string, user []string) error {
	args := append([]string{"exec", "-i", "--workdir", config.Workspace}, user...)
	cmd, err := podman.Command(ctx, append(args, container, inner.BinPath, "_sync")...)
	if err != nil {
		return err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	y.cmd, y.in, y.out = cmd, in, bufio.NewReaderSize(out, inner.MaxLine)
	return nil
}

// Close ends the container's side and the copy's use.
func (y *syncer) Close() {
	y.disconnect()
	y.root.Close()
}

func (y *syncer) disconnect() {
	if y.cmd != nil {
		y.in.Close()
		y.cmd.Process.Kill()
		y.cmd.Wait()
		y.cmd = nil
	}
}

var errChanged = errors.New("files changed while they were being copied")

// round brings the copy up to date and returns what changed. With wait it
// blocks until something does.
func (y *syncer) round(ctx context.Context, wait bool) (changed, deleted []string, err error) {
	for range 3 {
		var c, d []string
		c, d, err = y.once(ctx, wait)
		changed, deleted = append(changed, c...), append(deleted, d...)
		if !errors.Is(err, errChanged) {
			return changed, deleted, err
		}
		wait = false
	}
	return changed, deleted, err
}

func (y *syncer) once(ctx context.Context, wait bool) (changed, deleted []string, err error) {
	verb := inner.ScanNow
	if wait {
		verb = inner.ScanNext
	} else {
		// A container that stops answering can't hold camp up.
		t := time.AfterFunc(scanTimeout, func() { y.cmd.Process.Kill() })
		defer t.Stop()
	}
	if _, err := io.WriteString(y.in, verb+"\n"); err != nil {
		return nil, nil, fmt.Errorf("the container's camp isn't answering: %w", err)
	}
	entries, links, err := readManifest(y.out)
	if err != nil {
		return nil, nil, err
	}
	y.links = links
	var want []int
	next := make(map[string]inner.Entry, len(entries))
	for i, e := range entries {
		next[e.Path] = e
		if y.have[e.Path] != e {
			want = append(want, i)
		}
	}
	for p := range y.have {
		if _, ok := next[p]; !ok {
			deleted = append(deleted, p)
		}
	}
	slices.Sort(deleted)
	req, _ := json.Marshal(want)
	if want == nil {
		req = []byte("[]")
	}
	if _, err := y.in.Write(append(req, '\n')); err != nil {
		return nil, nil, err
	}
	if len(want) == 0 && len(deleted) == 0 {
		return nil, nil, nil
	}
	// Until the new state is written, the copy counts as unfinished.
	if err := y.root.Remove(syncState); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	for _, p := range deleted {
		if err := y.remove(p); err != nil {
			return nil, nil, err
		}
	}
	moved := false
	for _, i := range want {
		e := entries[i]
		ok, err := y.receive(e)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			moved = true
			continue
		}
		y.have[e.Path] = e
		changed = append(changed, e.Path)
	}
	b, _ := json.Marshal(y.have)
	if err := y.root.WriteFile(syncState, b, 0o600); err != nil {
		return nil, nil, err
	}
	if moved {
		return changed, deleted, errChanged
	}
	return changed, deleted, nil
}

func (y *syncer) remove(p string) error {
	delete(y.have, p)
	if err := y.root.Remove(path.Join(syncFiles, p)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for d := path.Dir(p); d != "."; d = path.Dir(d) {
		if y.root.Remove(path.Join(syncFiles, d)) != nil {
			break // not empty
		}
	}
	return nil
}

// receive stores one file's contents, and reports whether they are what
// the manifest said.
func (y *syncer) receive(e inner.Entry) (bool, error) {
	mode := os.FileMode(0o644)
	if e.Exec {
		mode = 0o755
	}
	y.root.Remove(syncTmp)
	f, err := y.root.OpenFile(syncTmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return false, err
	}
	h := sha256.New()
	_, err = io.CopyN(io.MultiWriter(f, h), y.out, e.Size)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, fmt.Errorf("copy %q: %w", e.Path, err)
	}
	if hex.EncodeToString(h.Sum(nil)) != e.Hash {
		return false, nil
	}
	to := path.Join(syncFiles, e.Path)
	if err := y.root.MkdirAll(path.Dir(to), 0o755); err != nil {
		return false, err
	}
	return true, y.root.Rename(syncTmp, to)
}

// readManifest reads and checks the container's list of files.
func readManifest(r *bufio.Reader) ([]inner.Entry, int, error) {
	var out []inner.Entry
	seen, dirs := map[string]bool{}, map[string]bool{}
	var total int64
	for {
		line, err := r.ReadSlice('\n')
		if err != nil {
			return nil, 0, fmt.Errorf("reading the container's list of files: %w", err)
		}
		var e inner.Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, 0, fmt.Errorf("bad list of files from the container: %w", err)
		}
		if e.End {
			for p := range dirs {
				if seen[p] {
					return nil, 0, fmt.Errorf("bad list of files: %q is a file and a folder", p)
				}
			}
			return out, max(0, min(e.Links, maxSyncFiles)), nil
		}
		if err := checkPath(e.Path); err != nil {
			return nil, 0, err
		}
		total += e.Size
		switch {
		case seen[e.Path]:
			return nil, 0, fmt.Errorf("bad list of files: %q twice", e.Path)
		case e.Size < 0 || !validate.IsHash256(e.Hash):
			return nil, 0, fmt.Errorf("bad list of files: %q", e.Path)
		case e.Size > maxSyncFile:
			return nil, 0, fmt.Errorf("%q is over %d MiB; add it to .gitignore", e.Path, maxSyncFile>>20)
		case total > maxSyncTotal:
			return nil, 0, fmt.Errorf("the working files are over %d MiB in all; add what the build doesn't need to .gitignore", maxSyncTotal>>20)
		case len(out) >= maxSyncFiles:
			return nil, 0, fmt.Errorf("over %d working files; add what the build doesn't need to .gitignore", maxSyncFiles)
		}
		seen[e.Path] = true
		for d := path.Dir(e.Path); d != "." && !dirs[d]; d = path.Dir(d) {
			dirs[d] = true
		}
		out = append(out, inner.Entry{Path: e.Path, Size: e.Size, Exec: e.Exec, Hash: e.Hash})
	}
}

// checkPath accepts clean relative paths only. .git is refused anywhere:
// a folder on the host must never look like a repo a container controls.
func checkPath(p string) error {
	if p == "" || len(p) > 1024 || !utf8.ValidString(p) || path.Clean(p) != p || !filepath.IsLocal(p) || strings.Contains(p, `\`) ||
		strings.ContainsFunc(p, unicode.IsControl) {
		return fmt.Errorf("can't copy a file named %q", clipTo(p, 100))
	}
	for _, part := range strings.Split(p, "/") {
		if strings.EqualFold(part, ".git") || len(part) > 255 {
			return fmt.Errorf("can't copy a file named %q", clipTo(p, 100))
		}
	}
	return nil
}

// ReadFile makes the copy a config.Repo.
func (y *syncer) ReadFile(p string) ([]byte, bool, error) {
	e, ok := y.have[p]
	if !ok {
		return nil, false, nil
	}
	if e.Size > config.MaxFile {
		return nil, true, fmt.Errorf("%s is too big", p)
	}
	b, err := y.root.ReadFile(path.Join(syncFiles, p))
	return b, true, err
}

// contextDir is dir's folder on the host, for a build context.
func (y *syncer) contextDir(dir string) (string, error) {
	d := path.Join(syncFiles, dir)
	if fi, err := y.root.Lstat(d); err != nil || !fi.IsDir() {
		return "", fmt.Errorf("no folder %q in the repo", dir)
	}
	return filepath.Join(y.dir, filepath.FromSlash(d)), nil
}

// under lists the files in dir ("" = all), or dir itself if it's a file.
func (y *syncer) under(dir string) []string {
	var out []string
	for p := range y.have {
		if dir == "" || p == dir || strings.HasPrefix(p, dir+"/") {
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out
}

// treeID identifies the contents of dir.
func (y *syncer) treeID(dir string) string {
	h := sha256.New()
	for _, p := range y.under(dir) {
		e := y.have[p]
		fmt.Fprintf(h, "%s\x00%v\x00%s\n", p, e.Exec, e.Hash)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// tarTo writes files to w as a tar archive, each named name(file).
func (y *syncer) tarTo(w io.Writer, files []string, name func(string) string) error {
	tw := tar.NewWriter(w)
	for _, p := range files {
		e := y.have[p]
		mode := int64(0o644)
		if e.Exec {
			mode = 0o755
		}
		f, err := y.root.Open(path.Join(syncFiles, p))
		if err != nil {
			return err
		}
		err = tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name(p), Size: e.Size, Mode: mode, ModTime: time.Now()})
		if err == nil {
			_, err = io.CopyN(tw, f, e.Size)
		}
		f.Close()
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// installInner puts the camp command into a dev container (or the VS Code
// sidecar). What's in the container afterwards is the container's to
// change: nothing on the host depends on it.
func installInner(ctx context.Context, container string) error {
	bin, err := staticBinary()
	if err != nil {
		return err
	}
	f, err := os.Open(bin)
	if err != nil {
		return err
	}
	defer f.Close()
	script := `mkdir -p "${1%/*}" "${2%/*}" && cat > "$1.new" && chmod 755 "$1.new" && mv -f "$1.new" "$1" &&
printf '#!/bin/sh\nexec %s _inner "$@"\n' "$1" > "$2" && chmod 755 "$2"`
	_, err = podman.RunInput(ctx, f, "exec", "-i", "--user", "0", container, "sh", "-c", script, "sh", inner.BinPath, inner.CommandPath)
	return err
}
