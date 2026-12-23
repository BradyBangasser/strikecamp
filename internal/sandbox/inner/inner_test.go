package inner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestParse(t *testing.T) {
	r, err := parse([]string{"run", "--live", "--", "npm", "test", "--", "-x"})
	if err != nil || !r.Live || !slices.Equal(r.Args, []string{"npm", "test", "--", "-x"}) {
		t.Errorf("%+v %v", r, err)
	}
	for _, bad := range [][]string{{"push"}, {"run", "npm"}, {"stop", "x"}, {"hangup"}} {
		if _, err := parse(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

// A request reaches the host side and its output and exit status come back;
// a client that closes its side is reported, and still gets the last output.
func TestAgent(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "d", "sock")
	hr, aw := io.Pipe()
	ar, hw := io.Pipe()
	go Agent(sock, ar, aw)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	type res struct {
		code int
		out  string
	}
	done := make(chan res, 1)
	go func() {
		var b bytes.Buffer
		code, _ := ask(sock, Request{Verb: "run", Args: []string{"x"}}, &b)
		done <- res{code, b.String()}
	}()
	lines := bufio.NewScanner(hr)
	lines.Scan()
	var req Request
	json.Unmarshal(lines.Bytes(), &req)
	if req.Verb != "run" || req.ID != 1 || len(req.Args) != 1 {
		t.Fatalf("%+v", req)
	}
	seven := 7
	enc := json.NewEncoder(hw)
	enc.Encode(Reply{ID: 1, Out: []byte("hi\n")})
	enc.Encode(Reply{ID: 1, Exit: &seven})
	if r := <-done; r.code != 7 || r.out != "hi\n" {
		t.Errorf("%+v", r)
	}
}

func TestSync(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	w := func(p, s string) {
		os.MkdirAll(filepath.Dir(filepath.Join(root, p)), 0o755)
		os.WriteFile(filepath.Join(root, p), []byte(s), 0o644)
	}
	w(".gitignore", "node_modules\n.env\n")
	w("node_modules/x/i.js", "x")
	w(".env", "SECRET=1")
	w("src/a.txt", "aaa")
	os.Symlink("/etc/passwd", filepath.Join(root, "link"))
	hr, cw := io.Pipe()
	cr, hw := io.Pipe()
	go Sync(root, cr, cw)
	r := bufio.NewReader(hr)
	round := func(cmd string) (paths []string, links int, body string) {
		io.WriteString(hw, cmd+"\n")
		var es []Entry
		for {
			l, err := r.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			var e Entry
			json.Unmarshal([]byte(l), &e)
			if e.End {
				links = e.Links
				break
			}
			es = append(es, e)
			paths = append(paths, e.Path)
		}
		i := slices.Index(paths, "src/a.txt")
		b, _ := json.Marshal([]int{i})
		hw.Write(append(b, '\n'))
		buf := make([]byte, es[i].Size)
		io.ReadFull(r, buf)
		return paths, links, string(buf)
	}
	paths, links, body := round(ScanNow)
	if strings.Join(paths, " ") != ".gitignore src/a.txt" || links != 1 || body != "aaa" {
		t.Fatalf("%v %d %q", paths, links, body)
	}
	go func() { time.Sleep(700 * time.Millisecond); w("src/a.txt", "changed") }()
	start := time.Now()
	if _, _, body = round(ScanNext); body != "changed" || time.Since(start) < 600*time.Millisecond {
		t.Errorf("watch: %q after %v", body, time.Since(start))
	}
}
