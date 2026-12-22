package hostgit

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"strikecamp/internal/validate"
)

// Summary describes one commit of a repo for the open banner. Everything
// in it comes from repo content: callers sanitize before showing it.
type Summary struct {
	Files   int
	Lines   int
	Approx  bool // limits reached; counts are lower bounds
	Langs   []LangShare
	Top     []string // root entries, folders with a trailing /
	Dirs    []DirStat
	Commits []Commit
}

// DirStat describes a root folder: what's in it, all the way down.
type DirStat struct {
	Name  string // without the trailing /
	Files int
	Lines int
	Lang  string // most lines, "" if none counted
}

// LangShare is a language's share of the counted lines.
type LangShare struct {
	Name  string
	Lines int
}

// Commit is one log entry.
type Commit struct {
	Hash, Author, Subject string
	When                  time.Time
}

// Limits keep the summary quick on big repos.
const (
	sumMaxBlob  = 512 << 10
	sumMaxBytes = 64 << 20
	sumMaxFiles = 20000
)

var langByExt = map[string]string{
	".go": "Go", ".rs": "Rust", ".py": "Python", ".js": "JavaScript", ".mjs": "JavaScript", ".cjs": "JavaScript",
	".jsx": "JavaScript", ".ts": "TypeScript", ".tsx": "TypeScript", ".c": "C", ".h": "C", ".cc": "C++",
	".cpp": "C++", ".hpp": "C++", ".cxx": "C++", ".java": "Java", ".kt": "Kotlin", ".rb": "Ruby", ".php": "PHP",
	".cs": "C#", ".swift": "Swift", ".lua": "Lua", ".zig": "Zig", ".nix": "Nix", ".sh": "Shell", ".bash": "Shell",
	".zsh": "Shell", ".fish": "Shell", ".md": "Markdown", ".json": "JSON", ".yaml": "YAML", ".yml": "YAML",
	".toml": "TOML", ".html": "HTML", ".css": "CSS", ".scss": "CSS", ".sql": "SQL", ".vue": "Vue", ".svelte": "Svelte",
	".ex": "Elixir", ".exs": "Elixir", ".hs": "Haskell", ".ml": "OCaml", ".scala": "Scala", ".dart": "Dart", ".typ": "Typst",
	".tex": "TeX", ".r": "R", ".jl": "Julia", ".proto": "Protobuf", ".tf": "Terraform",
}

func language(p string) string {
	base := path.Base(p)
	switch base {
	case "Dockerfile", "Containerfile":
		return "Dockerfile"
	case "Makefile":
		return "Make"
	}
	return langByExt[strings.ToLower(path.Ext(base))]
}

