package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"
	"strings"

	"strikecamp/internal/host/podman"
)

// ensureContainer creates a container from create args ("create", "--name",
// name, ...), replacing an existing one whose args changed (tracked by a
// hash label), then verifies its mounts and env. A container's rootfs is
// disposable; data lives in volumes.
func (s *session) ensureContainer(ctx context.Context, args []string, image string, vols map[string]string, env []string) error {
	name := args[2]
	sum := sha256.Sum256([]byte(strings.Join(args, "\x00")))
	spec := hex.EncodeToString(sum[:12])
	args = slices.Insert(slices.Clone(args), 3, "--label", podman.LabelSpec+"="+spec)
	l, err := podman.LabelsOf(ctx, podman.Container, name)
	switch {
	case errors.Is(err, podman.ErrNotFound):
	case err != nil:
		return err
	case l[podman.LabelProject] != s.p.Name || l[podman.LabelManaged] != "1":
		return podman.CheckOwned(ctx, podman.Container, name, s.p.Name)
	case l[podman.LabelSpec] == spec:
		return podman.Verify(ctx, name, image, vols, env)
	default:
		if err := podman.Remove(ctx, podman.Container, name, s.p.Name); err != nil {
			return err
		}
	}
	if _, err := podman.Run(ctx, args...); err != nil {
		return err
	}
	return podman.Verify(ctx, name, image, vols, env)
}
