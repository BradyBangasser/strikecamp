package flow

import _ "embed"

// camp-linux-arm64 is built by make build-macos (Apple silicon: the
// podman machine runs arm64 Linux).
//
//go:embed camp-linux-arm64
var linuxServer []byte

func init() { embeddedServer = linuxServer }
