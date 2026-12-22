package podman

import (
	"strings"
	"testing"
)

func TestTranslateForDocker(t *testing.T) {
	cases := []struct{ in, want, passwd string }{
		{"run|--rm|--env-host=false|--http-proxy=false|--security-opt|no-new-privileges|--pull|never|img",
			"run|--rm|--security-opt|no-new-privileges|--pull|never|img", ""},
		{"create|--name|x|--userns|keep-id|--passwd-entry|me:*:1000:1000::/home/me:/bin/bash|img",
			"create|--name|x|--user|1000:1000|img", "me:*:1000:1000::/home/me:/bin/bash"},
		{"rm|--force|--time|5|x", "rm|--force|x", ""},
		{"volume|exists|v", "volume|inspect|v", ""},
		{"build|--network|n|--http-proxy=false|--pull=never|--layers=false|--no-cache|.", "build|--network|n|--no-cache|.", ""},
		{"run|--mount|type=volume,source=w,destination=/i,subpath=repo/db,ro=true|img",
			"run|--mount|type=volume,source=w,destination=/i,volume-subpath=repo/db,ro=true|img", ""},
		{"image|inspect|--format|{{index .Labels \"a\"}}|i", "image|inspect|--format|{{index .Config.Labels \"a\"}}|i", ""},
		{"container|inspect|--format|{{.ImageName}}|c", "container|inspect|--format|{{.Config.Image}}|c", ""},
		{"network|inspect|--format|{{range .Subnets}}{{.Subnet}}|{{end}}|n", "network|inspect|--format|{{range .IPAM.Config}}{{.Subnet}}|{{end}}|n", ""},
	}
	for _, c := range cases {
		got, pw := translate(strings.Split(c.in, "|"))
		if strings.Join(got, "|") != c.want || pw != c.passwd {
			t.Errorf("%s\n got  %q %q\n want %q %q", c.in, strings.Join(got, "|"), pw, c.want, c.passwd)
		}
	}
}

func TestDockerKeepsNoNewPrivileges(t *testing.T) {
	got, _ := translate(append([]string{"run"}, Hardening...))
	if !strings.Contains(strings.Join(got, " "), "no-new-privileges") {
		t.Errorf("hardening lost: %v", got)
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]int64{"1.5GB": 1_500_000_000, "512kB": 512_000, "0B": 0, "2.1GB (40%)": 2_100_000_000, "": 0} {
		if got := parseSize(in); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}

func TestDockerEnvIgnoresUserConfig(t *testing.T) {
	t.Setenv("DOCKER_CONFIG", "/home/me/.docker")
	t.Setenv("DOCKER_CONTEXT", "default")
	t.Setenv("DOCKER_HOST", "")
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/7")
	old := dockerConfig
	dockerConfig = t.TempDir()
	defer func() { dockerConfig = old }()
	env := strings.Join(dockerEnv(true), "\n")
	for _, want := range []string{"DOCKER_HOST=unix:///run/user/7/docker.sock", "DOCKER_CONFIG=" + dockerConfig, "DOCKER_BUILDKIT=0"} {
		if !strings.Contains(env, want) {
			t.Errorf("missing %s", want)
		}
	}
	if strings.Contains(env, "/home/me/.docker") || strings.Contains(env, "DOCKER_CONTEXT") {
		t.Error("user's docker config or context leaked")
	}
}

func TestFullDigestNames(t *testing.T) {
	got := fullDigestNames(`["buildpack-deps@sha256:ab","bitnami/x@sha256:cd","quay.io/a/b@sha256:ef","localhost/y@sha256:01"]`)
	want := `["docker.io/library/buildpack-deps@sha256:ab","docker.io/bitnami/x@sha256:cd","quay.io/a/b@sha256:ef","localhost/y@sha256:01"]` + "\n"
	if got != want {
		t.Errorf("%s", got)
	}
}

func TestHasEntry(t *testing.T) {
	passwd := []byte("root:x:0:0::/root:/bin/sh\nme:x:1000:1000::/home/me:/bin/sh\n")
	if !hasEntry(passwd, "me", "1000") || !hasEntry(passwd, "other", "1000") || hasEntry(passwd, "other", "1001") {
		t.Error("passwd")
	}
	if hasEntry([]byte("root:*::0:99999:7:::\n"), "me", "me") || !hasEntry([]byte("me:!::0:99999:7:::\n"), "me", "me") {
		t.Error("shadow")
	}
}

func TestParseListeners(t *testing.T) {
	// 127.0.0.1:18737 and 0.0.0.0:18738 listening; 0.0.0.0:22 not ours;
	// an established 0.0.0.0:18738 isn't a listener.
	table := `  sl  local_address rem_address   st
   0: 0100007F:4931 00000000:0000 0A 0
   1: 00000000:4932 00000000:0000 0A 0
   2: 00000000:0016 00000000:0000 0A 0
   3: 00000000:4932 0100007F:9999 01 0`
	got := parseListeners(table, map[int]bool{18737: true, 18738: true})
	if len(got) != 1 || got[0] != "0.0.0.0:18738" {
		t.Errorf("%v", got)
	}
	v6 := "h\n 0: 00000000000000000000000001000000:4931 x 0A\n 1: 00000000000000000000000000000000:4931 x 0A"
	if got := parseListeners(v6, map[int]bool{18737: true}); len(got) != 1 || got[0] != ":::18737" {
		t.Errorf("v6 %v", got)
	}
}
