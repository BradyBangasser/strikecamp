package config

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// FromImages lists the external images a Dockerfile uses: FROM lines,
// COPY --from and RUN --mount from=.
func FromImages(dockerfile string) ([]string, error) {
	var out []string
	_, err := RewriteBuild(dockerfile, Rewrite{Pin: func(img string) (string, error) {
		if !slices.Contains(out, img) {
			out = append(out, img)
		}
		return img, nil
	}})
	return out, err
}

// RewriteFrom replaces each external image with pin(image).
func RewriteFrom(dockerfile string, pin func(string) (string, error)) (string, error) {
	return RewriteBuild(dockerfile, Rewrite{Pin: pin})
}

// Rewrite is what RewriteBuild changes in a Dockerfile.
type Rewrite struct {
	// Pin maps every external image to what the build may use. Its error
	// (an image that isn't approved, a local one) fails the build.
	Pin func(image string) (string, error)
	// Labels are set right after each external FROM. Every layer after it
	// has them, so the layer cache of a build never matches a layer of a
	// build with other labels: another project's.
	Labels []string
	// DropCaches removes RUN --mount=type=cache, for engines whose caches
	// camp can't keep apart per project.
	DropCaches bool
}

var (
	contRE     = regexp.MustCompile(`\\[ \t]*$`)
	escapeRE   = regexp.MustCompile(`(?i)^\s*#\s*escape\s*=\s*(\S*)`)
	heredocRE  = regexp.MustCompile(`<<-?(\S*)`)
	hereNameRE = regexp.MustCompile(`^(?:([A-Za-z_][A-Za-z0-9_]*)|"([A-Za-z_][A-Za-z0-9_]*)"|'([A-Za-z_][A-Za-z0-9_]*)')`)
)

// RewriteBuild applies rw to a Dockerfile. The builder has its own parser,
// so anything this one could read differently (another escape character,
// quoted or escaped flags, an image name split across lines, a FROM inside
// a here-document) is refused rather than guessed at.
func RewriteBuild(dockerfile string, rw Rewrite) (string, error) {
	r := &rewriter{Rewrite: rw, lines: strings.Split(strings.ReplaceAll(dockerfile, "\r\n", "\n"), "\n"), stages: map[string]bool{}}
	var here []string // open here-document delimiters
	for i := 0; i < len(r.lines); i++ {
		line := r.lines[i]
		if len(here) > 0 {
			if strings.TrimLeft(line, "\t") == here[0] {
				here = here[1:]
				continue
			}
			if f := strings.Fields(line); len(f) > 0 && strings.EqualFold(f[0], "FROM") {
				return "", errors.New("FROM inside a here-document isn't supported")
			}
			// Not skipped: checked as if it were an instruction.
			if err := r.instruction(i, i, line); err != nil {
				return "", err
			}
			continue
		}
		if m := escapeRE.FindStringSubmatch(line); m != nil && m[1] != `\` {
			return "", errors.New(`the escape directive isn't supported (only \)`)
		}
		if t := strings.TrimSpace(line); t == "" || t[0] == '#' {
			continue
		}
		// Join continued lines as the builder does: comments and empty
		// lines between them are dropped.
		start, text := i, line
		for contRE.MatchString(text) {
			text = contRE.ReplaceAllString(text, "")
			i++
			for i < len(r.lines) && (strings.TrimSpace(r.lines[i]) == "" || strings.HasPrefix(strings.TrimSpace(r.lines[i]), "#")) {
				i++
			}
			if i >= len(r.lines) {
				i = len(r.lines) - 1
				break
			}
			text += r.lines[i]
		}
		if err := r.instruction(start, i, text); err != nil {
			return "", err
		}
		for _, m := range heredocRE.FindAllStringSubmatch(strings.ReplaceAll(text, "<<<", ""), -1) {
			n := hereNameRE.FindStringSubmatch(m[1])
			if n == nil {
				return "", fmt.Errorf("unsupported here-document %q", m[0])
			}
			here = append(here, n[1]+n[2]+n[3])
		}
	}
	return strings.Join(r.lines, "\n"), nil
}

type rewriter struct {
	Rewrite
	lines  []string
	stages map[string]bool // names of the stages so far
	count  int
}

// instruction checks and rewrites one instruction, whose text is lines
// from..to joined.
func (r *rewriter) instruction(from, to int, text string) error {
	f := strings.Fields(text)
	for len(f) > 0 && strings.EqualFold(f[0], "ONBUILD") {
		f = f[1:]
	}
	if len(f) == 0 {
		return nil
	}
	switch strings.ToUpper(f[0]) {
	case "FROM":
		return r.from(from, to, text)
	case "COPY", "ADD", "RUN":
	default:
		return nil
	}
	for _, flag := range f[1:] {
		if !strings.HasPrefix(flag, "-") && !strings.HasPrefix(flag, `\`) && !strings.HasPrefix(flag, `"`) && !strings.HasPrefix(flag, "'") {
			break
		}
		if !strings.HasPrefix(flag, "--") {
			if strings.Contains(flag, "from") || strings.Contains(flag, "mount") {
				return fmt.Errorf("%s: quoted or escaped flags aren't supported: %s", f[0], flag)
			}
			break
		}
		if strings.ContainsAny(flag, "\\\"'") {
			return fmt.Errorf("%s: quoted or escaped flags aren't supported: %s", f[0], flag)
		}
		name, val, _ := strings.Cut(flag[2:], "=")
		switch strings.ToLower(name) {
		case "from":
			if err := r.image(from, to, "--"+name+"=", val); err != nil {
				return err
			}
		case "mount":
			if err := r.mount(from, to, flag, val); err != nil {
				return err
			}
		}
	}
	return nil
}

