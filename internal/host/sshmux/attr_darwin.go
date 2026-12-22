package sshmux

import "syscall"

// masterAttr: macOS has no Pdeathsig; camp closes the master when it
// exits (Close), and the master's socket is in camp's private folder.
func masterAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{} }
