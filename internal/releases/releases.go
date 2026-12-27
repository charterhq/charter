// Package releases knows which releases of Charter are newer than this core. It asks the public list of releases
// and sends nothing about the installation.
package releases

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

const repo = "https://github.com/charterhq/charter"

// listURL is where the releases are listed. Only a build changes it (-ldflags -X), for a check on a stand: a
// setting would let someone show people a list of their own.
var listURL = "https://api.github.com/repos/charterhq/charter/releases?per_page=" + strconv.Itoa(page)

const (
	page = 100
	// firstAfter keeps the first request out of the start of the core.
	firstAfter = time.Minute
	every      = 45 * time.Minute
	// afterFailure with every: no more than two requests an hour, whatever the list answers.
	afterFailure = 30 * time.Minute
	// longestWait bounds what the list may ask for in Retry-After.
	longestWait = 6 * time.Hour
	// byHand is how often a person may have the list asked.
	byHand  = 5 * time.Minute
	timeout = 15 * time.Second
	maxBody = 8 << 20
)

// How much a release matters.
const (
	Security = "security"
	Breaking = "breaking"
	Regular  = "regular"
)

// Release is a release newer than this core.
type Release struct {
	Version     string    `json:"version"`
	URL         string    `json:"url"`
	PublishedAt time.Time `json:"published_at"`
	Security    bool      `json:"security"`
	Breaking    bool      `json:"breaking"`
}

// State is what the core knows about newer releases. No releases mean "the latest one" only with Check "on" and a
// CheckedAt: before the first answer the core does not know.
type State struct {
	Check       string     `json:"check"` // on, off, dev
	CheckedAt   *time.Time `json:"checked_at"`
	CheckFailed bool       `json:"check_failed"`
	// Releases are after this version up to the one to install, the newest first.
	Releases []Release `json:"releases"`
	Level    *string   `json:"level"`
	// More: the list is full of newer releases, so there may be others before them.
	More bool `json:"more"`
}

// Checker asks the list now and then and keeps the last answer in memory.
type Checker struct {
	current version
	check   string
	url     string
	http    *http.Client
	log     *slog.Logger
	now     func() time.Time

	mu    sync.Mutex
	state State
	etag  string
	tried time.Time     // the last request, whatever came of it
	next  time.Time     // when the loop asks again
	going chan struct{} // closed when the request on its way is over; nil – there is none
}

// New makes a checker for a core of this version. A build that is not a release has nothing to compare.
func New(current string, on bool, log *slog.Logger) *Checker {
	c := &Checker{check: "on", url: listURL, http: &http.Client{Timeout: timeout}, log: log, now: time.Now}
	v, ok := parse(current)
	switch {
	case !on:
		c.check = "off"
	case !ok:
		c.check = "dev"
	}
	c.current = v
	return c
}

// State is what is known now; it asks nobody.
func (c *Checker) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.state
	s.Check = c.check
	if s.Releases == nil {
		s.Releases = []Release{}
	}
	return s
}

// Run asks until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	if c.check != "on" {
		return
	}
	c.mu.Lock()
	c.next = c.now().Add(firstAfter)
	c.mu.Unlock()
	for {
		c.mu.Lock()
		wait := c.next.Sub(c.now())
		c.mu.Unlock()
		if wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			continue // a person may have asked meanwhile
		}
		if err := c.ask(ctx); err != nil && ctx.Err() == nil {
			c.log.Info("the list of releases did not answer", "err", err)
		}
		if ctx.Err() != nil {
			return
		}
	}
}

// Ask asks the list for a person and says what is known then. Soon after another request it asks nobody.
func (c *Checker) Ask(ctx context.Context) State {
	c.mu.Lock()
	fresh := !c.tried.IsZero() && c.now().Sub(c.tried) < byHand && c.going == nil
	c.mu.Unlock()
	if c.check == "on" && !fresh {
		if err := c.ask(ctx); err != nil && ctx.Err() == nil {
			c.log.Info("the list of releases did not answer", "err", err)
		}
	}
	return c.State()
}

// ask makes one request, or waits for the one on its way. The request outlives a caller that leaves.
func (c *Checker) ask(ctx context.Context) error {
	c.mu.Lock()
	if going := c.going; going != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-going:
			return nil
		}
	}
	done := make(chan struct{})
	c.going, c.tried = done, c.now()
	c.next = c.tried.Add(afterFailure)
	etag := c.etag
	c.mu.Unlock()

	var failed error
	go func() {
		defer close(done)
		got, err := c.fetch(context.WithoutCancel(ctx), etag)
		failed = err
		c.mu.Lock()
		defer c.mu.Unlock()
		c.going = nil
		now := c.now().UTC()
		if err != nil {
			c.state.CheckFailed = true
			c.next = now.Add(max(afterFailure, min(got.wait, longestWait)))
			return
		}
		c.next = now.Add(every)
		if !got.same {
			c.state, c.etag = newer(c.current, got.list), got.etag
		}
		c.state.CheckedAt, c.state.CheckFailed = &now, false
	}()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
		return failed
	}
}

// listed is a release as the list gives it.
type listed struct {
	Tag         string    `json:"tag_name"`
	Draft       bool      `json:"draft"`
	Prerelease  bool      `json:"prerelease"`
	PublishedAt time.Time `json:"published_at"`
	Body        string    `json:"body"`
	Assets      []struct {
		Name  string `json:"name"`
		State string `json:"state"`
	} `json:"assets"`
}

