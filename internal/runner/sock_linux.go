//go:build linux

package runner

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charterhq/charter/internal/runnerproto"
)

// SockName is the socket of a call in its folder; CHARTER_HTTP_SOCK tells a script where it is.
const SockName = "http.sock"

// maxRequestHead bounds the request line and headers a script sends to the socket.
const maxRequestHead = 16 << 10

// Relay carries the HTTP requests of a script to the core and the answers back: one request per
// connection to the socket, an id per request, the frames of the core routed by id.
type Relay struct {
	// Send writes a frame to the core.
	Send func(runnerproto.Frame) error

	mu    sync.Mutex
	next  int64
	waits map[int64]*inbox
	// sending keeps the ids of requests growing on the wire: the core ends a call whose ids do not grow,
	// and the threads of a script open requests at once
	sending sync.Mutex
}

// inbox keeps the frames of one request until its reader takes them: nothing is dropped, the proxy of
// the core bounds how much comes.
type inbox struct {
	mu    sync.Mutex
	q     []runnerproto.Frame
	ready chan struct{}
}

func (b *inbox) put(f runnerproto.Frame) {
	b.mu.Lock()
	b.q = append(b.q, f)
	b.mu.Unlock()
	select {
	case b.ready <- struct{}{}:
	default:
	}
}

// take waits for the next frame; false when ctx ends first.
func (b *inbox) take(ctx context.Context) (runnerproto.Frame, bool) {
	for {
		b.mu.Lock()
		if len(b.q) > 0 {
			f := b.q[0]
			b.q = b.q[1:]
			b.mu.Unlock()
			return f, true
		}
		b.mu.Unlock()
		select {
		case <-b.ready:
		case <-ctx.Done():
			return runnerproto.Frame{}, false
		}
	}
}

// NewRelay returns a relay that writes frames with send.
func NewRelay(send func(runnerproto.Frame) error) *Relay {
	return &Relay{Send: send, waits: map[int64]*inbox{}}
}

// Deliver gives a frame of the core (http_res, http_body) to the request waiting for it; a frame of an
// unknown id is dropped.
func (r *Relay) Deliver(f runnerproto.Frame) {
	r.mu.Lock()
	b := r.waits[f.ID]
	r.mu.Unlock()
	if b != nil {
		b.put(f)
	}
}

func (r *Relay) open() (int64, *inbox) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.next++
	b := &inbox{ready: make(chan struct{}, 1)}
	r.waits[r.next] = b
	return r.next, b
}

func (r *Relay) close(id int64) {
	r.mu.Lock()
	delete(r.waits, id)
	r.mu.Unlock()
}

// Listen serves the socket at path until ctx ends; it returns when the socket listens.
func (r *Relay) Listen(ctx context.Context, path string) (func(), error) {
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() { _ = c.Close() }()
				r.handle(ctx, c)
			}()
		}
	}()
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	return func() {
		stop()
		_ = ln.Close()
		wg.Wait()
	}, nil
}

// handle relays one request: <METHOD> /<endpoint><target> becomes http_req as it is; the core checks it.
func (r *Relay) handle(ctx context.Context, c net.Conn) {
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	req, err := http.ReadRequest(bufio.NewReader(io.LimitReader(c, maxRequestHead)))
	if err != nil {
		writeDenied(c, http.StatusBadRequest, "path")
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	endpoint, target := splitEndpoint(req.RequestURI)
	headers := [][2]string{}
	for name, vs := range req.Header {
		for _, v := range vs {
			headers = append(headers, [2]string{name, v})
		}
	}
	// the core refuses a request with a body: it must see that there is one
	if req.ContentLength != 0 {
		headers = append(headers, [2]string{"Content-Length", strconv.FormatInt(req.ContentLength, 10)})
	}
	if len(req.TransferEncoding) > 0 {
		headers = append(headers, [2]string{"Transfer-Encoding", strings.Join(req.TransferEncoding, ", ")})
	}
	r.sending.Lock()
	id, ch := r.open()
	err = r.Send(runnerproto.Frame{T: runnerproto.THTTPReq, ID: id, Endpoint: endpoint, Method: req.Method, Target: target, Headers: headers})
	r.sending.Unlock()
	defer r.close(id)
	if err != nil {
		writeDenied(c, http.StatusBadGateway, "upstream")
		return
	}
	res, ok := ch.take(ctx)
	if !ok {
		return
	}
	if res.T != runnerproto.THTTPRes {
		return
	}
	if res.Error != "" {
		writeDenied(c, deniedStatus(res.Error), res.Error)
		return
	}
	w := bufio.NewWriter(c)
	fmt.Fprintf(w, "HTTP/1.1 %d %s\r\n", res.Status, http.StatusText(res.Status))
	length := false
	for _, h := range res.Headers {
		if strings.ContainsAny(h[0]+h[1], "\r\n") {
			continue
		}
		if strings.EqualFold(h[0], "Content-Length") {
			length = true
		}
		fmt.Fprintf(w, "%s: %s\r\n", h[0], h[1])
	}
	head := req.Method == http.MethodHead
	// without a length the body goes in chunks: a body cut by a limit then reads as broken, not as short
	chunked := !length && !head
	if chunked {
		fmt.Fprint(w, "Transfer-Encoding: chunked\r\n")
	}
	fmt.Fprint(w, "Connection: close\r\n\r\n")
	var body io.Writer = w
	var cw io.WriteCloser
	if chunked {
		cw = httputil.NewChunkedWriter(w)
		body = cw
	}
	for {
		f, ok := ch.take(ctx)
		if !ok {
			_ = w.Flush()
			return
		}
		if f.T != runnerproto.THTTPBody {
			continue
		}
		if f.Error != "" {
			// cut: the answer ends here without its end
			_ = w.Flush()
			return
		}
		if len(f.Data) > 0 && !head {
			if _, err := body.Write(f.Data); err != nil {
				return
			}
		}
		if f.End {
			if cw != nil {
				_ = cw.Close()
				_, _ = io.WriteString(w, "\r\n")
			}
			_ = w.Flush()
			return
		}
		if w.Buffered() > 32<<10 {
			if err := w.Flush(); err != nil {
				return
			}
		}
	}
}

// splitEndpoint takes /<endpoint><target> apart; a target without a path is /.
func splitEndpoint(uri string) (string, string) {
	rest, ok := strings.CutPrefix(uri, "/")
	if !ok {
		return "", uri
	}
	i := strings.IndexAny(rest, "/?")
	if i < 0 {
		return rest, "/"
	}
	target := rest[i:]
	if strings.HasPrefix(target, "?") {
		target = "/" + target
	}
	return rest[:i], target
}

// deniedStatus is the status a script gets for a refusal of the proxy.
func deniedStatus(code string) int {
	switch code {
	case "upstream":
		return http.StatusBadGateway
	case "timeout":
		return http.StatusGatewayTimeout
	}
	return http.StatusForbidden
}

func writeDenied(c net.Conn, status int, code string) {
	b, _ := json.Marshal(map[string]string{"error": code})
	_, _ = fmt.Fprintf(c, "HTTP/1.1 %d %s\r\nContent-Type: application/json\r\nContent-Length: %d\r\nX-Charter-Denied: %s\r\nConnection: close\r\n\r\n%s",
		status, http.StatusText(status), len(b), code, b)
}
