//go:build !linux

package main

import (
	"errors"

	"github.com/spf13/cobra"
)

// ptyCmd is for Apptainer, which is Linux only.
func ptyCmd() *cobra.Command {
	return &cobra.Command{Use: "_pty", Hidden: true, DisableFlagParsing: true,
		RunE: func(*cobra.Command, []string) error { return errors.New("_pty runs on Linux only") }}
}