type answer struct {
	list []listed
	etag string
	same bool          // nothing new since etag
	wait time.Duration // how long the list asks to leave it alone
}

func (c *Checker) fetch(ctx context.Context, etag string) (answer, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url, nil)
	if err != nil {
		return answer{}, err
	}
	req.Header.Set("User-Agent", "charter") // no version and nothing of the installation
	req.Header.Set("Accept", "application/vnd.github+json")
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return answer{}, err
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusNotModified && etag != "":
		return answer{same: true}, nil
	case res.StatusCode != http.StatusOK:
		return answer{wait: c.waitOf(res.Header)}, fmt.Errorf("status %d", res.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, maxBody+1))
	if err != nil {
		return answer{}, err
	}
	if len(b) > maxBody {
		return answer{}, errors.New("the answer is too large")
	}
	out := answer{etag: res.Header.Get("ETag")}
	if err := json.Unmarshal(b, &out.list); err != nil {
		return answer{}, fmt.Errorf("the answer is not a list of releases: %w", err)
	}
	return out, nil
}

// waitOf is how long a refusal asks to wait, 0 when it does not say.
func (c *Checker) waitOf(h http.Header) time.Duration {
	if s, err := strconv.Atoi(h.Get("Retry-After")); err == nil && s > 0 {
		return time.Duration(min(s, int(longestWait/time.Second))) * time.Second
	}
	if at, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && h.Get("X-RateLimit-Remaining") == "0" {
		return time.Unix(at, 0).Sub(c.now())
	}
	return 0
}

// newer picks the release to install and what lies between: the newest one with its files, and every release after
// this version up to it. One in between may have no files, but what it breaks comes with the next one.
func newer(current version, list []listed) State {
	type one struct {
		v version
		l listed
	}
	var after []one
	seen := 0
	for _, l := range list {
		v, ok := parse(l.Tag)
		if ok && v.compare(current) > 0 {
			seen++
		}
		if !ok || l.Draft || l.Prerelease || v.candidate != 0 || v.compare(current) <= 0 {
			continue
		}
		after = append(after, one{v, l})
	}
	slices.SortFunc(after, func(a, b one) int { return b.v.compare(a.v) })
	i := slices.IndexFunc(after, func(o one) bool { return o.l.ready() })
	if i < 0 {
		return State{}
	}
	out := State{More: len(list) >= page && seen == len(list)}
	level := Regular
	for _, o := range after[i:] {
		sec, brk := marks(o.l.Body)
		out.Releases = append(out.Releases, Release{Version: o.v.String(), URL: repo + "/releases/tag/" + o.v.String(),
			PublishedAt: o.l.PublishedAt, Security: sec, Breaking: brk})
		switch {
		case sec:
			level = Security
		case brk && level == Regular:
			level = Breaking
		}
	}
	if out.More && level == Regular {
		level = Breaking // nobody has read the notes of those before
	}
	out.Level = &level
	return out
}

// ready: the files are there. They come after the images were checked, some time after the release itself.
func (l listed) ready() bool {
	need := map[string]bool{"compose.release.yml": true, "SHA256SUMS": true}
	for _, a := range l.Assets {
		if a.State == "uploaded" {
			delete(need, a.Name)
		}
	}
	return len(need) == 0
}

var heading = regexp.MustCompile(`(?i)^##[ \t]+(security|breaking changes)[ \t#]*$`)

// marks reads the notes of a release: a section "Security", a section "Breaking changes".
func marks(notes string) (security, breaking bool) {
	fence := ""
	for line := range strings.Lines(notes) {
		line = strings.TrimRight(line, "\r\n")
		trimmed := strings.TrimLeft(line, " ")
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			fence = trimmed[:3]
			continue
		}
		if m := heading.FindStringSubmatch(line); m != nil {
			if strings.EqualFold(m[1], "security") {
				security = true
			} else {
				breaking = true
			}
		}
	}
	return security, breaking
}

// version is X.Y.Z, or a candidate X.Y.Z-rc.N of it, which is older.
type version struct {
	major, minor, patch int
	candidate           int // 0 – a release
}

var versionForm = regexp.MustCompile(`^v?(\d{1,6})\.(\d{1,6})\.(\d{1,6})(?:-rc\.([1-9]\d{0,5}))?$`)

func parse(s string) (version, bool) {
	m := versionForm.FindStringSubmatch(s)
	if m == nil {
		return version{}, false
	}
	n := func(s string) int { i, _ := strconv.Atoi(s); return i }
	return version{n(m[1]), n(m[2]), n(m[3]), n(m[4])}, true
}

func (v version) String() string {
	s := fmt.Sprintf("v%d.%d.%d", v.major, v.minor, v.patch)
	if v.candidate != 0 {
		s += fmt.Sprintf("-rc.%d", v.candidate)
	}
	return s
}

func (v version) compare(o version) int {
	if c := slices.Compare([]int{v.major, v.minor, v.patch}, []int{o.major, o.minor, o.patch}); c != 0 {
		return c
	}
	switch {
	case v.candidate == o.candidate:
		return 0
	case v.candidate == 0:
		return 1
	case o.candidate == 0 || v.candidate < o.candidate:
		return -1
	}
	return 1
}
