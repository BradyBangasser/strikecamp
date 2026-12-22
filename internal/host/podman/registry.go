package podman

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// resolveDigest asks an image's registry (anonymously) for the digest a
// tag points to, so Apptainer pulls are pinned like Podman's.
func resolveDigest(ctx context.Context, ref string) (string, error) {
	host, repo, tag, err := splitRef(ref)
	if err != nil {
		return "", err
	}
	u := "https://" + host + "/v2/" + repo + "/manifests/" + url.PathEscape(tag)
	client := &http.Client{Timeout: 30 * time.Second}
	get := func(token string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Accept", strings.Join([]string{
			"application/vnd.oci.image.index.v1+json",
			"application/vnd.docker.distribution.manifest.list.v2+json",
			"application/vnd.oci.image.manifest.v1+json",
			"application/vnd.docker.distribution.manifest.v2+json"}, ", "))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		return client.Do(req)
	}
	resp, err := get("")
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		tok, err := anonToken(ctx, client, resp.Header.Get("WWW-Authenticate"))
		if err != nil {
			return "", fmt.Errorf("%s: %w", ref, err)
		}
		if resp, err = get(tok); err != nil {
			return "", err
		}
		resp.Body.Close()
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s: registry answered %s", ref, resp.Status)
	}
	d := resp.Header.Get("Docker-Content-Digest")
	if !digestRE.MatchString(d) {
		return "", fmt.Errorf("%s: registry gave no digest", ref)
	}
	return d, nil
}

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// splitRef: "fedora:45" -> registry-1.docker.io, library/fedora, 45.
func splitRef(ref string) (host, repo, tag string, err error) {
	name, tag := ref, "latest"
	if i := strings.LastIndex(ref, ":"); i > strings.LastIndex(ref, "/") {
		name, tag = ref[:i], ref[i+1:]
	}
	first, rest, ok := strings.Cut(name, "/")
	if !ok || !strings.ContainsAny(first, ".:") && first != "localhost" {
		first, rest = "docker.io", name
	}
	if first == "docker.io" {
		first = "registry-1.docker.io"
		if !strings.Contains(rest, "/") {
			rest = "library/" + rest
		}
	}
	if rest == "" || tag == "" || strings.ContainsAny(rest, " ?#") {
		return "", "", "", fmt.Errorf("bad image reference %q", ref)
	}
	return first, rest, tag, nil
}

// anonToken follows a Bearer challenge without credentials.
func anonToken(ctx context.Context, client *http.Client, challenge string) (string, error) {
	params := parseChallenge(challenge)
	realm := params["realm"]
	ru, err := url.Parse(realm)
	if err != nil || ru.Scheme != "https" {
		return "", fmt.Errorf("unexpected auth challenge %q", challenge)
	}
	q := ru.Query()
	for _, k := range []string{"service", "scope"} {
		if v := params[k]; v != "" {
			q.Set(k, v)
		}
	}
	ru.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ru.String(), nil)
	if err != nil {
		return "", err
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token: %s", resp.Status)
	}
	var raw map[string]any
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err := json.Unmarshal(body, &raw); err != nil {
		return "", err
	}
	if t, _ := raw["token"].(string); t != "" {
		return t, nil
	}
	t, _ := raw["access_token"].(string)
	return t, nil
}

// parseChallenge reads `Bearer realm="…",service="…",scope="…"`.
func parseChallenge(h string) map[string]string {
	out := map[string]string{}
	_, rest, _ := strings.Cut(h, " ")
	for _, part := range regexp.MustCompile(`(\w+)="([^"]*)"`).FindAllStringSubmatch(rest, -1) {
		out[part[1]] = part[2]
	}
	return out
}
