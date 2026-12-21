// Package runnerproto is the protocol between the core and a script runner: text WebSocket frames of
// JSON, one call per connection. The runner connects to the core, says hello, waits for start, runs
// the script, relays its HTTP requests and sends exit; the core closes the connection.
package runnerproto

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Frame types.
const (
	THello    = "hello"
	TStart    = "start"
	TInput    = "input"
	THTTPReq  = "http_req"
	THTTPRes  = "http_res"
	THTTPBody = "http_body"
	TExit     = "exit"
	TCancel   = "cancel"
)

// Sizes and times of the protocol.
const (
	// MaxRunnerFrame bounds a frame from a runner; the core reads no more.
	MaxRunnerFrame = 64 << 10
	// MaxStartFrame bounds the start frame: files, arguments and limits of a call.
	MaxStartFrame = 4 << 20
	// MaxInputChunk bounds the data of one input frame.
	MaxInputChunk = 256 << 10
	// MaxBodyChunk bounds the data of one http_body frame.
	MaxBodyChunk = 32 << 10
	// PingEvery is how often both sides ping; a connection with no answer for DeadAfter is dead.
	PingEvery = 15 * time.Second
	DeadAfter = 30 * time.Second
	// Path is the path of the runner listener.
	Path = "/runner/v1/connect"
)

// Frame is any frame: T names the type, the other fields belong to it.
type Frame struct {
	T string `json:"t"`

	// hello
	Instance string   `json:"instance,omitempty"`
	Runtimes []string `json:"runtimes,omitempty"`
	Version  string   `json:"version,omitempty"`
	Egress   string   `json:"egress,omitempty"`

	// start
	Call      string            `json:"call,omitempty"`
	Runtime   string            `json:"runtime,omitempty"`
	Entry     string            `json:"entry,omitempty"`
	Files     []File            `json:"files,omitempty"`
	Argv      []string          `json:"argv,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Stdin     []byte            `json:"stdin,omitempty"`
	Limits    *Limits           `json:"limits,omitempty"`
	Endpoints []string          `json:"endpoints,omitempty"`
	// Inputs are the files the call gets before it starts (spec 017): their data follows in input
	// frames, in this order, each ended by End.
	Inputs []Input `json:"inputs,omitempty"`

	// input: Name and its Data; End closes the file
	Name string `json:"name,omitempty"`

	// http_req, http_res, http_body
	ID       int64       `json:"id,omitempty"`
	Endpoint string      `json:"endpoint,omitempty"`
	Method   string      `json:"method,omitempty"`
	Target   string      `json:"target,omitempty"`
	Headers  [][2]string `json:"headers,omitempty"`
	Status   int         `json:"status,omitempty"`
	Error    string      `json:"error,omitempty"`
	Data     []byte      `json:"data,omitempty"`
	End      bool        `json:"end,omitempty"`

	// exit
	Code       int    `json:"code,omitempty"`
	Signal     string `json:"signal,omitempty"`
	Stdout     []byte `json:"stdout,omitempty"`
	StderrTail string `json:"stderr_tail,omitempty"`
	Limit      string `json:"limit,omitempty"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	CPUMS      int64  `json:"cpu_ms,omitempty"`
	MaxRSS     int64  `json:"max_rss,omitempty"`
}

// File is a file of the folder of a script: a clean relative path and its text.
type File struct {
	Path string `json:"path"`
	Data string `json:"data"`
}

// Input is a file the call gets in tmp/inputs/<Name> (inputs/<Name> to the script): an answer a run
// read, by its size and hash. Data is what the runner gathered from the input frames.
type Input struct {
	Name   string `json:"name"`
	Bytes  int64  `json:"bytes"`
	SHA256 string `json:"sha256"`
	Data   []byte `json:"-"`
}

// Limits of one call.
type Limits struct {
	TimeoutMS   int64 `json:"timeout_ms"`
	CPUMS       int64 `json:"cpu_ms"`
	MemoryBytes int64 `json:"memory_bytes"`
	OutputBytes int64 `json:"output_bytes"`
}

// Egress results of the probe a runner makes at its start.
const (
	EgressClosed  = "closed"
	EgressOpen    = "open"
	EgressUnknown = "unknown"
)

// Limits a runner reports in exit.
const (
	LimitTime      = "time"
	LimitCPU       = "cpu"
	LimitMemory    = "memory"
	LimitOutput    = "output"
	LimitCancelled = "cancelled"
)

// ErrUnknown is a frame of a type the protocol does not have.
var ErrUnknown = errors.New("unknown frame type")

// Decode reads a frame; a type the protocol does not have is ErrUnknown.
func Decode(b []byte) (Frame, error) {
	var f Frame
	if err := json.Unmarshal(b, &f); err != nil {
		return Frame{}, fmt.Errorf("bad frame: %w", err)
	}
	switch f.T {
	case THello, TStart, TInput, THTTPReq, THTTPRes, THTTPBody, TExit, TCancel:
		return f, nil
	}
	return Frame{}, fmt.Errorf("%w: %q", ErrUnknown, f.T)
}

// Encode writes a frame.
func Encode(f Frame) ([]byte, error) { return json.Marshal(f) }
