package main

import "syscall"

// detached: a session of its own, so closing the terminal or Ctrl-C
// doesn't end it.
func detached() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setsid: true} }
