package flow

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"

	"strikecamp/internal/host/podman"
	"strikecamp/internal/host/review"
	"strikecamp/internal/sandbox/inner"
	"strikecamp/internal/sanitize"
)

// The way from a dev container to the host: while camp open's shell is up,
// camp runs inner's agent in the container (podman exec) and reads
// requests from it. No socket, port or folder of the host is involved.
// Whoever controls the container controls the requests, so they can only
// name one of four verbs for this project, a changed run config is refused
// (its approval needs the host's terminal), and they're handled slowly and
// few at a time.
const (
	maxRequests  = 4
	requestPause = 100 * time.Millisecond
	agentRetry   = 2 * time.Second
)

// ServeInner answers container's camp command until the returned func is
// called, which also stops what it started.
func ServeInner(ctx context.Context, project, container string) func() {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if installInner(ctx, container) != nil {
			return
		}
		for ctx.Err() == nil {
			serveOnce(ctx, project, container)
			select { // the agent ended: killed in the container
			case <-ctx.Done():
			case <-time.After(agentRetry):
			}
		}
	}()
	return func() { cancel(); wg.Wait() }
}

func serveOnce(ctx context.Context, project, container string) {
	cmd, err := podman.Command(ctx, "exec", "-i", container, inner.BinPath, "_agent")
	if err != nil {
		return
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return
	}
	out, err := cmd.StdoutPipe()
	if err != nil || cmd.Start() != nil {
		return
	}
	defer cmd.Wait()
	defer in.Close()
	serveRequests(ctx, out, in, func(ctx context.Context, req inner.Request, w io.Writer) int {
		return handle(ctx, project, req, w)
	})
	cmd.Process.Kill()
}

// serveRequests reads requests from r until it ends or misbehaves and
// writes replies to w.
func serveRequests(ctx context.Context, r io.Reader, w io.Writer, handle func(context.Context, inner.Request, io.Writer) int) {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	var mu sync.Mutex // guards active and w
	active := map[int]context.CancelFunc{}
	reply := func(rep inner.Reply) {
		b, _ := json.Marshal(rep)
		mu.Lock()
		defer mu.Unlock()
		w.Write(append(b, '\n'))
	}
	br := bufio.NewReaderSize(r, inner.MaxLine)
	for {
		line, err := br.ReadSlice('\n')
		if err != nil {
			return // ended, or a line over MaxLine
		}
		var req inner.Request
		if json.Unmarshal(line, &req) != nil {
			return
		}
		mu.Lock()
		stop, known := active[req.ID]
		n := len(active)
		mu.Unlock()
		if req.Verb == inner.Hangup {
			if known {
				stop()
			}
			continue
		}
		fail := func(msg string) {
			one := 1
			reply(inner.Reply{ID: req.ID, Out: []byte("camp: " + msg + "\n"), Exit: &one})
		}
		switch {
		case known:
			return
		case !slices.Contains(inner.Verbs, req.Verb):
			fail("unknown request")
		case n >= maxRequests:
			fail("too many requests at once")
		default:
			rctx, rcancel := context.WithCancel(ctx)
			mu.Lock()
			active[req.ID] = rcancel
			mu.Unlock()
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer rcancel()
				code := handle(rctx, req, writerFunc(func(p []byte) (int, error) {
					for rest := p; len(rest) > 0; {
						k := min(len(rest), 16<<10)
						reply(inner.Reply{ID: req.ID, Out: rest[:k]})
						rest = rest[k:]
					}
					return len(p), nil
				}))
				mu.Lock()
				delete(active, req.ID)
				mu.Unlock()
				reply(inner.Reply{ID: req.ID, Exit: &code})
			}()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(requestPause):
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// handle does one request. It has no UI, so nothing it does can be
// approved from inside the container.
func handle(ctx context.Context, project string, req inner.Request, w io.Writer) int {
	code, err := 0, error(nil)
	switch req.Verb {
	case "run":
		code, err = Run(ctx, project, RunOptions{Out: w, Cmd: req.Args, Live: req.Live})
	case "stop":
		err = StopRun(ctx, project, w)
	case "status":
		err = RunStatus(ctx, project, w)
	case "logs":
		svc := ""
		if len(req.Args) > 0 {
			svc = req.Args[0]
		}
		err = RunLogs(ctx, project, svc, w)
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(w, "camp:", review.Style{}.Rich(sanitize.String(err.Error()), review.Plain))
		return max(code, 1)
	}
	return code
}
