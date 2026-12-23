package flow

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"strikecamp/internal/sandbox/inner"
)

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

// fakeSync answers rounds the way a (possibly hostile) container would.
func fakeSync(t *testing.T, y *syncer, rounds ...func(want []int, w io.Writer) string) {
	t.Helper()
	hr, cw := io.Pipe()
	cr, hw := io.Pipe()
	y.in, y.out, y.cmd = hw, bufio.NewReaderSize(hr, inner.MaxLine), &exec.Cmd{}
	y.cmd.Process, _ = os.FindProcess(os.Getpid()) // never killed: the test ends first
	go func() {
		r := bufio.NewReader(cr)
		for _, f := range rounds {
			r.ReadString('\n')
			io.WriteString(cw, f(nil, nil))
			line, err := r.ReadString('\n')
			if err != nil {
				return
			}
			var want []int
			json.Unmarshal([]byte(line), &want)
			f(want, cw)
		}
		cw.Close()
	}()
}

func manifest(es ...inner.Entry) string {
	var b strings.Builder
	for _, e := range es {
		j, _ := json.Marshal(e)
		b.Write(append(j, '\n'))
	}
	return b.String() + `{"end":true}` + "\n"
}

func files(kv ...string) func([]int, io.Writer) string {
	return func(want []int, w io.Writer) string {
		if w != nil {
			for _, i := range want {
				io.WriteString(w, kv[2*i+1])
			}
			return ""
		}
		var es []inner.Entry
		for i := 0; i < len(kv); i += 2 {
			es = append(es, inner.Entry{Path: kv[i], Size: int64(len(kv[i+1])), Hash: sum(kv[i+1])})
		}
		return manifest(es...)
	}
}

func TestSyncRounds(t *testing.T) {
	dir := t.TempDir()
	y, err := openSync(dir)
	if err != nil {
		t.Fatal(err)
	}
	fakeSync(t, y, files("a/b/c", "1", "d", "2"), files("a/b", "now a file", "d", "2"))
	if c, d, err := y.round(context.Background(), false); err != nil || len(c) != 2 || len(d) != 0 {
		t.Fatal(c, d, err)
	}
	id := y.treeID("")
	if c, d, err := y.round(context.Background(), false); err != nil || fmt.Sprint(c, d) != "[a/b] [a/b/c]" {
		t.Fatal(c, d, err)
	}
	if b, ok, err := y.ReadFile("a/b"); string(b) != "now a file" || !ok || err != nil || y.treeID("") == id {
		t.Errorf("%q %v %v", b, ok, err)
	}
	y.root.Close()
	// Reopened, it remembers; without its state (a crash) it starts over.
	if y, _ = openSync(dir); len(y.have) != 2 {
		t.Errorf("%v", y.have)
	}
	os.Remove(filepath.Join(dir, syncState))
	if y, _ = openSync(dir); len(y.have) != 0 {
		t.Errorf("%v", y.have)
	}
	if l, _ := os.ReadDir(filepath.Join(dir, syncFiles)); len(l) != 0 {
		t.Errorf("stale files: %v", l)
	}
}

