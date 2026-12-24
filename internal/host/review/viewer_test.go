//go:build linux

package review

import (
	"strings"
	"testing"
	"time"
)

const testDiff = `diff --git a/a.go b/a.go
--- a/a.go
+++ b/a.go
@@ -1,2 +1,2 @@
-old
+new
+++more
diff --git a/link b/link
deleted file mode 100644
--- a/link
+++ /dev/null
@@ -1 +0,0 @@
-x
diff --git a/link b/link
new file mode 120000
--- /dev/null
+++ b/link
@@ -0,0 +1 @@
+y
diff --git a/ci.yml b/.github/workflows/ci.yml
similarity index 100%
rename from ci.yml
rename to .github/workflows/ci.yml
`

func testFiles(t *testing.T) []File {
	t.Helper()
	changed := parseStatus("M\x00a.go\x00T\x00link\x00R100\x00ci.yml\x00.github/workflows/ci.yml\x00")
	files := splitFiles(changed, testDiff)
	if len(files) != 3 {
		t.Fatalf("%+v", files)
	}
	return files
}

func TestSplitFiles(t *testing.T) {
	f := testFiles(t)
	if !f[0].CI || f[0].Old != "ci.yml" || f[1].Name != "a.go" || f[1].Added != 2 || f[1].Removed != 1 {
		t.Errorf("%+v", f)
	}
	if f[2].Added != 1 || f[2].Removed != 1 || strings.Count(f[2].Patch, "diff --git") != 2 {
		t.Errorf("type change: %+v", f[2])
	}
	// A diff that doesn't match the file list is never split.
	for _, list := range []string{"M\x00a.go\x00", "M\x00a\x00M\x00b\x00M\x00c\x00M\x00d\x00M\x00e\x00"} {
		if got := splitFiles(parseStatus(list), testDiff); got != nil {
			t.Errorf("%q: %+v", list, got)
		}
	}
	if got := oneLine("a\n== Diff ==\x1b"); strings.ContainsAny(got, "\n\x1b") {
		t.Errorf("%q", got)
	}
}

func TestWrapKeepsEverything(t *testing.T) {
	for _, s := range []string{"", "abc", strings.Repeat(" ", 200) + "evil()", strings.Repeat("漢", 50)} {
		parts := wrap(s, 20)
		if strings.Join(parts, "") != s {
			t.Errorf("lost text of %q: %q", s, parts)
		}
		for _, p := range parts {
			w := 0
			for _, r := range p {
				w++
				if r >= 0x1100 {
					w++
				}
			}
			if w > 20 {
				t.Errorf("%d columns: %q", w, p)
			}
		}
	}
}

func TestViewer(t *testing.T) {
	m, s := openPTY(t)
	out := drain(m)
	term := NewTerminal(s, s)
	r := &Report{Branch: "main", Head: "Push to:  there\n", Log: "commit abc\n", Recap: "\n== Summary: 1 commit to main ==\n", Files: testFiles(t)}
	send := func(keys ...string) {
		go func() {
			for _, k := range keys {
				time.Sleep(50 * time.Millisecond)
				m.Write([]byte(k))
			}
		}()
	}
	for _, c := range []struct {
		name string
		keys []string
		want bool
	}{
		{"quit", []string{"q"}, false},
		{"ctrl-c in a file", []string{"j", "\r", "\x03"}, false},
		{"approve", []string{"a", "push\n"}, true},
		{"the word is still needed", []string{"a", "y\n", "\n", "q"}, false},
		{"back, then approve", []string{"a", "\n", "j", "\r", "n", "\x1b", "a", "push\n"}, true},
		{"push typed in the viewer does nothing", []string{"push\n", "q", "q"}, false},
	} {
		send(c.keys...)
		ok, err := term.Approve(r, "0123456789abcdef")
		if ok != c.want || err != nil {
			t.Errorf("%s: %v %v", c.name, ok, err)
		}
	}
	time.Sleep(50 * time.Millisecond)
	o := out.String()
	for _, want := range []string{"2 of 3 files viewed", "+new", "CI WORKFLOWS CHANGED", "\x1b[?1049l"} {
		if !strings.Contains(o, want) {
			t.Errorf("missing %q", want)
		}
	}
}