// Summarize counts files and lines (by language) in commit rev and reads
// its last n commits. Binary and very large files aren't counted as lines.
func (g Repo) Summarize(ctx context.Context, rev string, n int) (*Summary, error) {
	if !validate.IsHash(rev) {
		return nil, fmt.Errorf("invalid commit %q", rev)
	}
	s := &Summary{}
	top, err := g.bytes(ctx, "ls-tree", "-z", rev)
	if err != nil {
		return nil, err
	}
	for _, e := range strings.Split(string(top), "\x00") {
		meta, name, ok := strings.Cut(e, "\t")
		if !ok {
			continue
		}
		if strings.Contains(meta, " tree ") {
			name += "/"
		}
		s.Top = append(s.Top, name)
	}
	sort.SliceStable(s.Top, func(i, j int) bool { // folders first
		return strings.HasSuffix(s.Top[i], "/") && !strings.HasSuffix(s.Top[j], "/")
	})
	all, err := g.bytes(ctx, "ls-tree", "-r", "-l", "-z", rev)
	if err != nil {
		return nil, err
	}
	type blob struct{ id, lang, dir string }
	dirs := map[string]*DirStat{}
	dirLangs := map[string]map[string]int{}
	topDir := func(name string) string {
		d, _, ok := strings.Cut(name, "/")
		if !ok {
			return ""
		}
		if dirs[d] == nil {
			dirs[d] = &DirStat{Name: d}
			dirLangs[d] = map[string]int{}
		}
		return d
	}
	var todo []blob
	var total int64
	for _, e := range strings.Split(string(all), "\x00") {
		meta, name, ok := strings.Cut(e, "\t")
		f := strings.Fields(meta)
		if !ok || len(f) != 4 || f[1] != "blob" {
			continue
		}
		s.Files++
		dir := topDir(name)
		if dir != "" {
			dirs[dir].Files++
		}
		size, _ := strconv.ParseInt(f[3], 10, 64)
		lang := language(name)
		switch {
		case lang == "" || size > sumMaxBlob:
		case total+size > sumMaxBytes || len(todo) >= sumMaxFiles:
			s.Approx = true
		default:
			todo = append(todo, blob{f[2], lang, dir})
			total += size
		}
	}
	counts := map[string]int{}
	if len(todo) > 0 {
		var in bytes.Buffer
		for _, b := range todo {
			in.WriteString(b.id + "\n")
		}
		cmd := exec.CommandContext(ctx, "git", g.argv([]string{"cat-file", "--batch"})...)
		cmd.Env, cmd.Stdin = localEnv(), &in
		out, err := cmd.StdoutPipe()
		if err != nil {
			return nil, err
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		r := bufio.NewReader(out)
		for _, b := range todo {
			head, err := r.ReadString('\n')
			if err != nil {
				break
			}
			f := strings.Fields(head)
			if len(f) != 3 {
				break
			}
			size, _ := strconv.Atoi(f[2])
			data := make([]byte, size+1) // content and its trailing newline
			if _, err := io.ReadFull(r, data); err != nil {
				break
			}
			data = data[:size]
			if bytes.IndexByte(data[:min(len(data), 8000)], 0) >= 0 {
				continue // binary
			}
			lines := bytes.Count(data, []byte{'\n'})
			if len(data) > 0 && data[len(data)-1] != '\n' {
				lines++
			}
			counts[b.lang] += lines
			s.Lines += lines
			if b.dir != "" {
				dirs[b.dir].Lines += lines
				dirLangs[b.dir][b.lang] += lines
			}
		}
		io.Copy(io.Discard, r)
		cmd.Wait()
	}
	for name, l := range counts {
		s.Langs = append(s.Langs, LangShare{Name: name, Lines: l})
	}
	sort.Slice(s.Langs, func(i, j int) bool {
		if s.Langs[i].Lines != s.Langs[j].Lines {
			return s.Langs[i].Lines > s.Langs[j].Lines
		}
		return s.Langs[i].Name < s.Langs[j].Name
	})
	for name, d := range dirs {
		best := 0
		for lang, l := range dirLangs[name] {
			if l > best || l == best && lang < d.Lang {
				d.Lang, best = lang, l
			}
		}
		s.Dirs = append(s.Dirs, *d)
	}
	// Biggest first (lines, then files), so a cut keeps what matters.
	sort.Slice(s.Dirs, func(i, j int) bool {
		a, b := s.Dirs[i], s.Dirs[j]
		if a.Lines != b.Lines {
			return a.Lines > b.Lines
		}
		if a.Files != b.Files {
			return a.Files > b.Files
		}
		return a.Name < b.Name
	})
	log, err := g.bytes(ctx, "log", "-z", fmt.Sprintf("-%d", n), "--no-show-signature", "--format=%h%x1f%ct%x1f%an%x1f%s", rev)
	if err != nil {
		return nil, err
	}
	for _, e := range strings.Split(string(log), "\x00") {
		f := strings.Split(strings.TrimSpace(e), "\x1f")
		if len(f) != 4 {
			continue
		}
		ts, _ := strconv.ParseInt(f[1], 10, 64)
		s.Commits = append(s.Commits, Commit{Hash: f[0], When: time.Unix(ts, 0), Author: f[2], Subject: f[3]})
	}
	return s, nil
}
