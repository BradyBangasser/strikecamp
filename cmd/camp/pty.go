//go:build linux

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"unsafe"

	"github.com/spf13/cobra"
)

// ptyCmd runs a command on a new pseudo-terminal: camp _pty -- cmd args.
// Apptainer's exec has no -t, and the dev shell's output must pass through
// camp's filter (a pipe), so camp gives the shell a terminal itself. It
// runs on the host, as camp, and only relays bytes.
func ptyCmd() *cobra.Command {
	return &cobra.Command{
		Use:                "_pty",
		Hidden:             true,
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 && args[0] == "--" {
				args = args[1:]
			}
			if len(args) == 0 {
				return errors.New("_pty: no command")
			}
			code, err := runOnPty(args)
			if err != nil {
				return err
			}
			os.Exit(code)
			return nil
		},
	}
}

func ioctl(fd uintptr, req uint, arg unsafe.Pointer) error {
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg)); e != 0 {
		return e
	}
	return nil
}

// openPty returns a new pty's master and slave.
func openPty() (*os.File, *os.File, error) {
	m, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var unlock int32
	if err := ioctl(m.Fd(), syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		m.Close()
		return nil, nil, err
	}
	var n uint32
	if err := ioctl(m.Fd(), syscall.TIOCGPTN, unsafe.Pointer(&n)); err != nil {
		m.Close()
		return nil, nil, err
	}
	s, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, s, nil
}

type winsize struct{ Row, Col, X, Y uint16 }

func copySize(from, to uintptr) {
	var ws winsize
	if ioctl(from, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)) == nil {
		ioctl(to, syscall.TIOCSWINSZ, unsafe.Pointer(&ws))
	}
}

func runOnPty(args []string) (int, error) {
	m, s, err := openPty()
	if err != nil {
		return -1, err
	}
	defer m.Close()
	in := os.Stdin.Fd()
	copySize(in, m.Fd())
	// Our terminal goes raw; the pty does the line editing.
	var old syscall.Termios
	isTerm := ioctl(in, syscall.TCGETS, unsafe.Pointer(&old)) == nil
	if isTerm {
		raw := old
		raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
		raw.Oflag &^= syscall.OPOST
		raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
		raw.Cflag &^= syscall.CSIZE | syscall.PARENB
		raw.Cflag |= syscall.CS8
		raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 1, 0
		ioctl(in, syscall.TCSETS, unsafe.Pointer(&raw))
		defer ioctl(in, syscall.TCSETS, unsafe.Pointer(&old))
	}
	c := exec.Command(args[0], args[1:]...)
	c.Stdin, c.Stdout, c.Stderr = s, s, s
	c.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := c.Start(); err != nil {
		s.Close()
		return -1, err
	}
	s.Close()
	winch := make(chan os.Signal, 1)
	signal.Notify(winch, syscall.SIGWINCH)
	defer signal.Stop(winch)
	go func() {
		for range winch {
			copySize(in, m.Fd())
		}
	}()
	go io.Copy(m, os.Stdin)
	io.Copy(os.Stdout, m) // ends with EIO when the command's side closes
	err = c.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return -1, err
	}
	return 0, nil
}
