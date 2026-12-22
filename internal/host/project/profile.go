package project

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// ConfigDir is camp's config folder: $STRIKECAMP_CONFIG_HOME, else
// ~/.config/strikecamp. It holds your profile, dotfiles list and packages.
func ConfigDir() (string, error) {
	if d := os.Getenv("STRIKECAMP_CONFIG_HOME"); d != "" {
		return d, nil
	}
	d, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "strikecamp"), nil
}

// Profile is what camp setup saved: your defaults for every project.
type Profile struct {
	OS      string   `json:"os,omitempty"`      // default OS key for new projects
	Bundles []string `json:"bundles,omitempty"` // setup bundles you picked
	Skipped bool     `json:"skipped,omitempty"` // setup was skipped; don't ask again
	// VSCodeLicense is your answer to Microsoft's VS Code Server license,
	// which the browser VS Code needs: "accepted" or "declined".
	VSCodeLicense string `json:"vscode_license,omitempty"`
	// Engine runs the containers: "podman" (default) or "docker"
	// (rootless only). STRIKECAMP_ENGINE overrides it.
	Engine string    `json:"engine,omitempty"`
	Saved  time.Time `json:"saved"`
}

// ProfilePath is where the profile lives.
func ProfilePath() (string, error) {
	d, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "profile.json"), nil
}

// LoadProfile returns the saved profile, or nil if setup never ran.
func LoadProfile() (*Profile, error) {
	path, err := ProfilePath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p Profile
	if err := json.Unmarshal(b, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

// SaveProfile writes the profile.
func SaveProfile(p *Profile) error {
	path, err := ProfilePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	p.Saved = time.Now().UTC()
	b, _ := json.MarshalIndent(p, "", "  ")
	return os.WriteFile(path, append(b, '\n'), 0o600)
}

// DefaultOSKey is the OS for new projects: your profile's, else your
// host's distribution.
func DefaultOSKey() string {
	if p, err := LoadProfile(); err == nil && p != nil && p.OS != "" {
		if _, err := FindOS(p.OS); err == nil {
			return p.OS
		}
	}
	return HostOS()
}

// Names lists the projects on this host.
func Names() ([]string, error) {
	root, err := stateRoot()
	if err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(filepath.Join(root, "projects"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() && Exists(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
