package sshmux

import "syscall"

// masterAttr: the master dies with camp (Pdeathsig).
func masterAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGTERM} }
