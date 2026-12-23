package broker

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const key = "0123456789abcdef0123456789abcdef"

func setup(t *testing.T, oauth bool) (*httptest.Server, *[]*http.Request) {
	var seen []*http.Request
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r)
		w.Header().Set("Set-Cookie", "session=x")
		if r.URL.Path == "/v1/models" {
			http.Redirect(w, r, "https://elsewhere.example/", http.StatusFound)
			return
		}
		io.WriteString(w, "reply")
	}))
	t.Cleanup(up.Close)
	u, _ := url.Parse(up.URL)
	b := httptest.NewServer(&Server{Upstream: u, Transport: http.DefaultTransport, Log: log.New(io.Discard, "", 0),
		Login: func() (Login, error) { return Login{Key: key, Credential: "REAL", OAuth: oauth}, nil }})
	t.Cleanup(b.Close)
	return b, &seen
}

func do(t *testing.T, method, url string, h map[string]string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader("{}"))
	for k, v := range h {
		req.Header.Set(k, v)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

func TestSwapsCredential(t *testing.T) {
	b, seen := setup(t, true)
	resp, body := do(t, "POST", b.URL+"/v1/messages?beta=true", map[string]string{"Authorization": "Bearer " + key,
		"Anthropic-Beta": "foo-1", "Cookie": "a=b", "X-Api-Key": "other", "X-Forwarded-Host": "evil"})
	if resp.StatusCode != 200 || body != "reply" || resp.Header.Get("Set-Cookie") != "" {
		t.Fatalf("%d %q %v", resp.StatusCode, body, resp.Header)
	}
	r := (*seen)[0]
	if r.Header.Get("Authorization") != "Bearer REAL" || r.URL.RawQuery != "beta=true" ||
		strings.Join(r.Header.Values("Anthropic-Beta"), ",") != "foo-1,"+oauthBeta {
		t.Errorf("%v %v", r.URL, r.Header)
	}
	for _, h := range []string{"Cookie", "X-Api-Key", "X-Forwarded-Host", "X-Forwarded-For"} {
		if r.Header.Get(h) != "" {
			t.Errorf("%s passed on", h)
		}
	}
	b, seen = setup(t, false)
	do(t, "POST", b.URL+"/v1/messages", map[string]string{"X-Api-Key": key})
	if r := (*seen)[0]; r.Header.Get("X-Api-Key") != "REAL" || r.Header.Get("Authorization") != "" {
		t.Errorf("API key: %v", r.Header)
	}
}

func TestRefuses(t *testing.T) {
	b, seen := setup(t, true)
	good := map[string]string{"Authorization": "Bearer " + key}
	for _, c := range []struct {
		method, path string
		h            map[string]string
		code         int
	}{
		{"POST", "/v1/messages", nil, 401},
		{"POST", "/v1/messages", map[string]string{"Authorization": "Bearer REAL"}, 401},
		{"POST", "/v1/messages", map[string]string{"Authorization": key}, 401},
		{"GET", "/v1/messages", good, 404},
		{"POST", "/v1/files", good, 404},
		{"GET", "/api/oauth/profile", good, 404},
		{"POST", "/v1/messages/../files", good, 404},
		{"POST", "/v1/messages/%2e%2e/files", good, 404},
		{"POST", "//elsewhere.example/v1/messages", good, 404},
		{"POST", "/v1/messages/batches", good, 404},
	} {
		if resp, body := do(t, c.method, b.URL+c.path, c.h); resp.StatusCode != c.code || strings.Contains(body, "REAL") {
			t.Errorf("%s %s: %d %s", c.method, c.path, resp.StatusCode, body)
		}
	}
	if len(*seen) != 0 {
		t.Errorf("%d refused requests reached the upstream", len(*seen))
	}
	// A redirect goes back as it is; the credential doesn't follow it.
	if resp, _ := do(t, "GET", b.URL+"/v1/models", good); resp.StatusCode != 302 || len(*seen) != 1 {
		t.Errorf("redirect: %d, %d requests", resp.StatusCode, len(*seen))
	}
}

func TestReceive(t *testing.T) {
	p := filepath.Join(t.TempDir(), "login")
	for _, bad := range []string{"", "{}", `{"key":"short","credential":"x"}`, `{"key":"` + key + `"}`} {
		if receive(strings.NewReader(bad), p) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if err := receive(strings.NewReader(`{"key":"`+key+`","credential":"x","oauth":true}`), p); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(p); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", fi, err)
	}
}