func TestSyncHostile(t *testing.T) {
	ok := sum("x")
	for name, m := range map[string]string{
		"parent":      manifest(inner.Entry{Path: "../x", Size: 1, Hash: ok}),
		"inner dots":  manifest(inner.Entry{Path: "a/../../x", Size: 1, Hash: ok}),
		"absolute":    manifest(inner.Entry{Path: "/etc/x", Size: 1, Hash: ok}),
		"empty":       manifest(inner.Entry{Path: "", Size: 1, Hash: ok}),
		"git":         manifest(inner.Entry{Path: ".git/config", Size: 1, Hash: ok}),
		"nested git":  manifest(inner.Entry{Path: "a/.GIT/hooks/x", Size: 1, Hash: ok}),
		"control":     manifest(inner.Entry{Path: "a\x1b[2J", Size: 1, Hash: ok}),
		"newline":     manifest(inner.Entry{Path: "a\nb", Size: 1, Hash: ok}),
		"backslash":   manifest(inner.Entry{Path: `..\x`, Size: 1, Hash: ok}),
		"negative":    manifest(inner.Entry{Path: "x", Size: -1, Hash: ok}),
		"huge":        manifest(inner.Entry{Path: "x", Size: 1 << 40, Hash: ok}),
		"overflow":    manifest(inner.Entry{Path: "x", Size: 1<<63 - 1, Hash: ok}, inner.Entry{Path: "y", Size: 1<<63 - 1, Hash: ok}),
		"bad hash":    manifest(inner.Entry{Path: "x", Size: 1, Hash: "../../x"}),
		"twice":       manifest(inner.Entry{Path: "x", Size: 1, Hash: ok}, inner.Entry{Path: "x", Size: 1, Hash: ok}),
		"file as dir": manifest(inner.Entry{Path: "x", Size: 1, Hash: ok}, inner.Entry{Path: "x/y", Size: 1, Hash: ok}),
		"garbage":     "not json\n",
		"long line":   strings.Repeat("a", inner.MaxLine+10) + "\n",
		"cut off":     `{"p":"x"`,
	} {
		if es, _, err := readManifest(bufio.NewReaderSize(strings.NewReader(m), inner.MaxLine)); err == nil {
			t.Errorf("%s accepted: %v", name, es)
		}
	}
	var many strings.Builder
	for i := 0; i <= maxSyncFiles; i++ {
		fmt.Fprintf(&many, `{"p":"f%d","s":0,"h":"%s"}`+"\n", i, ok)
	}
	if _, _, err := readManifest(bufio.NewReaderSize(strings.NewReader(many.String()), inner.MaxLine)); err == nil {
		t.Error("too many files accepted")
	}
	// Contents that don't match what was announced are never stored.
	y, _ := openSync(t.TempDir())
	lie := func(want []int, w io.Writer) string {
		if w != nil {
			io.WriteString(w, "y")
			return ""
		}
		return manifest(inner.Entry{Path: "Containerfile", Size: 1, Hash: ok})
	}
	fakeSync(t, y, lie, lie, lie)
	if _, _, err := y.round(context.Background(), false); err == nil {
		t.Error("lying contents accepted")
	}
	if _, found, _ := y.ReadFile("Containerfile"); found {
		t.Error("stored")
	}
}

// The request channel: only known verbs, no reused IDs, a cap on how many
// at once, hangups cancel, garbage ends it.
func TestServeRequests(t *testing.T) {
	serve := func(lines ...string) (string, int32) {
		pr, pw := io.Pipe()
		var out bytes.Buffer
		var ran atomic.Int32
		done := make(chan struct{})
		go func() {
			defer close(done)
			serveRequests(context.Background(), pr, &out, func(ctx context.Context, r inner.Request, w io.Writer) int {
				ran.Add(1)
				if r.Verb == "run" {
					<-ctx.Done()
				}
				return 3
			})
		}()
		for _, l := range lines {
			io.WriteString(pw, l+"\n")
		}
		time.Sleep(50 * time.Millisecond)
		pw.Close()
		<-done
		return out.String(), ran.Load()
	}
	if o, n := serve(`{"id":1,"verb":"status"}`, `{"id":2,"verb":"run"}`, `{"id":2,"verb":"hangup"}`, `{"id":3,"verb":"status"}`); n != 3 || strings.Count(o, `"exit":3`) != 3 {
		t.Errorf("%d %s", n, o)
	}
	if o, n := serve(`{"id":1,"verb":"push"}`, `{"id":2,"verb":"../x"}`, `{"id":3,"verb":"exec","args":["rm"]}`); n != 0 || strings.Count(o, `"exit":1`) != 3 {
		t.Errorf("unknown verbs: %d %s", n, o)
	}
	var flood []string
	for i := 1; i <= maxRequests+3; i++ {
		flood = append(flood, fmt.Sprintf(`{"id":%d,"verb":"run"}`, i))
	}
	if o, n := serve(flood...); n != maxRequests || strings.Count(o, `"exit":1`) != 3 {
		t.Errorf("flood: %d %s", n, o)
	}
}
