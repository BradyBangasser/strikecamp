// Package hostgit runs git on the host, only ever against the host's own
// bare repo (never the project volume). Two environments exist:
//
//   - local: scrubbed, with no user or system git config. Used for everything
//     that touches data from the staging server.
//   - remote: the user's environment (so their credentials and URL rewrites
//     work), used only to talk to the push destination fixed at creation.
//
// Both force hooks off, fsmonitor off, fsck on every transfer, and refuse the
// ext:: transport.
package hostgit

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"strings"

	"strikecamp/internal/host/run"
	"strikecamp/internal/validate"
)

// EmptyTree is git's well-known empty tree (SHA-1 object format).
const EmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

// Ref namespaces in the host bare repo.
const (
	RemoteRefs  = "refs/camp-remote/" // copy of the push destination
	StagingRefs = "refs/staging/"     // copy of the staging server
	InitRefs    = "refs/camp-init/"   // initial commit for an empty remote
)

var safety = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "transfer.fsckObjects=true",
	"-c", "fetch.fsckObjects=true",
	"-c", "receive.fsckObjects=true",
	"-c", "protocol.ext.allow=never",
	"-c", "core.pager=cat",
	"-c", "color.ui=false",
	"-c", "diff.external=",
	"-c", "core.attributesFile=/dev/null",
}

// envKeysToDrop are inherited variables that could redirect git.
var envKeysToDrop = map[string]bool{
	"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_OBJECT_DIRECTORY": true,
	"GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_CONFIG_PARAMETERS": true,
	"GIT_CONFIG_COUNT": true, "GIT_NAMESPACE": true, "GIT_CEILING_DIRECTORIES": true,
	"GIT_EXTERNAL_DIFF": true, "GIT_PAGER": true, "GIT_EXEC_PATH": true, "GIT_TEMPLATE_DIR": true,
}

func remoteEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if envKeysToDrop[k] || strings.HasPrefix(k, "GIT_CONFIG_KEY_") || strings.HasPrefix(k, "GIT_CONFIG_VALUE_") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GIT_NO_REPLACE_OBJECTS=1")
}

func localEnv() []string {
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=/nonexistent",
		"LC_ALL=C",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_NO_REPLACE_OBJECTS=1",
		"GIT_ASKPASS=/bin/false",
		"SSH_ASKPASS=/bin/false",
	}
}

// stagingEnv is localEnv plus the staging token and an http-only protocol
// allowlist. The token travels in an environment-supplied header, not argv.
func stagingEnv(token string) []string {
	auth := base64.StdEncoding.EncodeToString([]byte("camp:" + token))
	return append(localEnv(),
		"GIT_CONFIG_COUNT=4",
		"GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+auth,
		"GIT_CONFIG_KEY_1=protocol.allow",
		"GIT_CONFIG_VALUE_1=never",
		"GIT_CONFIG_KEY_2=protocol.http.allow",
		"GIT_CONFIG_VALUE_2=always",
		"GIT_CONFIG_KEY_3=http.followRedirects",
		"GIT_CONFIG_VALUE_3=false",
	)
}

// Repo is a host bare repo.
type Repo struct {
	Dir string
}

// Init creates a bare repo at dir.
func Init(ctx context.Context, dir, branch string) (Repo, error) {
	_, _, err := run.Run(ctx, run.Spec{Name: "git", Env: localEnv(),
		Args: []string{"init", "--quiet", "--bare", "--initial-branch=" + branch, dir}})
	return Repo{Dir: dir}, err
}

func (g Repo) argv(args []string) []string {
	a := append([]string{"--git-dir=" + g.Dir}, safety...)
	return append(a, args...)
}

func (g Repo) exec(ctx context.Context, env []string, stdin io.Reader, args []string) (string, error) {
	out, _, err := run.Run(ctx, run.Spec{Name: "git", Args: g.argv(args), Env: env, Stdin: stdin})
	return string(out), err
}

// Local runs git in the scrubbed environment.
func (g Repo) Local(ctx context.Context, args ...string) (string, error) {
	return g.exec(ctx, localEnv(), nil, args)
}

// LocalInput is Local with stdin and extra environment (e.g. author identity).
func (g Repo) LocalInput(ctx context.Context, stdin string, extraEnv []string, args ...string) (string, error) {
	return g.exec(ctx, append(localEnv(), extraEnv...), strings.NewReader(stdin), args)
}

// Staging runs git against the staging server with the project token.
func (g Repo) Staging(ctx context.Context, token string, args ...string) (string, error) {
	return g.exec(ctx, stagingEnv(token), nil, args)
}

// RemoteAuth, if set, returns extra environment for git calls to a remote
// (camp sets it to share one SSH connection per process; see sshmux).
var RemoteAuth func(ctx context.Context, url string) ([]string, error)

func remoteEnvFor(ctx context.Context, url string) ([]string, error) {
	env := remoteEnv()
	if RemoteAuth == nil {
		return env, nil
	}
	extra, err := RemoteAuth(ctx, url)
	if err != nil {
		return nil, err
	}
	return append(env, extra...), nil
}

// Remote runs git in the user's environment, for the push destination only.
// url is the remote the call talks to.
func (g Repo) Remote(ctx context.Context, url string, args ...string) (string, error) {
	env, err := remoteEnvFor(ctx, url)
	if err != nil {
		return "", err
	}
	return g.exec(ctx, env, nil, args)
}

