package run_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/mattermost"
	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// chatServer is a Mattermost with several bots: the direct messages are of one pair, a bot reads only its own, and a
// thread is only in its channel.
type chatServer struct {
	*httptest.Server
	mu    sync.Mutex
	users map[string]string // login by id, a token is the id of its bot
	posts []chatPost
	reads int
	down  bool
}

type chatPost struct{ Bot, Channel, Root, Text string }

func newChatServer(t *testing.T) *chatServer {
	t.Helper()
	s := &chatServer{users: map[string]string{"old": "helper", "new": "charter", "own": "triage-bot", "u-alice": "alice", "u-bob": "bob"}}
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, v any) { _ = json.NewEncoder(w).Encode(v) }
	user := func(w http.ResponseWriter, id string) {
		if login, ok := s.users[id]; ok {
			answer(w, map[string]string{"id": id, "username": login})
			return
		}
		http.Error(w, "no", http.StatusNotFound)
	}
	mux.HandleFunc("GET /api/v4/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if id == "me" {
			id = r.Header.Get("Authorization")
		}
		user(w, id)
	})
	mux.HandleFunc("GET /api/v4/users/username/{login}", func(w http.ResponseWriter, r *http.Request) {
		for id, login := range s.users {
			if login == r.PathValue("login") {
				user(w, id)
				return
			}
		}
		http.Error(w, "no", http.StatusNotFound)
	})
	in := func(bot, channel string) bool {
		pair, direct := strings.CutPrefix(channel, "dm.")
		return channel != "gone" && (!direct || slices.Contains(strings.Split(pair, "."), bot))
	}
	mux.HandleFunc("POST /api/v4/channels/direct", func(w http.ResponseWriter, r *http.Request) {
		var ids []string
		_ = json.NewDecoder(r.Body).Decode(&ids)
		if len(ids) != 2 || ids[0] != r.Header.Get("Authorization") || s.users[ids[1]] == "" {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		answer(w, map[string]string{"id": dm(ids[0], ids[1])})
	})
	mux.HandleFunc("GET /api/v4/channels/{id}", func(w http.ResponseWriter, r *http.Request) {
		s.reads++
		id := r.PathValue("id")
		if !in(r.Header.Get("Authorization"), id) {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		if pair, ok := strings.CutPrefix(id, "dm."); ok {
			answer(w, map[string]string{"id": id, "type": "D", "name": strings.Replace(pair, ".", "__", 1)})
			return
		}
		answer(w, map[string]string{"id": id, "type": "O", "name": id, "display_name": "Name of " + id})
	})
	mux.HandleFunc("POST /api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
		var p struct {
			Channel string `json:"channel_id"`
			Root    string `json:"root_id"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&p)
		bot := r.Header.Get("Authorization")
		if !in(bot, p.Channel) || p.Root != "" && !strings.HasPrefix(p.Root, p.Channel+"/") {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		s.posts = append(s.posts, chatPost{bot, p.Channel, p.Root, p.Message})
		w.WriteHeader(http.StatusCreated)
		answer(w, map[string]string{"id": p.Channel + "/post"})
	})
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.down {
			http.Error(w, "later", http.StatusServiceUnavailable)
			return
		}
		r.Header.Set("Authorization", strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(s.Close)
	return s
}

// dm is the address of the direct messages of two.
func dm(a, b string) string {
	if a > b {
		a, b = b, a
	}
	return "dm." + a + "." + b
}

func (s *chatServer) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

func (s *chatServer) last(t *testing.T) chatPost {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.posts) == 0 {
		t.Fatal("nothing is posted")
	}
	return s.posts[len(s.posts)-1]
}

// with starts a core whose common bot is bot, as after a change of CHARTER_MM_TOKEN; def is the default channel.
func (s *chatServer) with(t *testing.T, pool *pgxpool.Pool, bot, def string) *run.Engine {
	t.Helper()
	drv, _, _, _ := stub.Set(&stub.Model{Outputs: []string{`{"verdict":"x"}`}})
	drv.Channels = map[string]driver.Channel{"chat": mattermost.New(mattermost.Config{URL: s.URL, Token: bot, System: "chat",
		Secret: []byte("s"), Bots: map[string]string{"triage-bot": "own"}})}
	drv.DefaultChannels = map[string]string{"chat": def}
	eng, err := run.New(pool, drv, testConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Start(tenant.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = eng.StopAndCancel(tenant.Background()) })
	return eng
}

func answerOf(t *testing.T, eng *run.Engine, pool *pgxpool.Pool, delivery string, change func(*run.Envelope)) {
	t.Helper()
	env := envelope(delivery, delivery)
	if change != nil {
		change(&env)
	}
	id, _, err := eng.Accept(tenant.Background(), "alert-triage", "triage", env)
	if err != nil {
		t.Fatal(err)
	}
	if st := waitDone(t, pool, id); st != run.StatusOK {
		t.Fatalf("%s: %s %s", delivery, st, runError(t, pool, id))
	}
}

func check(t *testing.T, eng *run.Engine, pending int, lost ...string) {
	t.Helper()
	c, err := eng.CheckPlaces(tenant.Background())
	if c == nil || (err != nil) != (pending > 0) {
		t.Fatalf("%+v %v", c, err)
	}
	var got []string
	for _, l := range c.Lost {
		got = append(got, l.Channel)
	}
	if c.Pending != pending || !slices.Equal(got, lost) {
		t.Errorf("pending %d, unreachable %v; want %d %v", c.Pending, got, pending, lost)
	}
}

// The bot is replaced: the agent goes on writing to the same person, from the next bot, by the same version and
// without a new code, and the settings still name the address that was proved.
func TestAnotherBotSamePerson(t *testing.T) {
	chat, pool, ctx := newChatServer(t), newDB(t), tenant.Background()
	was, now := dm("old", "u-alice"), dm("new", "u-alice")
	applyPackage(t, pool, "1.0.0", sre(advise, run.ConnShadow, func(p *run.Package) { p.Connections["sre"].Channels["shadow"] = was }))
	exec(t, pool, `DELETE FROM connection_live`)
	h := run.Holder{Agent: "alert-triage"}

	eng := chat.with(t, pool, "old", "")
	if at, err := eng.DirectPlace(ctx, "alice"); err != nil || at != was {
		t.Fatalf("%s %v", at, err)
	}
	if err := eng.SendPlaceCode(ctx, h, was); err != nil {
		t.Fatal(err)
	}
	if err := eng.ConfirmPlace(ctx, h, was, placeCode.FindString(chat.last(t).Text), as("alice")); err != nil {
		t.Fatal(err)
	}
	answerOf(t, eng, pool, "before", nil)
	if p := chat.last(t); p.Bot != "old" || p.Channel != was {
		t.Fatalf("before: %+v", p)
	}
	check(t, eng, 0)
	_ = eng.StopAndCancel(ctx)

	eng = chat.with(t, pool, "new", "")
	answerOf(t, eng, pool, "after", nil)
	if p := chat.last(t); p.Bot != "new" || p.Channel != now {
		t.Errorf("after: %+v", p)
	}
	check(t, eng, 0)
	if at, err := eng.HasPlace(ctx, h, now, true, as("alice")); err != nil || at != was {
		t.Errorf("the agent has %q %v, want the address that was proved", at, err)
	}
	second := run.Holder{Object: uuid.New()}
	if at, err := eng.HasPlace(ctx, second, now, true, as("bob")); err != nil || at != "" {
		t.Errorf("somebody else has %q %v", at, err)
	}
	if title := eng.PlaceTitle(ctx, was); title != "@alice" {
		t.Errorf("the title: %q", title)
	}
	var people, versions, linked int
	if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM messenger_people WHERE person = 'u-alice' AND account_id = $1), (SELECT count(*) FROM agent_versions),
		(SELECT count(*) FROM audit_log WHERE action = 'messenger.linked')`, accountOf("alice")).Scan(&people, &versions, &linked); err != nil || people != 1 || versions != 1 || linked != 1 {
		t.Errorf("%d people, %d versions, %d in the log: %v", people, versions, linked, err)
	}
}

func accountOf(name string) uuid.UUID { return as(name).Account }

// Addresses proved before the core kept people are read by the bot that is still in them; a chat that does not answer
// leaves them waiting, one that refuses leaves them unreachable, and what is read is never lost to another bot.
func TestCheckPlaces(t *testing.T) {
	chat, pool, ctx := newChatServer(t), newDB(t), tenant.Background()
	alice, bob := dm("old", "u-alice"), dm("old", "u-bob")
	applyPackage(t, pool, "1.0.0", sre(advise, run.ConnShadow, nil))
	for ch, who := range map[string]string{alice: "alice", bob: "alice", "gone": "bob"} {
		exec(t, pool, `INSERT INTO connection_places (agent, system, channel, confirmed_by, confirmed_at) VALUES ('alert-triage', 'chat', $1, $2, now())`, ch, as(who).Account)
	}
	eng := chat.with(t, pool, "old", dm("old", "u-bob"))
	chat.set(func() { chat.down = true })
	check(t, eng, 4)
	chat.set(func() { chat.down = false })
	check(t, eng, 0, "gone")
	reads := chat.reads
	check(t, eng, 0, "gone")
	if chat.reads > reads+2 {
		t.Errorf("%d more questions about what is known", chat.reads-reads)
	}

	// bob takes over the login of alice: the account stays the person it was
	chat.set(func() { chat.users["u-alice"], chat.users["u-bob"] = "alice.old", "alice" })
	next := chat.with(t, pool, "new", dm("old", "u-bob"))
	check(t, next, 0, "gone")
	var got string
	if err := pool.QueryRow(ctx, `SELECT string_agg(p.person, ',') FROM messenger_people p`).Scan(&got); err != nil || got != "u-alice" {
		t.Errorf("people: %q %v", got, err)
	}
	if err := pool.QueryRow(ctx, `SELECT string_agg(channel || '=' || coalesce(person, '-'), ' ' ORDER BY channel) FROM messenger_places WHERE lost_at IS NULL`).Scan(&got); err != nil ||
		got != alice+"=u-alice "+bob+"=u-bob sre-shadow=-" {
		t.Errorf("places: %q %v", got, err)
	}
}

// Where a message goes: the default channel is a person too, a thread stays when the address does, an agent with its
// own bot writes from it, and an address that came with the event is learned from the first message.
func TestAddress(t *testing.T) {
	chat, pool := newChatServer(t), newDB(t)
	applyPackage(t, pool, "1.0.0", sre(advise, run.ConnActive, func(p *run.Package) { p.Connections["sre"].Channels["shadow"] = "" }))
	old := chat.with(t, pool, "old", dm("old", "u-bob"))
	answerOf(t, old, pool, "default", nil)
	at := dm("old", "u-alice")
	to := func(channel, thread string) func(*run.Envelope) {
		return func(e *run.Envelope) { e.Reply = &driver.Target{Channel: channel, Thread: thread} }
	}
	answerOf(t, old, pool, "thread", to(at, at+"/1"))
	if p := chat.last(t); p.Channel != at || p.Root != at+"/1" {
		t.Errorf("the thread of the same direct messages: %+v", p)
	}
	answerOf(t, old, pool, "team", to("team", "team/1"))
	_ = old.StopAndCancel(tenant.Background())

	next := chat.with(t, pool, "new", dm("old", "u-bob"))
	answerOf(t, next, pool, "default 2", nil)
	if p := chat.last(t); p.Channel != dm("new", "u-bob") || p.Bot != "new" {
		t.Errorf("the default channel: %+v", p)
	}
	answerOf(t, next, pool, "thread 2", to(at, at+"/1"))
	if p := chat.last(t); p.Channel != dm("new", "u-alice") || p.Root != "" {
		t.Errorf("another bot has no such thread: %+v", p)
	}
	answerOf(t, next, pool, "team 2", to("team", "team/1"))
	if p := chat.last(t); p.Channel != "team" || p.Root != "team/1" {
		t.Errorf("a channel stays: %+v", p)
	}
	applyPackage(t, pool, "1.0.1", sre(advise, run.ConnActive, func(p *run.Package) {
		p.Connections["sre"].Channels["shadow"] = ""
		p.Agent.Spec.Identities = []run.Identity{{System: "chat", Account: "triage-bot"}}
	}))
	answerOf(t, next, pool, "own bot", to(at, ""))
	if p := chat.last(t); p.Bot != "own" || p.Channel != dm("own", "u-alice") {
		t.Errorf("the own bot of the agent: %+v", p)
	}
}

// The chat has no direct messages with the person any more: it is a refusal, not something to try again.
func TestPersonGone(t *testing.T) {
	chat := newChatServer(t)
	c := mattermost.New(mattermost.Config{URL: chat.URL, Token: "new"})
	if _, err := c.Direct(t.Context(), "nobody", nil); !errors.Is(err, driver.ErrRejected) {
		t.Errorf("nobody: %v", err)
	}
	if _, err := c.ByLogin(t.Context(), "nobody"); !errors.Is(err, driver.ErrNoPerson) {
		t.Errorf("no such login: %v", err)
	}
	chat.set(func() { chat.down = true })
	if _, err := c.Direct(t.Context(), "u-bob", nil); err == nil || errors.Is(err, driver.ErrRejected) {
		t.Errorf("a chat that is down: %v", err)
	}
	if _, err := c.PersonOf(t.Context(), "team", nil); err == nil || errors.Is(err, driver.ErrPlaceNotFound) {
		t.Errorf("a chat that is down says nothing of an address: %v", err)
	}
}
