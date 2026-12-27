package releases

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func release(tag, body string, files ...string) map[string]any {
	assets := []map[string]any{}
	for _, f := range files {
		name, state, ok := strings.Cut(f, ":")
		if !ok {
			state = "uploaded"
		}
		assets = append(assets, map[string]any{"name": name, "state": state})
	}
	return map[string]any{"tag_name": tag, "body": body, "published_at": "2027-01-10T08:20:00Z", "assets": assets,
		"html_url": "https://evil.example.com/"}
}

func full(tag, body string) map[string]any {
	return release(tag, body, "compose.release.yml", "SHA256SUMS", "agentctl-linux-amd64")
}

func with(r map[string]any, key string, v any) map[string]any { r[key] = v; return r }

func list(t *testing.T, rs ...map[string]any) []listed {
	t.Helper()
	b, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	var out []listed
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestNewer(t *testing.T) {
	var hundred []map[string]any
	for i := range page {
		hundred = append(hundred, full(fmt.Sprintf("v1.%d.0", i), ""))
	}
	for _, c := range []struct {
		name, current string
		list          []map[string]any
		want          string // versions with their marks
		level         string
		more          bool
	}{
		{"the latest", "v0.41.0", []map[string]any{full("v0.41.0", ""), full("v0.40.0", "## Security\n")}, "", "", false},
		{"several, out of order", "v0.41.0", []map[string]any{full("v0.41.1", ""), full("v0.43.0", ""), full("v0.42.0", "## Breaking changes\n\n- x")},
			"v0.43.0 v0.42.0:b v0.41.1", Breaking, false},
		{"security before breaking", "0.41.0", []map[string]any{full("v0.43.0", "## security ##\r\n- x"), full("v0.42.0", "a\r\n## BREAKING CHANGES\r\n")},
			"v0.43.0:s v0.42.0:b", Security, false},
		{"ten is after nine", "v0.9.0", []map[string]any{full("v0.10.0", "")}, "v0.10.0", Regular, false},
		{"files on their way", "v0.41.0", []map[string]any{release("v0.42.0", "", "compose.release.yml", "SHA256SUMS:starter")}, "", "", false},
		{"the newest has no files", "v0.41.0", []map[string]any{release("v0.43.0", "## Security\n"), full("v0.42.0", "")}, "v0.42.0", Regular, false},
		{"one in between has none, and what it breaks counts", "v0.41.0",
			[]map[string]any{full("v0.43.0", ""), release("v0.42.0", "## Breaking changes\n")}, "v0.43.0 v0.42.0:b", Breaking, false},
		{"drafts and candidates", "v0.41.0", []map[string]any{with(full("v0.44.0", ""), "draft", true), with(full("v0.43.0", ""), "prerelease", true),
			full("v0.42.0-rc.1", ""), full("nightly", "")}, "", "", false},
		{"a candidate is older than its release", "v0.42.0-rc.2", []map[string]any{full("v0.42.0", ""), full("v0.41.0", "")}, "v0.42.0", Regular, false},
		{"the words elsewhere", "v0.41.0", []map[string]any{full("v0.42.0", "Security\n### Security\n## Security notes\n```\n## Security\n```\n~~~\n## Breaking changes\n~~~\n")},
			"v0.42.0", Regular, false},
		{"after a block of code", "v0.41.0", []map[string]any{full("v0.42.0", "```sh\nx\n```\n## Security")}, "v0.42.0:s", Security, false},
		{"none", "v0.41.0", nil, "", "", false},
	} {
		v, ok := parse(c.current)
		if !ok {
			t.Fatal(c.current)
		}
		got := newer(v, list(t, c.list...))
		var said []string
		for _, r := range got.Releases {
			s := r.Version
			if r.Security || r.Breaking {
				s += ":"
			}
			if r.Security {
				s += "s"
			}
			if r.Breaking {
				s += "b"
			}
			said = append(said, s)
			if r.URL != "https://github.com/charterhq/charter/releases/tag/"+r.Version {
				t.Errorf("%s: a link of the list: %s", c.name, r.URL)
			}
		}
		level := ""
		if got.Level != nil {
			level = *got.Level
		}
		if strings.Join(said, " ") != c.want || level != c.level || got.More != c.more {
			t.Errorf("%s: %v %q more=%v, want %q %q", c.name, said, level, got.More, c.want, c.level)
		}
	}
	v, _ := parse("v0.41.0")
	if got := newer(v, list(t, hundred...)); !got.More || *got.Level != Breaking || len(got.Releases) != page {
		t.Errorf("a full list: more=%v level=%s", got.More, *got.Level)
	}
	v, _ = parse("v1.0.0")
	if got := newer(v, list(t, hundred...)); got.More {
		t.Error("the list reaches this version, nothing is missing")
	}
}

func TestVersions(t *testing.T) {
	for _, s := range []string{"dev", "", "v1.2", "1.2.3.4", "v1.2.3-5-gabc", "v1.2.3-beta", "v1.2.3-rc.0", " v1.2.3"} {
		if _, ok := parse(s); ok {
			t.Errorf("%q is a version", s)
		}
	}
}

func quiet() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// server answers with what say writes and counts the requests.
func server(t *testing.T, say http.HandlerFunc) (*Checker, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { n.Add(1); say(w, r) }))
	t.Cleanup(srv.Close)
	c := New("v0.41.0", true, quiet())
	c.url = srv.URL
	return c, &n
}

