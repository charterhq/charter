//go:build linux

package runner

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/charterhq/charter/internal/runnerproto"
)

// Client is a runner connected to the core: it takes one call per connection and connects again.
type Client struct {
	URL, Token string
	// Insecure allows ws:// – a runner on the host of the core.
	Insecure bool
	// CAFile verifies the core over wss; empty – the system roots.
	CAFile  string
	Version string
	Egress  string
	Config  Config
	Log     *slog.Logger
	// Instance names this runner to the core across its connections; empty – a new one at start.
	Instance string
}

// errAuth is a refusal of the core: the token or the pool is not known.
var errAuth = errors.New("the core refused the runner")

// Serve connects again and again until ctx ends or a call leaves the runner dirty (ErrDirty).
func (c *Client) Serve(ctx context.Context) error {
	if !strings.HasPrefix(c.URL, "wss://") && !(c.Insecure && strings.HasPrefix(c.URL, "ws://")) {
		return fmt.Errorf("CHARTER_RUNNER_URL must be wss://…, or ws://… with CHARTER_RUNNER_INSECURE=1")
	}
	hc, err := c.httpClient()
	if err != nil {
		return err
	}
	if c.Instance == "" {
		c.Instance = uuid.NewString()
	}
	pause := time.Second
	for ctx.Err() == nil {
		served, err := c.once(ctx, hc)
		if errors.Is(err, ErrDirty) {
			return err
		}
		if served {
			pause = time.Second
			continue
		}
		if err != nil && ctx.Err() == nil {
			c.log().Warn("runner: no connection to the core", "err", err, "retry_in", pause.String())
		}
		select {
		case <-ctx.Done():
		case <-time.After(pause):
		}
		pause = min(2*pause, time.Minute)
	}
	return ctx.Err()
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

func (c *Client) httpClient() (*http.Client, error) {
	if c.CAFile == "" {
		return http.DefaultClient, nil
	}
	pem, err := os.ReadFile(c.CAFile)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("%s: no certificate", c.CAFile)
	}
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}, nil
}

// once is one connection: hello, wait, one call, exit, clean. served says a call ran.
func (c *Client) once(ctx context.Context, hc *http.Client) (served bool, err error) {
	conn, resp, err := websocket.Dial(ctx, c.URL, &websocket.DialOptions{
		HTTPClient: hc,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + c.Token}},
	})
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
			return false, fmt.Errorf("%w: %s", errAuth, resp.Status)
		}
		return false, err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(runnerproto.MaxStartFrame + 64<<10)

	// a connection lives longer than any call: reads use their own context, a cancelled read closes it. A runner told
	// to stop ends the call it has taken
	cctx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	defer cancel(nil)
	frames := make(chan runnerproto.Frame, 8)
	go func() {
		defer close(frames)
		for {
			_, b, err := conn.Read(cctx)
			if err != nil {
				cancel(err)
				return
			}
			f, err := runnerproto.Decode(b)
			if err != nil {
				cancel(err)
				return
			}
			frames <- f
		}
	}()
	go func() {
		t := time.NewTicker(runnerproto.PingEvery)
		defer t.Stop()
		for {
			select {
			case <-cctx.Done():
				return
			case <-t.C:
				pctx, pc := context.WithTimeout(cctx, runnerproto.DeadAfter-runnerproto.PingEvery)
				err := conn.Ping(pctx)
				pc()
				if err != nil {
					cancel(fmt.Errorf("ping: %w", err))
					return
				}
			}
		}
	}()
	runtimes := make([]string, 0, len(c.Config.Runtimes))
	for r := range c.Config.Runtimes {
		runtimes = append(runtimes, r)
	}
	if err := c.send(cctx, conn, runnerproto.Frame{T: runnerproto.THello, Instance: c.Instance, Runtimes: runtimes,
		Version: c.Version, Egress: c.Egress}); err != nil {
		return false, err
	}
	var start runnerproto.Frame
	select {
	case f, ok := <-frames:
		if !ok {
			return false, context.Cause(cctx)
		}
		if f.T != runnerproto.TStart {
			return false, fmt.Errorf("want start, got %s", f.T)
		}
		start = f
	case <-ctx.Done():
		return false, ctx.Err()
	case <-cctx.Done():
		return false, context.Cause(cctx)
	}
	// the files of the call come before it starts, each to its end
	for i := 0; i < len(start.Inputs); {
		select {
		case f, ok := <-frames:
			if !ok {
				return false, context.Cause(cctx)
			}
			if f.T != runnerproto.TInput || f.Name != start.Inputs[i].Name {
				return false, fmt.Errorf("want input %s, got %s %s", start.Inputs[i].Name, f.T, f.Name)
			}
			if int64(len(start.Inputs[i].Data)+len(f.Data)) > start.Inputs[i].Bytes {
				return false, fmt.Errorf("input %s is longer than %d bytes", f.Name, start.Inputs[i].Bytes)
			}
			start.Inputs[i].Data = append(start.Inputs[i].Data, f.Data...)
			if f.End {
				i++
			}
		case <-cctx.Done():
			return false, context.Cause(cctx)
		}
	}

	// the call: a cancel frame or a lost connection kills it
	callCtx, stopCall := context.WithCancel(cctx)
	relay := NewRelay(func(f runnerproto.Frame) error { return c.send(cctx, conn, f) })
	go func() {
		for f := range frames {
			switch f.T {
			case runnerproto.TCancel:
				stopCall()
			case runnerproto.THTTPRes, runnerproto.THTTPBody:
				relay.Deliver(f)
			}
		}
		stopCall()
	}()
	ex := c.Config.RunWith(callCtx, start, relay)
	stopCall()
	ex.T = runnerproto.TExit
	sendErr := c.send(cctx, conn, ex)
	if sendErr == nil {
		// the core closes the connection when it has read the exit
		select {
		case <-cctx.Done():
		case <-time.After(5 * time.Second):
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "")
	if err := c.Config.Clean(); err != nil {
		return true, err
	}
	return true, nil
}

func (c *Client) send(ctx context.Context, conn *websocket.Conn, f runnerproto.Frame) error {
	b, err := runnerproto.Encode(f)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return conn.Write(wctx, websocket.MessageText, b)
}
