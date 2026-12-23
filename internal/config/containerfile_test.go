package config

import (
	"slices"
	"strings"
	"testing"
)

func pinAll(img string) (string, error) { return img + "@pinned", nil }

func TestRewriteBuild(t *testing.T) {
	in := `# comment \
FROM node:22 AS build
WORKDIR /app
COPY package.json \
  # a comment
  package-lock.json ./
RUN --mount=type=cache,target=/root/.npm npm ci
RUN --mount=type=bind,from=alpine:3,source=/etc,target=/x true
COPY --chown=1:1 --from=busybox:1 /bin/busybox /b
FROM scratch
COPY --from=build /app /app
COPY --from=0 /app /app2
`
	out, err := RewriteBuild(in, Rewrite{Pin: pinAll, Labels: []string{"a=1", "b=2"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"FROM docker.io/library/node:22@pinned AS build\nLABEL a=1 b=2\n",
		"--mount=type=bind,from=docker.io/library/alpine:3@pinned,source=/etc",
		"--from=docker.io/library/busybox:1@pinned /bin",
		"FROM scratch\nLABEL a=1 b=2\n", "COPY --from=build /app", "COPY --from=0 /app", "--mount=type=cache,target=/root/.npm",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("lacks %q:\n%s", want, out)
		}
	}
	if out, err = RewriteBuild(in, Rewrite{Pin: pinAll, DropCaches: true}); err != nil || strings.Contains(out, "type=cache") || !strings.Contains(out, "npm ci") {
		t.Errorf("caches not dropped (%v):\n%s", err, out)
	}
	imgs, err := FromImages(in)
	if want := []string{"docker.io/library/node:22", "docker.io/library/alpine:3", "docker.io/library/busybox:1"}; err != nil || !slices.Equal(imgs, want) {
		t.Errorf("images %v %v", imgs, err)
	}
}

// Every way we know to reach another local image without it being seen.
func TestRewriteBuildRefuses(t *testing.T) {
	const img = "localhost/camp-other:abc"
	for name, body := range map[string]string{
		"copy from":           "COPY --from=" + img + " / /x",
		"add from":            "ADD --from=" + img + " / /x",
		"onbuild":             "ONBUILD COPY --from=" + img + " / /x",
		"mount from":          "RUN --mount=type=bind,from=" + img + ",target=/x true",
		"continued":           "COPY \\\n  --from=" + img + " / /x",
		"split flag":          "COPY --fr\\\nom=" + img + " / /x",
		"split image":         "COPY --from=localhost/camp-\\\nother:abc / /x",
		"split through note":  "COPY --chown=1 \\\n# note \\\n--from=" + img + " / /x",
		"variable":            "ARG I=" + img + "\nCOPY --from=$I / /x",
		"variable mount":      "ARG M=x\nRUN --mount=$M true",
		"escaped":             `COPY --fr\om=` + img + " / /x",
		"quoted":              `COPY "--from=` + img + `" / /x`,
		"quoted value":        `COPY --from="` + img + `" / /x`,
		"escape directive":    "# escape=`\nRUN true \\\nCOPY --from=" + img + " / /x",
		"heredoc fake stage":  "RUN <<EOF\nFROM scratch AS evil\nEOF\nCOPY --from=evil / /x",
		"heredoc backslash":   "RUN <<EOF\nx \\\nEOF\nCOPY --from=" + img + " / /x",
		"heredoc odd name":    "RUN <<'x\\'\nx\\\nCOPY --from=" + img + " / /x",
		"later stage":         "COPY --from=later / /x\nFROM scratch AS later",
		"number out of range": "COPY --from=7 / /x",
	} {
		pin := func(i string) (string, error) {
			if i == "docker.io/library/alpine:3" {
				return i, nil
			}
			return "", errNotApproved
		}
		if out, err := RewriteBuild("FROM alpine:3\n"+body+"\n", Rewrite{Pin: pin}); err == nil {
			t.Errorf("%s: accepted:\n%s", name, out)
		}
	}
}

type constErr string

func (e constErr) Error() string { return string(e) }

const errNotApproved = constErr("not approved")

func TestExposed(t *testing.T) {
	p, skip := Exposed("FROM a\nEXPOSE 1\nFROM b\nEXPOSE 80 3000/tcp\nexpose 3000 53/udp $P 1-9\n")
	if !slices.Equal(p, []int{80, 3000}) || !slices.Equal(skip, []string{"53/udp", "$P", "1-9"}) {
		t.Errorf("%v %v", p, skip)
	}
}

func TestLoadRun(t *testing.T) {
	run := func(files fakeRepo) (*Plan, error) { return LoadRun(files, "proj") }
	p, err := run(fakeRepo{"Containerfile": "FROM alpine:3\nEXPOSE 80 3000\nCMD x\n", ".devcontainer/devcontainer.json": `{"image":"x"}`})
	if err != nil || p.Source != "Containerfile" || p.Dev.Build.Context != "" || !slices.Equal(p.Dev.Ports, []Port{{8080, 80}, {3000, 3000}}) {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = run(fakeRepo{"compose.yaml": "services:\n  web:\n    build: .\n    ports: [\"8080:80\"]\n    command: [serve]\n  db:\n    image: postgres:16\n    volumes: [\"d:/var/lib/postgresql/data\", \"./seed:/seed:ro\"]\nvolumes:\n  d:\n",
		"Dockerfile.x": "", ".devcontainer/devcontainer.json": "{}"})
	if err == nil {
		t.Fatal("compose build without a Dockerfile accepted")
	}
	p, err = run(fakeRepo{"compose.yaml": "services:\n  web:\n    build: web\n    command: [serve]\n  db:\n    image: postgres:16\n    volumes: [\"d:/d\", \"./seed:/seed:ro\"]\nvolumes:\n  d:\n",
		"web/Dockerfile": "FROM alpine:3\n", "Dockerfile": "FROM alpine:3\n"})
	if err != nil || p.Dev.Name != "web" || p.Dev.Command[0] != "serve" || len(p.Services) != 1 || p.Services[0].Mounts[1].RepoPath != "seed" {
		t.Fatalf("%+v %v", p, err)
	}
	p, err = run(fakeRepo{".devcontainer/devcontainer.json": `{"build":{"dockerfile":"Dockerfile"},"forwardPorts":[8000]}`, ".devcontainer/Dockerfile": "FROM alpine:3\nEXPOSE 8000\n"})
	if err != nil || p.Dev.Build.Context != ".devcontainer" || len(p.Dev.Ports) != 1 {
		t.Fatalf("%+v %v", p, err)
	}
	for name, files := range map[string]fakeRepo{
		"nothing":    {"README": "x"},
		"image only": {".devcontainer/devcontainer.json": `{"image":"alpine:3"}`},
		"ambiguous":  {"compose.yaml": "services:\n  a: {image: x}\n  b: {image: y}\n"},
		"privileged": {"compose.yaml": "services:\n  app: {image: x, privileged: true}\n"},
		"host path":  {"compose.yaml": "services:\n  app: {image: x, volumes: [\"/etc:/e\"]}\n"},
		"local copy": {"Containerfile": "FROM alpine:3\nCOPY --from=localhost/me / /\n"},
	} {
		if p, err := run(files); err == nil {
			t.Errorf("%s accepted: %+v", name, p)
		}
	}
}