func TestAsk(t *testing.T) {
	var mode atomic.Value
	mode.Store("list")
	c, n := server(t, func(w http.ResponseWriter, r *http.Request) {
		if ua := r.Header.Get("User-Agent"); ua != "charter" {
			t.Errorf("the core says who it is: %q", ua)
		}
		switch mode.Load() {
		case "list":
			w.Header().Set("ETag", `"one"`)
			_ = json.NewEncoder(w).Encode([]any{full("v0.42.0", "")})
		case "same":
			if r.Header.Get("If-None-Match") != `"one"` {
				t.Errorf("no etag: %v", r.Header)
			}
			w.WriteHeader(http.StatusNotModified)
		case "limit":
			w.Header().Set("Retry-After", "7200")
			w.WriteHeader(http.StatusForbidden)
		case "broken":
			w.WriteHeader(http.StatusInternalServerError)
		case "garbage":
			_, _ = io.WriteString(w, "<html>")
		case "cut":
			panic(http.ErrAbortHandler)
		}
	})
	now := time.Date(2027, 1, 10, 9, 0, 0, 0, time.UTC)
	c.now = func() time.Time { return now }
	if s := c.State(); s.CheckedAt != nil || s.Check != "on" || s.Releases == nil || s.Level != nil {
		t.Fatalf("before the first answer: %+v", s)
	}
	at := func(s State) time.Time {
		if s.CheckedAt == nil {
			return time.Time{}
		}
		return *s.CheckedAt
	}
	ctx := context.Background()
	if s := c.Ask(ctx); len(s.Releases) != 1 || !at(s).Equal(now) || s.CheckFailed {
		t.Fatalf("the first answer: %+v", s)
	}
	if !c.next.Equal(now.Add(every)) {
		t.Errorf("next in %s", c.next.Sub(now))
	}
	first := now
	now = now.Add(byHand - time.Second)
	if c.Ask(ctx); n.Load() != 1 {
		t.Error("asked again within five minutes")
	}
	for _, m := range []string{"limit", "broken", "garbage", "cut"} {
		mode.Store(m)
		now = now.Add(byHand)
		if s := c.Ask(ctx); len(s.Releases) != 1 || !at(s).Equal(first) || !s.CheckFailed {
			t.Errorf("%s: %+v", m, s)
		}
		want := afterFailure
		if m == "limit" {
			want = 2 * time.Hour
		}
		if got := c.next.Sub(now); got != want {
			t.Errorf("%s: next in %s, want %s", m, got, want)
		}
	}
	mode.Store("same")
	now = now.Add(byHand)
	if s := c.Ask(ctx); len(s.Releases) != 1 || !at(s).Equal(now) || s.CheckFailed {
		t.Errorf("nothing new: %+v", s)
	}
}

func TestRateLimitReset(t *testing.T) {
	c := New("v0.41.0", true, quiet())
	now := time.Unix(1_800_000_000, 0)
	c.now = func() time.Time { return now }
	h := http.Header{}
	h.Set("X-RateLimit-Reset", strconv.FormatInt(now.Add(50*time.Minute).Unix(), 10))
	if got := c.waitOf(h); got != 0 {
		t.Errorf("there are requests left: %s", got)
	}
	h.Set("X-RateLimit-Remaining", "0")
	if got := c.waitOf(h); got != 50*time.Minute {
		t.Errorf("the reset: %s", got)
	}
}

func TestOff(t *testing.T) {
	for _, c := range []struct {
		version string
		on      bool
		want    string
	}{{"v0.41.0", false, "off"}, {"dev", true, "dev"}, {"dev", false, "off"}} {
		k := New(c.version, c.on, quiet())
		k.http = &http.Client{Transport: refuse{t}}
		k.Run(context.Background()) // returns at once
		if s := k.Ask(context.Background()); s.Check != c.want || s.CheckedAt != nil {
			t.Errorf("%+v: %+v", c, s)
		}
	}
}

type refuse struct{ t *testing.T }

func (r refuse) RoundTrip(*http.Request) (*http.Response, error) {
	r.t.Error("a request went out")
	return nil, io.EOF
}

// TestTogether: a person who leaves does not break the request, and those who ask meanwhile share it.
func TestTogether(t *testing.T) {
	hold := make(chan struct{})
	c, n := server(t, func(w http.ResponseWriter, _ *http.Request) {
		<-hold
		_ = json.NewEncoder(w).Encode([]any{full("v0.42.0", "")})
	})
	ctx, leave := context.WithCancel(context.Background())
	left := make(chan struct{})
	go func() { c.Ask(ctx); close(left) }()
	for n.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	leave()
	<-left
	if s := c.State(); s.CheckFailed {
		t.Error("the one who left failed the check")
	}
	got := make(chan State)
	go func() { got <- c.Ask(context.Background()) }()
	time.Sleep(20 * time.Millisecond)
	close(hold)
	if s := <-got; len(s.Releases) != 1 || n.Load() != 1 {
		t.Errorf("%d requests, %+v", n.Load(), s)
	}
}

type script struct {
	n     int
	start time.Time
	at    []time.Duration
}

func (s *script) RoundTrip(*http.Request) (*http.Response, error) {
	s.n++
	s.at = append(s.at, time.Since(s.start))
	if s.n == 2 {
		return nil, io.ErrUnexpectedEOF
	}
	return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("[]"))}, nil
}

func TestRunPace(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New("v0.41.0", true, quiet())
		s := &script{start: time.Now()}
		c.http = &http.Client{Transport: s}
		ctx, stop := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { c.Run(ctx); close(done) }()
		time.Sleep(3 * time.Hour)
		stop()
		<-done
		want := []time.Duration{time.Minute, 46 * time.Minute, 76 * time.Minute, 121 * time.Minute, 166 * time.Minute}
		if fmt.Sprint(s.at) != fmt.Sprint(want) {
			t.Errorf("asked at %v, want %v", s.at, want)
		}
	})
}
