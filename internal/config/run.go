package config

import (
	"errors"
	"fmt"
	"path"
	"slices"
)

// App is the name of the container camp run follows.
const App = "app"

// ErrNoRun: the repo doesn't say how to run it.
var ErrNoRun = errors.New("nothing says how to run this project: add a Containerfile (or Dockerfile, or compose.yaml) at the top of the repo")

var (
	runFiles     = []string{"Containerfile", "Dockerfile"}
	composeFiles = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}
)

// LoadRun builds the plan for camp run from standard files at the repo's
// root: a compose file (first, since it usually builds the Dockerfile next
// to it), a Containerfile or Dockerfile (EXPOSE gives the ports, CMD the
// command), or else the image devcontainer.json builds.
// The app is plan.Dev; compose's other services are plan.Services.
func LoadRun(r Repo, project string) (*Plan, error) {
	for _, f := range composeFiles {
		data, ok, err := read(r, f)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		ps := &parser{r: r, project: project, plan: &Plan{Source: f}}
		services := map[string]map[string]any{}
		volumes := map[string]bool{}
		ps.parseComposeFile(f, "", data, services, volumes)
		app := appService(services)
		if app == "" && len(ps.errs) == 0 {
			ps.fail("%s: can't tell which service is the app; name it %q", f, App)
		}
		for _, name := range sortedKeys(services) {
			c := ps.composeService("", name, services[name], volumes, false)
			if name == app {
				ps.plan.Dev = c
			} else {
				ps.plan.Services = append(ps.plan.Services, c)
			}
		}
		return ps.finish(f)
	}
	for _, f := range runFiles {
		if _, ok, err := read(r, f); err != nil {
			return nil, err
		} else if ok {
			ps := &parser{r: r, project: project, plan: &Plan{Source: f}}
			ps.plan.Dev = Container{Name: App, Build: ps.build(f, "", ".", f, nil, "")}
			ps.expose()
			return ps.finish(f)
		}
	}
	dc, err := Load(r, project, "")
	if err != nil {
		return nil, err
	}
	if dc.Dev.Build == nil {
		return nil, ErrNoRun
	}
	ps := &parser{r: r, project: project, plan: &Plan{Source: dc.Source}}
	ps.plan.Dev = Container{Name: App, Build: dc.Dev.Build, Env: dc.Dev.Env, Ports: dc.Dev.Ports, User: dc.Dev.User}
	ps.plan.Services = dc.Services
	ps.expose()
	ps.note("no Containerfile at the top of the repo, so this runs the image %s builds", dc.Source)
	return ps.finish(dc.Source)
}

// appService picks the service camp run follows: the one named app, the
// only one that's built from the repo, or the only one.
func appService(services map[string]map[string]any) string {
	if _, ok := services[App]; ok {
		return App
	}
	var built []string
	for _, n := range sortedKeys(services) {
		if services[n]["build"] != nil {
			built = append(built, n)
		}
	}
	if len(built) == 0 && len(services) == 1 {
		return sortedKeys(services)[0]
	}
	if len(built) == 1 {
		return built[0]
	}
	return ""
}

// expose publishes the ports the app's Dockerfile EXPOSEs.
func (ps *parser) expose() {
	b := ps.plan.Dev.Build
	if b == nil {
		return
	}
	ports, skipped := Exposed(b.Text)
	for _, p := range ports {
		host := p
		if p < 1024 { // a rootless engine can't publish on these
			host = p + 8000
		}
		if !slices.ContainsFunc(ps.plan.Dev.Ports, func(x Port) bool { return x.Container == p }) {
			addPort(&ps.plan.Dev, Port{Host: host, Container: p})
		}
	}
	for _, s := range skipped {
		ps.note("%s: EXPOSE %s ignored (only plain TCP ports)", path.Base(b.Dockerfile), s)
	}
}

func (ps *parser) finish(src string) (*Plan, error) {
	if len(ps.errs) == 0 {
		ps.validatePlan()
	}
	if len(ps.errs) > 0 {
		return nil, fmt.Errorf("%s: %w", src, &Refused{Reasons: ps.errs})
	}
	return ps.plan, nil
}