// mount handles RUN --mount: pins from=, and drops caches if asked.
func (r *rewriter) mount(from, to int, flag, val string) error {
	if strings.Contains(val, "$") {
		return fmt.Errorf("RUN %s: variables in --mount aren't supported", flag)
	}
	cache := false
	for _, kv := range strings.Split(val, ",") {
		k, v, _ := strings.Cut(kv, "=")
		cache = cache || strings.EqualFold(k, "type") && strings.EqualFold(v, "cache")
		if strings.EqualFold(k, "from") {
			if err := r.image(from, to, k+"=", v); err != nil {
				return err
			}
		}
	}
	if cache && r.DropCaches {
		for i := from; i <= to; i++ {
			// The flag may just have been rewritten: match by its fields.
			for _, w := range strings.Fields(r.lines[i]) {
				if strings.HasPrefix(strings.ToLower(w), "--mount=") && strings.Contains(strings.ToLower(w), "type=cache") {
					r.lines[i] = strings.Replace(r.lines[i], w, "", 1)
					return nil
				}
			}
		}
		return fmt.Errorf("RUN %s: a flag split across lines isn't supported", flag)
	}
	return nil
}

// image pins the image after key (--from= or from=) unless it names an
// earlier stage, by name or number.
func (r *rewriter) image(from, to int, key, img string) error {
	if n, err := strconv.Atoi(img); err == nil && n >= 0 && n < r.count || r.stages[strings.ToLower(img)] {
		return nil
	}
	pinned, err := r.pin(img)
	if err != nil {
		return err
	}
	re := regexp.MustCompile(regexp.QuoteMeta(key+img) + `($|[\s,\\])`)
	for i := from; i <= to; i++ {
		if loc := re.FindStringIndex(r.lines[i]); loc != nil {
			r.lines[i] = r.lines[i][:loc[0]] + key + pinned + r.lines[i][loc[0]+len(key+img):]
			return nil
		}
	}
	return fmt.Errorf("%s%s: an image name split across lines isn't supported", key, img)
}

func (r *rewriter) pin(img string) (string, error) {
	if img == "" {
		return "", errors.New("empty image name")
	}
	if strings.Contains(img, "$") {
		return "", fmt.Errorf("%s: variables in image names aren't supported", img)
	}
	norm, err := NormalizeImage(img)
	if err != nil {
		return "", err
	}
	return r.Pin(norm)
}

func (r *rewriter) from(from, to int, text string) error {
	if from != to || contRE.MatchString(r.lines[from]) {
		return errors.New("FROM lines can't continue onto the next line")
	}
	f := strings.Fields(text)
	if !strings.EqualFold(f[0], "FROM") {
		return errors.New("ONBUILD FROM isn't supported")
	}
	j := 1
	for j < len(f) && strings.HasPrefix(f[j], "--") {
		j++
	}
	if j == len(f) {
		return errors.New("empty FROM line")
	}
	img := f[j]
	earlier := r.stages[strings.ToLower(img)]
	if j+2 < len(f) && strings.EqualFold(f[j+1], "AS") {
		r.stages[strings.ToLower(f[j+2])] = true
	}
	r.count++
	if earlier {
		return nil
	}
	if strings.Contains(img, "$") {
		return fmt.Errorf("FROM %s: variables in FROM aren't supported", img)
	}
	if img != "scratch" {
		pinned, err := r.pin(img)
		if err != nil {
			return fmt.Errorf("FROM %s: %w", img, err)
		}
		f[j] = pinned
		r.lines[from] = strings.Join(f, " ")
	}
	if len(r.Labels) > 0 {
		r.lines[from] += "\nLABEL " + strings.Join(r.Labels, " ")
	}
	return nil
}

// Exposed lists the ports a Dockerfile's last stage EXPOSEs. Ports given
// as variables or ranges are returned as skipped.
func Exposed(dockerfile string) (ports []int, skipped []string) {
	for _, line := range strings.Split(dockerfile, "\n") {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		switch strings.ToUpper(f[0]) {
		case "FROM":
			ports, skipped = nil, nil
		case "EXPOSE":
			for _, p := range f[1:] {
				if strings.HasPrefix(p, "#") {
					break
				}
				n, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(p), "/tcp"))
				if err != nil || n < 1 || n > 65535 {
					skipped = append(skipped, p)
				} else if !slices.Contains(ports, n) {
					ports = append(ports, n)
				}
			}
		}
	}
	return ports, skipped
}
