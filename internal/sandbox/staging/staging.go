// Package staging is the per-project git server. Serve runs inside the
// staging container (as `camp _staging-serve`); it serves exactly one bare
// repo over git smart HTTP and requires the project token, of which the
// container is given only the SHA-256.
package staging

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/cgi"
	"os"
	"os/exec"
	"strikecamp/internal/sandbox/relay"
	"strings"
	"time"

	"strikecamp/internal/validate"
)

// Container layout and environment.
const (
	Port      = "8080"
	Root      = "/srv"             // the staging volume
	RepoPath  = "/srv/repo.git"    // the one repo served
	BinPath   = "/srv/camp-server" // where the camp binary is copied
	EnvToken  = "CAMP_TOKEN_SHA256"
	EnvBranch = "CAMP_BRANCH"
)

// TokenHash is what the staging container gets instead of the token.
func TokenHash(tok string) string {
	h := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(h[:])
}

// ContainerURL is how a container on the project network reaches staging.
// The token is the one credential a container is allowed: it only grants
// access to this project's staging repo.
func ContainerURL(stagingName, tok string) string {
	return "http://camp:" + tok + "@" + stagingName + ":" + Port + "/repo.git"
}

// Serve runs the staging server. It never returns unless the server fails.
func Serve() error {
	want, err := hex.DecodeString(os.Getenv(EnvToken))
	if err != nil || len(want) != sha256.Size {
		return errors.New(EnvToken + " missing or invalid")
	}
	branch := os.Getenv(EnvBranch)
	if err := validate.Branch(branch); err != nil {
		return err
	}
	gitEnv := []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/tmp", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}
	if _, err := os.Stat(RepoPath); errors.Is(err, os.ErrNotExist) {
		for _, args := range [][]string{
			{"init", "--quiet", "--bare", "--initial-branch=" + branch, RepoPath},
			{"--git-dir=" + RepoPath, "config", "http.receivepack", "true"},
			{"--git-dir=" + RepoPath, "config", "receive.fsckObjects", "true"},
			{"--git-dir=" + RepoPath, "config", "transfer.fsckObjects", "true"},
			{"--git-dir=" + RepoPath, "config", "core.hooksPath", "/dev/null"},
		} {
			cmd := exec.Command("git", args...)
			cmd.Env = gitEnv
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("git %v: %v: %s", args, err, out)
			}
		}
	}
	execPath, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		return err
	}
	backend := &cgi.Handler{
		Path: strings.TrimSpace(string(execPath)) + "/git-http-backend",
		Root: "/",
		Env:  append(gitEnv, "GIT_PROJECT_ROOT="+Root, "GIT_HTTP_EXPORT_ALL=1", "GIT_HTTP_MAX_REQUEST_BUFFER=100M"),
	}
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, pass, ok := r.BasicAuth()
		got := sha256.Sum256([]byte(pass))
		if !ok || subtle.ConstantTimeCompare(got[:], want) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="strikecamp"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/repo.git/") {
			http.NotFound(w, r)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 2<<30)
		backend.ServeHTTP(w, r)
	})
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	ln, err := relay.Listen(Port)
	if err != nil {
		return err
	}
	log.Printf("staging server listening on %s", ln.Addr())
	return srv.Serve(ln)
}
