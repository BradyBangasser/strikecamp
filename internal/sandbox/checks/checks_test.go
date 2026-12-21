package checks

import (
	"strconv"
	"strings"
	"testing"
)

func TestParseSectionsRejectsMalformed(t *testing.T) {
	for _, in := range []string{"garbage", "@@a 0 99\nshort", "@@a 0 1\nx@@a 0 1\ny", "@@a x 1\nx"} {
		if _, err := ParseSections([]byte(in)); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
	s, err := ParseSections([]byte("@@a 0 3\nx\ny@@b 1 0\n"))
	if err != nil || string(s["a"].data) != "x\ny" || s["b"].rc != 1 {
		t.Fatalf("%v %+v", err, s)
	}
}

func sec(name string, rc int, data string) string {
	return "@@" + name + " " + strconv.Itoa(rc) + " " + strconv.Itoa(len(data)) + "\n" + data
}

const h1 = "0123456789abcdef0123456789abcdef01234567"

func cleanReport() map[string]string {
	return map[string]string{
		"entries":  "repo\x00",
		"repotype": "directory\ndirectory\n",
		"flags":    "",
		"status":   "",
		"lsfiles":  "H a.txt\x00",
		"stage":    "100644 " + h1 + " 0\ta.txt\x00",
		"refs":     h1 + " refs/heads/main\n",
		"head":     h1 + "\n",
		"fresh":    "",
	}
}

func report(m map[string]string, rc map[string]int) []byte {
	var b strings.Builder
	for _, k := range []string{"entries", "repotype", "flags", "status", "lsfiles", "stage", "refs", "head", "fresh"} {
		if v, ok := m[k]; ok {
			b.WriteString(sec(k, rc[k], v))
		}
	}
	return []byte(b.String())
}

func evalReport(t *testing.T, m map[string]string, rc map[string]int) (*Report, error) {
	t.Helper()
	s, err := ParseSections(report(m, rc))
	if err != nil {
		t.Fatal(err)
	}
	return Evaluate(s, false)
}

func TestEvaluateWorkClean(t *testing.T) {
	rep, err := evalReport(t, cleanReport(), nil)
	if err != nil || len(rep.Problems) != 0 || len(rep.Refs) != 2 {
		t.Fatalf("%v %+v", err, rep)
	}
}

func TestEvaluateWorkUnclearRefuses(t *testing.T) {
	cases := map[string]func(m map[string]string, rc map[string]int){
		"missing status": func(m map[string]string, rc map[string]int) { delete(m, "status") },
		"status failed":  func(m map[string]string, rc map[string]int) { rc["status"] = 128 },
		"fresh failed":   func(m map[string]string, rc map[string]int) { rc["fresh"] = 3 },
		"gitfile":        func(m map[string]string, rc map[string]int) { m["repotype"] = "directory\nregular file\n" },
		"alternates":     func(m map[string]string, rc map[string]int) { m["flags"] = "objects/info/alternates\n" },
		"submodule":      func(m map[string]string, rc map[string]int) { m["stage"] = "160000 " + h1 + " 0\tsub\x00" },
		"bad ref":        func(m map[string]string, rc map[string]int) { m["refs"] = "zz refs/heads/x\n" },
		"bad status":     func(m map[string]string, rc map[string]int) { m["status"] = "x\x00" },
	}
	for name, mut := range cases {
		m, rc := cleanReport(), map[string]int{}
		mut(m, rc)
		if _, err := evalReport(t, m, rc); err == nil {
			t.Errorf("%s: expected refusal", name)
		}
	}
}

func TestEvaluateWorkFindsLosses(t *testing.T) {
	cases := map[string]struct {
		key, val, want string
	}{
		"untracked": {"status", "?? new.txt\x00", "untracked"},
		"ignored":   {"status", "!! build/\x00", "ignored"},
		"modified":  {"status", " M a.txt\x00", "uncommitted"},
		"renamed":   {"status", "R  b.txt\x00a.txt\x00", "uncommitted"},
		"stash":     {"refs", h1 + " refs/heads/main\n" + h1 + " refs/stash\n", "stash"},
		"hidden":    {"lsfiles", "h a.txt\x00", "hidden"},
		"skip":      {"lsfiles", "S a.txt\x00", "hidden"},
		"content":   {"fresh", " M a.txt\x00", "by content"},
		"extra":     {"entries", "repo\x00notes.txt\x00", "outside the repo"},
	}
	for name, c := range cases {
		m := cleanReport()
		m[c.key] = c.val
		rep, err := evalReport(t, m, nil)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if !strings.Contains(strings.Join(rep.Problems.Messages(), "\n"), c.want) {
			t.Errorf("%s: problems %q lack %q", name, rep.Problems.Messages(), c.want)
		}
	}
}
