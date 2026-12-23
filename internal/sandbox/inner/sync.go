// Package inner is the camp command inside the dev container: it hands the
// project's working files to the host and asks the host's camp to run
// them. Everything here runs in the container, so the host trusts none of
// it (internal/flow/sync.go and agent.go check what comes out).
package inner

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// The sync protocol, over the stdio of a podman exec the host starts. The
// host sends ScanNow (or ScanNext: once something changed), the container
// answers with one Entry per line and an End line, the host with a JSON
// list of the entries it wants, and the container with their contents,
// each exactly Entry.Size bytes.
const (
	ScanNow  = "scan"
	ScanNext = "next"
	MaxLine  = 64 << 10
)

// Entry is a regular file of the working tree.
type Entry struct {
	Path string `json:"p,omitempty"`
	Size int64  `json:"s,omitempty"`
	Exec bool   `json:"x,omitempty"`
	Hash string `json:"h,omitempty"` // SHA-256, hex
	// On the last line only:
	End   bool `json:"end,omitempty"`
	Links int  `json:"links,omitempty"` // symlinks and submodules left out
}

// Poll is how often ScanNext looks for changes.
const Poll = 500 * time.Millisecond

type stat struct {
	mod  time.Time
	size int64
	mode fs.FileMode
}

type scanner struct {
	root   string
	hashes map[string]struct {
		st   stat
		hash string
	}
}

// Sync serves the protocol for the git work tree at root.
func Sync(root string, in io.Reader, out io.Writer) error {
	r, w := bufio.NewReader(in), bufio.NewWriterSize(out, 256<<10)
	sc := &scanner{root: root, hashes: map[string]struct {
		st   stat
		hash string
	}{}}
	var last map[string]stat
	lines := make(chan string)
	go func() { // so a wait for changes notices the host is gone
		defer close(lines)
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			lines <- line
		}
	}()
	for {
		line, ok := <-lines
		if !ok {
			return nil
		}
		files, links, err := sc.list()
		if err != nil {
			return err
		}
		if strings.TrimSpace(line) == ScanNext {
			for same(files, last) {
				select {
				case <-lines: // closed: nothing is sent during a wait
					return nil
				case <-time.After(Poll):
				}
				if files, links, err = sc.list(); err != nil {
					return err
				}
			}
		}
		last = files
		entries := sc.entries(files)
		enc := json.NewEncoder(w)
		for _, e := range entries {
			enc.Encode(e)
		}
		enc.Encode(Entry{End: true, Links: links})
		if err := w.Flush(); err != nil {
			return err
		}
		if line, ok = <-lines; !ok {
			return nil
		}
		var want []int
		if err := json.Unmarshal([]byte(line), &want); err != nil {
			return err
		}
		for _, i := range want {
			if i < 0 || i >= len(entries) {
				return errors.New("bad index")
			}
			if err := sc.send(w, entries[i]); err != nil {
				return err
			}
		}
		if err := w.Flush(); err != nil {
			return err
		}
	}
}

func same(a, b map[string]stat) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if o, ok := b[k]; !ok || !o.mod.Equal(v.mod) || o.size != v.size || o.mode != v.mode {
			return false
		}
	}
	return true
}

// list finds the tracked and untracked files git doesn't ignore, as they
// are on disk now.
func (s *scanner) list() (map[string]stat, int, error) {
	cmd := exec.Command("git", "ls-files", "-z", "--cached", "--others", "--exclude-standard")
	cmd.Dir = s.root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, 0, fmt.Errorf("git ls-files: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	files, links := map[string]stat{}, 0
	for _, p := range strings.Split(string(out), "\x00") {
		if p == "" {
			continue
		}
		fi, err := os.Lstat(filepath.Join(s.root, p))
		if err != nil {
			continue // deleted, not committed yet
		}
		if !fi.Mode().IsRegular() {
			links++
			continue
		}
		files[p] = stat{fi.ModTime(), fi.Size(), fi.Mode()}
	}
	return files, links, nil
}

func (s *scanner) entries(files map[string]stat) []Entry {
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	slices.Sort(paths)
	out := make([]Entry, 0, len(paths))
	for _, p := range paths {
		st := files[p]
		h, ok := s.hashes[p]
		if !ok || !h.st.mod.Equal(st.mod) || h.st.size != st.size {
			f, err := os.Open(filepath.Join(s.root, p))
			if err != nil {
				continue
			}
			sum := sha256.New()
			n, err := io.Copy(sum, f)
			f.Close()
			if err != nil {
				continue
			}
			st.size = n
			h.st, h.hash = st, hex.EncodeToString(sum.Sum(nil))
			s.hashes[p] = h
		}
		out = append(out, Entry{Path: p, Size: h.st.size, Exec: st.mode&0o111 != 0, Hash: h.hash})
	}
	return out
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

// send writes exactly e.Size bytes. If the file changed meanwhile the hash
// won't match, and the host asks again.
func (s *scanner) send(w io.Writer, e Entry) error {
	var r io.Reader = zeros{}
	if f, err := os.Open(filepath.Join(s.root, e.Path)); err == nil {
		defer f.Close()
		r = io.MultiReader(f, zeros{})
	}
	_, err := io.CopyN(w, r, e.Size)
	return err
}
