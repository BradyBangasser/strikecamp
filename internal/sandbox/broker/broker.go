// Package broker lets Claude Code in a container use your Claude login
// without having it. Serve runs in a container of its own on the project's
// network (as `camp _ai-serve`): it takes Claude Code's requests, puts the
// real credential on them and sends them to Anthropic, through the
// project's proxy like everything else. The project's containers get only
// a key that works here and nowhere else.
//
// What asks is hostile: it may use the login for model requests while the
// project is open, and nothing more. So only those endpoints are answered,
// only one upstream exists, and the credential never goes back.
package broker

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	Port     = "8787"
	BinPath  = "/camp-ai"
	EnvProxy = "CAMP_AI_PROXY"
	upstream = "https://api.anthropic.com"
	// loginFile is on the container's tmpfs: memory only, gone when it stops.
	loginFile = "/tmp/login"
	oauthBeta = "oauth-2025-04-20"
	maxBody   = 64 << 20
)

// Login is what the host hands over, on stdin (never in arguments or the
// container's environment, which inspect shows).
type Login struct {
	Key        string `json:"key"`        // what callers must present
	Credential string `json:"credential"` // the real one
	OAuth      bool   `json:"oauth"`      // a subscription token, not an API key
}

// Receive stores the login read from r (`camp _ai-login`).
func Receive(r io.Reader) error { return receive(r, loginFile) }

func receive(r io.Reader, path string) error {
	var l Login
	if err := json.NewDecoder(io.LimitReader(r, 64<<10)).Decode(&l); err != nil {
		return errors.New("bad login")
	}
	if len(l.Key) < 32 || l.Credential == "" {
		return errors.New("incomplete login")
	}
	b, _ := json.Marshal(l)
	f, err := os.CreateTemp(filepath.Dir(path), "login-") // 0600
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// Server is the broker; tests replace its fields.
type Server struct {
	Upstream  *url.URL
	Transport http.RoundTripper
	Login     func() (Login, error)
	Log       *log.Logger
}

// Serve runs the broker.
func Serve() error {
	proxy, err := url.Parse(os.Getenv(EnvProxy))
	if err != nil || proxy.Host == "" {
		return errors.New(EnvProxy + " isn't set")
	}
	up, _ := url.Parse(upstream)
	s := &Server{Upstream: up, Log: log.New(os.Stdout, "", log.LstdFlags),
		Transport: &http.Transport{Proxy: http.ProxyURL(proxy), ForceAttemptHTTP2: true, TLSHandshakeTimeout: 15 * time.Second,
			IdleConnTimeout: 90 * time.Second, DisableCompression: true},
		Login: func() (l Login, err error) {
			b, err := os.ReadFile(loginFile)
			if err == nil {
				err = json.Unmarshal(b, &l)
			}
			return l, err
		}}
	srv := &http.Server{Addr: ":" + Port, Handler: s, ReadHeaderTimeout: 10 * time.Second}
	return srv.ListenAndServe()
}

// allowed are the only requests passed on: model calls. Not the account,
// usage, file or key endpoints the same credential could reach.
func allowed(method, path string) bool {
	switch method {
	case http.MethodPost:
		return path == "/v1/messages" || path == "/v1/messages/count_tokens"
	case http.MethodGet:
		return path == "/v1/models"
	}
	return false
}

// passed are the request headers sent on; anything else a caller adds
// (cookies, other credentials) is dropped.
var passed = []string{"Accept", "Accept-Encoding", "Content-Type", "User-Agent", "Anthropic-Version", "Anthropic-Beta",
	"Anthropic-Dangerous-Direct-Browser-Access", "X-App"}

func passes(h string) bool {
	return slices.Contains(passed, h) || strings.HasPrefix(h, "X-Stainless-") || strings.HasPrefix(h, "X-Claude-Code-")
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l, err := s.Login()
	if err != nil || l.Key == "" || l.Credential == "" {
		fail(w, http.StatusServiceUnavailable, "camp has no Claude login here; open the project again")
		return
	}
	got := r.Header.Get("X-Api-Key")
	if b, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		got = b
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(l.Key)) != 1 {
		s.Log.Printf("DENY %s %q: wrong key", r.Method, r.URL.Path)
		fail(w, http.StatusUnauthorized, "not this project's key")
		return
	}
	if !allowed(r.Method, r.URL.Path) {
		s.Log.Printf("DENY %s %q", r.Method, r.URL.Path)
		fail(w, http.StatusNotFound, "camp passes on model requests only")
		return
	}
	s.Log.Printf("ALLOW %s %s", r.Method, r.URL.Path)
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	(&httputil.ReverseProxy{
		Transport:     s.Transport,
		FlushInterval: -1, // replies stream
		ErrorLog:      log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.Out.URL = &url.URL{Scheme: s.Upstream.Scheme, Host: s.Upstream.Host, Path: p.In.URL.Path, RawQuery: p.In.URL.RawQuery}
			p.Out.Host = s.Upstream.Host
			h := http.Header{}
			for k, v := range p.Out.Header {
				if passes(k) {
					h[k] = v
				}
			}
			if l.OAuth {
				h.Set("Authorization", "Bearer "+l.Credential)
				if !strings.Contains(strings.Join(h.Values("Anthropic-Beta"), ","), oauthBeta) {
					h.Add("Anthropic-Beta", oauthBeta)
				}
			} else {
				h.Set("X-Api-Key", l.Credential)
			}
			p.Out.Header = h
		},
		ModifyResponse: func(resp *http.Response) error {
			resp.Header.Del("Set-Cookie")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			s.Log.Printf("FAIL %v", err)
			fail(w, http.StatusBadGateway, "couldn't reach Anthropic through the project's proxy (is api.anthropic.com allowed?)")
		},
	}).ServeHTTP(w, r)
}

// fail answers in the API's error format, so Claude Code shows the text.
func fail(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": "camp_error", "message": "camp: " + msg}})
}