// UserSSHCommand is the user's core.sshCommand, if any (global config only;
// never a repo's).
func UserSSHCommand(ctx context.Context) string {
	out, _, err := run.Run(ctx, run.Spec{Name: "git", Args: []string{"config", "--global", "--get", "core.sshCommand"}, Env: remoteEnv()})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// RevParse resolves a ref to a full hash, or "" if it does not exist.
func (g Repo) RevParse(ctx context.Context, ref string) (string, error) {
	out, err := g.Local(ctx, "rev-parse", "--verify", "-q", ref)
	if err != nil && run.ExitCode(err) == 1 {
		return "", nil
	}
	return strings.TrimSpace(out), err
}

// HasCommit reports whether hash names a commit (or a tag of one) in the repo.
func (g Repo) HasCommit(ctx context.Context, hash string) bool {
	_, err := g.Local(ctx, "cat-file", "-e", hash+"^{commit}")
	return err == nil
}

// IsAncestor reports whether a is an ancestor of b.
func (g Repo) IsAncestor(ctx context.Context, a, b string) (bool, error) {
	_, err := g.Local(ctx, "merge-base", "--is-ancestor", a, b)
	if err != nil && run.ExitCode(err) == 1 {
		return false, nil
	}
	return err == nil, err
}

// NotOnRemote reports whether hash has commits the remote copy lacks.
func (g Repo) NotOnRemote(ctx context.Context, hash string) (bool, error) {
	out, err := g.Local(ctx, "rev-list", "--max-count=1", hash, "--not", "--glob="+RemoteRefs+"*")
	return strings.TrimSpace(out) != "", err
}

// FetchRemote copies the push destination's branches and tags into
// RemoteRefs, pruning refs the remote no longer has.
func (g Repo) FetchRemote(ctx context.Context, url string) error {
	_, err := g.Remote(ctx, url, "fetch", "--quiet", "--prune", "--no-tags", "--no-write-fetch-head", url,
		"+refs/heads/*:"+RemoteRefs+"heads/*", "+refs/tags/*:"+RemoteRefs+"tags/*")
	return err
}

// FetchStaging copies every ref on the staging server into StagingRefs.
func (g Repo) FetchStaging(ctx context.Context, url, token string) error {
	_, err := g.Staging(ctx, token, "fetch", "--quiet", "--prune", "--no-tags", "--no-write-fetch-head", url,
		"+refs/*:"+StagingRefs+"*")
	return err
}

func (g Repo) bytes(ctx context.Context, args ...string) ([]byte, error) {
	out, _, err := run.Run(ctx, run.Spec{Name: "git", Args: g.argv(args), Env: localEnv()})
	return out, err
}

func objectPath(rev, p string) (string, error) {
	if !validate.IsHash(rev) || strings.HasPrefix(p, "/") || strings.Contains(p, "..") || strings.ContainsAny(p, "\x00\n") {
		return "", fmt.Errorf("invalid object path %s:%s", rev, p)
	}
	return rev + ":" + p, nil
}

// ReadFile reads a file from commit rev. ok is false if it doesn't exist or
// isn't a regular file.
func (g Repo) ReadFile(ctx context.Context, rev, p string) ([]byte, bool, error) {
	obj, err := objectPath(rev, p)
	if err != nil {
		return nil, false, err
	}
	typ, err := g.Local(ctx, "cat-file", "-t", obj)
	if err != nil || strings.TrimSpace(typ) != "blob" {
		return nil, false, nil
	}
	data, err := g.bytes(ctx, "cat-file", "blob", obj)
	return data, err == nil, err
}

// TreeID returns the tree hash of directory p ("" = root) in commit rev.
func (g Repo) TreeID(ctx context.Context, rev, p string) (string, error) {
	obj, err := objectPath(rev, p)
	if err != nil {
		return "", err
	}
	out, err := g.Local(ctx, "rev-parse", "--verify", "-q", obj)
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(out)
	if typ, err := g.Local(ctx, "cat-file", "-t", id); err != nil || strings.TrimSpace(typ) != "tree" {
		return "", fmt.Errorf("%s is not a directory", obj)
	}
	return id, nil
}

// Archive returns a tar of directory p ("" = root) in commit rev.
func (g Repo) Archive(ctx context.Context, rev, p string) ([]byte, error) {
	tree, err := g.TreeID(ctx, rev, p)
	if err != nil || !validate.IsHash(tree) {
		return nil, fmt.Errorf("no directory %q in %s", p, rev)
	}
	return g.bytes(ctx, "archive", "--format=tar", tree)
}

// RemoteInfo is what ls-remote says about a remote.
type RemoteInfo struct {
	DefaultBranch string // "" if the remote has no HEAD (e.g. empty)
	Branches      int
}

// Probe lists a remote's refs in the remote environment (the same
// credentials a push would use), without a local repo.
func Probe(ctx context.Context, url string) (*RemoteInfo, error) {
	if strings.HasPrefix(url, "-") {
		return nil, fmt.Errorf("invalid remote %q", url)
	}
	env, err := remoteEnvFor(ctx, url)
	if err != nil {
		return nil, err
	}
	args := append(append([]string{}, safety...), "ls-remote", "--symref", url)
	out, _, err := run.Run(ctx, run.Spec{Name: "git", Args: args, Env: env})
	if err != nil {
		return nil, err
	}
	info := &RemoteInfo{}
	for _, line := range strings.Split(string(out), "\n") {
		if ref, ok := strings.CutPrefix(line, "ref: refs/heads/"); ok {
			info.DefaultBranch, _, _ = strings.Cut(ref, "\t")
		} else if _, ref, ok := strings.Cut(line, "\t"); ok && strings.HasPrefix(ref, "refs/heads/") {
			info.Branches++
		}
	}
	return info, nil
}
