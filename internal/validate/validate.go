// Package validate checks names and identifiers that cross trust boundaries:
// project names, branch names, image references and git object hashes.
package validate

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	nameRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)
	branchRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)
	imageRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9./_:-]*@sha256:[0-9a-f]{64}$`)
)

// ProjectName accepts lowercase letters, digits and dashes.
func ProjectName(s string) error {
	if !nameRE.MatchString(s) {
		return fmt.Errorf("invalid project name %q: use lowercase letters, digits and dashes", s)
	}
	return nil
}

// Branch accepts a conservative subset of git branch names.
func Branch(s string) error {
	if !branchRE.MatchString(s) || strings.Contains(s, "..") {
		return fmt.Errorf("invalid branch %q", s)
	}
	return nil
}

// Image requires a reference pinned by digest (name@sha256:...).
func Image(s string) error {
	if !imageRE.MatchString(s) {
		return fmt.Errorf("image %q must be pinned by digest (name@sha256:...)", s)
	}
	return nil
}

// IsHash reports whether s is a full SHA-1 or SHA-256 object name.
func IsHash(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

var allowRE = regexp.MustCompile(`^(\*\.)?([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)*[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

// AllowPattern accepts a lowercase ASCII host name ("example.com") or a
// subdomain wildcard ("*.example.com", which doesn't match the apex). IP
// addresses are never allowed.
func AllowPattern(s string) error {
	if len(s) > 253 || !allowRE.MatchString(s) || !strings.Contains(strings.TrimPrefix(s, "*."), ".") && s != "localhost" {
		return fmt.Errorf("invalid allowlist entry %q: use a host name like example.com or *.example.com", s)
	}
	last := s[strings.LastIndex(s, ".")+1:]
	if strings.Trim(last, "0123456789") == "" {
		return fmt.Errorf("invalid allowlist entry %q: IP addresses can't be allowlisted", s)
	}
	return nil
}

// Port accepts a TCP port to publish.
func Port(p int) error {
	if p < 1 || p > 65535 {
		return fmt.Errorf("invalid port %d", p)
	}
	return nil
}

var scpRE = regexp.MustCompile(`^[A-Za-z0-9._-]+@[A-Za-z0-9.-]+:[^\s]+$`)

// IsRemoteURL reports whether s looks like a git remote: a URL with a
// supported scheme, scp-style user@host:path, or a local path.
func IsRemoteURL(s string) bool { return RemoteURL(s) == nil }

// RemoteURL accepts https, http, ssh, git and file URLs, scp-style
// user@host:path, and local paths (/, ./, ../, ~/). Transports that run
// commands (ext::) and anything starting with "-" are refused.
func RemoteURL(s string) error {
	bad := fmt.Errorf("invalid remote %q: use a git URL (https://, ssh://, git@host:path) or a local path", s)
	if s == "" || strings.HasPrefix(s, "-") || strings.ContainsAny(s, "\x00\n\r\t ") || strings.Contains(s, "::") {
		return bad
	}
	if scheme, rest, ok := strings.Cut(s, "://"); ok {
		switch strings.ToLower(scheme) {
		case "https", "http", "ssh", "git", "file":
			if rest != "" {
				return nil
			}
		}
		return bad
	}
	if scpRE.MatchString(s) {
		return nil
	}
	for _, p := range []string{"/", "./", "../", "~/"} {
		if strings.HasPrefix(s, p) {
			return nil
		}
	}
	return bad
}

// NameFromRemote suggests a project name from a remote's last path part:
// git@github.com:me/My_App.git -> my-app. "" if nothing usable remains.
func NameFromRemote(remote string) string {
	r := strings.TrimRight(remote, "/")
	r = strings.TrimSuffix(r, ".git")
	if i := strings.LastIndexAny(r, "/:"); i >= 0 {
		r = r[i+1:]
	}
	var b strings.Builder
	for _, c := range strings.ToLower(r) {
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
			b.WriteRune(c)
		case b.Len() > 0 && !strings.HasSuffix(b.String(), "-"):
			b.WriteByte('-')
		}
	}
	name := strings.Trim(b.String(), "-")
	if ProjectName(name) != nil {
		return ""
	}
	return name
}

var extensionRE = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,99}\.[a-z0-9][a-z0-9-]{0,99}$`)

// ExtensionID checks a VS Code extension ID (publisher.name, lowercased).
func ExtensionID(s string) error {
	if !extensionRE.MatchString(s) {
		return fmt.Errorf("invalid VS Code extension ID %q: use publisher.name", s)
	}
	return nil
}

// IsHash256 reports whether s is a SHA-256 in lowercase hex.
func IsHash256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
