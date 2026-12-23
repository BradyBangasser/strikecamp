package inner

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Where camp puts itself in a dev container. Command is a small script on
// PATH that runs the binary's inner mode.
const (
	BinPath     = "/opt/camp/camp"
	CommandPath = "/usr/local/bin/camp"
	SockPath    = "/tmp/.camp-inner/sock"
)

// Verbs are all a container can ask of the host, for its own project.
var Verbs = []string{"run", "stop", "logs", "status"}

// Hangup tells the host a client went away; only the agent sends it.
const Hangup = "hangup"

// Request goes from the container to the host, one per line.
type Request struct {
	ID   int      `json:"id"`
	Verb string   `json:"verb"`
	Args []string `json:"args,omitempty"` // run: the command; logs: a service
	Live bool     `json:"live,omitempty"`
}

// Reply goes from the host to the container, one per line.
type Reply struct {
	ID   int    `json:"id"`
	Out  []byte `json:"out,omitempty"`
	Exit *int   `json:"exit,omitempty"` // the last reply
}

// Agent joins clients in the container (on a Unix socket) to the host (on
// stdio) until the host hangs up.
func Agent(sock string, in io.Reader, out io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(sock), 0o700); err != nil {
		return err
	}
	os.Remove(sock)
	l, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer l.Close()
	var mu sync.Mutex // guards conns, next and out
	conns, next := map[int]net.Conn{}, 0
	send := func(r Request) {
		b, _ := json.Marshal(r)
		out.Write(append(b, '\n'))
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				r := bufio.NewReaderSize(c, MaxLine)
				line, err := r.ReadSlice('\n')
				var req Request
				if err != nil || json.Unmarshal(line, &req) != nil || req.Verb == Hangup {
					return
				}
				mu.Lock()
				next++
				req.ID = next
				conns[req.ID] = c
				send(req)
				mu.Unlock()
				io.Copy(io.Discard, r) // until the client goes
				mu.Lock()
				_, waiting := conns[req.ID]
				if waiting {
					send(Request{ID: req.ID, Verb: Hangup})
				}
				mu.Unlock()
				if waiting { // the host's last words, then its Exit closes c
					time.Sleep(30 * time.Second)
				}
				mu.Lock()
				delete(conns, req.ID)
				mu.Unlock()
			}()
		}
	}()
	dec := json.NewDecoder(in)
	for {
		var rep Reply
		if err := dec.Decode(&rep); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		mu.Lock()
		c := conns[rep.ID]
		if rep.Exit != nil {
			delete(conns, rep.ID)
		}
		mu.Unlock()
		if c == nil {
			continue
		}
		b, _ := json.Marshal(rep)
		c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := c.Write(append(b, '\n')); err != nil || rep.Exit != nil {
			c.Close()
		}
	}
}

const usage = `camp, inside the dev container. It asks camp on your computer to run this
project's working files (no commit needed) in a container of their own.

  camp run [--live] [-- command...]  build and run the project (Ctrl-C stops it);
                                     --live copies later edits into it
  camp stop                          stop it
  camp logs [service]                show its output
  camp status                        what's running, and where

Everything else (push, close, allow...) is typed on your computer.`

// Main is the camp command in the container. It returns the exit status.
func Main(args []string, stdout, stderr io.Writer) int {
	req, err := parse(args)
	if err != nil {
		fmt.Fprintln(stderr, "camp:", err)
		return 2
	}
	if req.Verb == "" {
		fmt.Fprintln(stdout, usage)
		return 0
	}
	code, err := ask(SockPath, req, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "camp:", err)
		return 1
	}
	return code
}

func parse(args []string) (Request, error) {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		return Request{}, nil
	}
	req := Request{Verb: args[0]}
	rest := args[1:]
	switch req.Verb {
	case "run":
		for i := 0; i < len(rest); i++ {
			switch a := rest[i]; a {
			case "--live":
				req.Live = true
			case "--":
				req.Args = rest[i+1:]
				i = len(rest)
			case "--help", "-h":
				return Request{}, nil
			default:
				return req, fmt.Errorf("unexpected %q; put the command after --, as in camp run -- npm test", a)
			}
		}
	case "logs":
		if len(rest) > 1 {
			return req, errors.New("logs takes one service")
		}
		req.Args = rest
	case "stop", "status":
		if len(rest) > 0 {
			return req, fmt.Errorf("%s takes no arguments", req.Verb)
		}
	default:
		return req, fmt.Errorf("camp %s runs on your computer, not in the container (here: %s)", req.Verb, strings.Join(Verbs, ", "))
	}
	return req, nil
}

func ask(sock string, req Request, stdout io.Writer) (int, error) {
	c, err := net.Dial("unix", sock)
	if err != nil {
		return 1, errors.New("camp on your computer isn't connected to this container; is its camp open still running?")
	}
	defer c.Close()
	b, _ := json.Marshal(req)
	if len(b) >= MaxLine {
		return 1, errors.New("the command is too long")
	}
	if _, err := c.Write(append(b, '\n')); err != nil {
		return 1, err
	}
	sig := make(chan os.Signal, 2)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(sig)
	go func() {
		<-sig
		// Closing our side tells the host to stop the run.
		if u, ok := c.(*net.UnixConn); ok {
			u.CloseWrite()
		}
		<-sig
		c.Close()
	}()
	dec := json.NewDecoder(c)
	for {
		var rep Reply
		if err := dec.Decode(&rep); err != nil {
			return 130, nil // interrupted, or the host went away
		}
		stdout.Write(rep.Out)
		if rep.Exit != nil {
			return *rep.Exit, nil
		}
	}
}
