package mattermost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/tenant"
)

// fakeMM serves users, posts, reactions and a websocket that sends what the test pushes.
type fakeMM struct {
	mu        sync.Mutex
	events    chan string
	posts     []post
	reactions []string
	dials     int
	typing    int
	drop      chan struct{} // closing a connection forces a reconnect
	deaf      bool          // the first connection never reads: pings get no pong, like a half-open socket
}

func (f *fakeMM) handler(t *testing.T) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/users/me", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bot-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(user{ID: "bot-id", Username: "sre-manager", IsBot: true})
	})
	mux.HandleFunc("GET /api/v4/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		_ = json.NewEncoder(w).Encode(user{ID: id, Username: strings.TrimPrefix(id, "u-"), IsBot: id == "u-alertbot"})
	})
	mux.HandleFunc("POST /api/v4/posts", func(w http.ResponseWriter, r *http.Request) {
		var p post
		_ = json.NewDecoder(r.Body).Decode(&p)
		f.mu.Lock()
		f.posts = append(f.posts, p)
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"new"}`))
	})
	mux.HandleFunc("POST /api/v4/users/{id}/typing", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.typing++
		f.mu.Unlock()
	})
	mux.HandleFunc("POST /api/v4/reactions", func(w http.ResponseWriter, r *http.Request) {
		var rc map[string]string
		_ = json.NewDecoder(r.Body).Decode(&rc)
		f.mu.Lock()
		f.reactions = append(f.reactions, rc["post_id"]+":"+rc["emoji_name"])
		f.mu.Unlock()
	})
	mux.HandleFunc("GET /api/v4/websocket", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer bot-token" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = c.CloseNow() }()
		f.mu.Lock()
		f.dials++
		drop, first := f.drop, f.dials == 1
		f.mu.Unlock()
		if f.deaf && first {
			<-r.Context().Done() // holds the connection open and silent
			return
		}
		ctx := c.CloseRead(r.Context()) // answers pings
		_ = c.Write(ctx, websocket.MessageText, []byte(`{"event":"hello","data":{}}`))
		for {
			select {
			case <-ctx.Done():
				return
			case <-drop:
				return
			case ev := <-f.events:
				if err := c.Write(ctx, websocket.MessageText, []byte(ev)); err != nil {
					return
				}
			}
		}
	})
	return mux
}

func posted(channelType string, p wsPost) string {
	pj, _ := json.Marshal(p)
	ev, _ := json.Marshal(map[string]any{"event": "posted", "data": map[string]string{"channel_type": channelType, "post": string(pj)}})
	return string(ev)
}

type fakeInbox struct {
	mu   sync.Mutex
	got  []driver.Incoming
	away int // how many times the core cannot take a message
}

func (i *fakeInbox) Listeners(context.Context) ([]driver.Listener, error) {
	return []driver.Listener{
		{System: DefaultSystem, Account: "sre-manager", Agent: "sre-manager", Connection: "sre", Source: "chat"},
		{System: DefaultSystem, Account: "sre-manager", Agent: "sre-manager", Connection: "qa", Source: "chat", Places: []string{"qa-chan"}},
		{System: "slack", Account: "other", Agent: "x", Connection: "y", Source: "z"},
	}, nil
}

func (i *fakeInbox) Converse(_ context.Context, m driver.Incoming) (string, bool, error) {
	if m.Author == "stranger" {
		return "", m.MessageID == "p8b", driver.ErrForbidden // another core heard p8b first and told them
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.away > 0 {
		i.away--
		return "", false, fmt.Errorf("%w: no database", driver.ErrAway)
	}
	i.got = append(i.got, m)
	return "run-" + m.MessageID, false, nil
}

func (i *fakeInbox) count() int { i.mu.Lock(); defer i.mu.Unlock(); return len(i.got) }

func (i *fakeInbox) last() driver.Incoming {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.got[len(i.got)-1]
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatalf("timeout: %s", what)
}

func TestReceive(t *testing.T) {
	f := &fakeMM{events: make(chan string, 16), drop: make(chan struct{})}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "core-token", Bots: map[string]string{"sre-manager": "bot-token"},
		Refusal: "не могу", PingInterval: 200 * time.Millisecond, RefreshInterval: time.Hour})
	inbox := &fakeInbox{}
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	go func() { _ = c.Receive(ctx, inbox) }()

	// not addressed: plain post, @channel, the bot itself, another bot – all ignored
	f.events <- posted("O", wsPost{ID: "p0", UserID: "u-alice", ChannelID: "c1", Message: "hello all"})
	f.events <- posted("O", wsPost{ID: "p1", UserID: "u-alice", ChannelID: "c1", Message: "@channel deploy"})
	f.events <- posted("O", wsPost{ID: "p2", UserID: "bot-id", ChannelID: "c1", Message: "@sre-manager loop"})
	f.events <- posted("O", wsPost{ID: "p3", UserID: "u-alertbot", ChannelID: "c1", Message: "@sre-manager fire"})
	// addressed in a channel: a new conversation rooted at the post
	f.events <- posted("O", wsPost{ID: "p4", UserID: "u-alice", ChannelID: "c1", Message: "@sre-manager заведи задачу"})
	waitUntil(t, "first message", func() bool { return inbox.count() == 1 })
	m := inbox.last()
	if m.Text != "заведи задачу" || m.Conversation != "p4" || m.Reply.Thread != "p4" || m.Author != "alice" ||
		m.Connection != "sre" || m.MessageID != "p4" {
		t.Fatalf("channel message: %+v", m)
	}
	// a reply in the thread continues the conversation
	f.events <- posted("O", wsPost{ID: "p5", UserID: "u-alice", ChannelID: "c1", RootID: "p4", Message: "@SRE-Manager, да"})
	waitUntil(t, "thread reply", func() bool { return inbox.count() == 2 })
	if m := inbox.last(); m.Conversation != "p4" || m.Reply.Thread != "p4" || m.Text != "да" {
		t.Fatalf("thread reply: %+v", m)
	}
	// a direct message needs no mention; the channel is the conversation
	f.events <- posted("D", wsPost{ID: "p6", UserID: "u-alice", ChannelID: "dm1", Message: "привет"})
	waitUntil(t, "dm", func() bool { return inbox.count() == 3 })
	if m := inbox.last(); m.Conversation != "dm1" || m.Reply.Thread != "" || m.Reply.Channel != "dm1" {
		t.Fatalf("dm: %+v", m)
	}
	// a reply in a thread of the direct messages stays in the same conversation, the answer goes to the thread
	f.events <- posted("D", wsPost{ID: "p6b", UserID: "u-alice", ChannelID: "dm1", RootID: "answer1", Message: "а пункт 3?"})
	waitUntil(t, "dm thread", func() bool { return inbox.count() == 4 })
	if m := inbox.last(); m.Conversation != "dm1" || m.Reply.Thread != "answer1" || m.Reply.Channel != "dm1" {
		t.Fatalf("dm thread: %+v", m)
	}
	// a channel with its own connection
	f.events <- posted("O", wsPost{ID: "p7", UserID: "u-alice", ChannelID: "qa-chan", Message: "@sre-manager test"})
	waitUntil(t, "qa", func() bool { return inbox.count() == 5 })
	if m := inbox.last(); m.Connection != "qa" {
		t.Fatalf("routing: %+v", m)
	}
	// a stranger gets the refusal in the thread, from one core
	f.events <- posted("O", wsPost{ID: "p8b", UserID: "u-stranger", ChannelID: "c1", Message: "@sre-manager пусти"})
	f.events <- posted("O", wsPost{ID: "p8", UserID: "u-stranger", ChannelID: "c1", Message: "@sre-manager дай доступ"})
	waitUntil(t, "refusal", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return len(f.posts) == 1 })
	f.mu.Lock()
	if p := f.posts[0]; p.RootID != "p8" || p.Message != "@stranger не могу" {
		t.Fatalf("refusal: %+v", p)
	}
	if len(f.reactions) != 5 || f.reactions[0] != "p4:eyes" {
		t.Fatalf("reactions: %v", f.reactions)
	}
	// the server drops the connection: the bot reconnects and keeps listening
	close(f.drop)
	f.drop = make(chan struct{})
	f.mu.Unlock()
	waitUntil(t, "reconnect", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.dials >= 2 })
	f.events <- posted("O", wsPost{ID: "p9", UserID: "u-alice", ChannelID: "c1", Message: "@sre-manager снова"})
	waitUntil(t, "after reconnect", func() bool { return inbox.count() == 6 })
}

// Messages that come while the core cannot take them wait for it in their order, and the socket stays: its pings are
// answered meanwhile.
func TestMessagesWaitForTheCore(t *testing.T) {
	f := &fakeMM{events: make(chan string, 16), drop: make(chan struct{})}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "core-token", Bots: map[string]string{"sre-manager": "bot-token"}, PingInterval: 100 * time.Millisecond, RefreshInterval: time.Hour})
	inbox := &fakeInbox{away: 1}
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	go func() { _ = c.Receive(ctx, inbox) }()
	for _, id := range []string{"p1", "p2", "p3"} {
		f.events <- posted("O", wsPost{ID: id, UserID: "u-alice", ChannelID: "c1", Message: "@sre-manager " + id})
	}
	waitUntil(t, "the messages are taken", func() bool { return inbox.count() == 3 })
	inbox.mu.Lock()
	defer inbox.mu.Unlock()
	for i, m := range inbox.got {
		if want := []string{"p1", "p2", "p3"}[i]; m.MessageID != want {
			t.Errorf("message %d is %s, want %s", i, m.MessageID, want)
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.dials != 1 {
		t.Errorf("the socket was opened %d times", f.dials)
	}
}

func TestPostAsAgentBot(t *testing.T) {
	var auth []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = append(auth, r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"x"}`))
	}))
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "core-token", Bots: map[string]string{"sre-manager": "bot-token"}})
	ctx := tenant.Background()
	target := driver.Target{Channel: "c1"}
	_, _ = c.Post(ctx, driver.Message{Agent: "sre-manager", Target: target, Text: "a", Identities: map[string]string{DefaultSystem: "sre-manager"}})
	_, _ = c.Post(ctx, driver.Message{Agent: "alert-triage", Target: target, Text: "b"})
	if len(auth) != 2 || auth[0] != "Bearer bot-token" || auth[1] != "Bearer core-token" {
		t.Fatalf("tokens: %v", auth)
	}
}

func TestStripMention(t *testing.T) {
	for _, c := range []struct {
		in, out string
		named   bool
	}{
		{"@sre-manager hi", "hi", true},
		{"hi @sre-manager", "hi", true},
		{"hi @sre-manager-bot", "hi @sre-manager-bot", false},
		{"mail me@sre-manager.ru", "mail me@sre-manager.ru", false},
		{"@here @sre-manager ok", "@here ok", true},
		{"@sre-manager", "", true},
	} {
		got, named := stripMention(c.in, "sre-manager")
		if got != c.out || named != c.named {
			t.Errorf("%q: got %q %v", c.in, got, named)
		}
	}
}

// A connection that stays open but answers nothing is dropped by the ping and replaced.
func TestHalfOpenSocketReconnects(t *testing.T) {
	f := &fakeMM{events: make(chan string, 4), drop: make(chan struct{}), deaf: true}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "core-token", Bots: map[string]string{"sre-manager": "bot-token"},
		PingInterval: 100 * time.Millisecond, RefreshInterval: time.Hour})
	inbox := &fakeInbox{}
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	go func() { _ = c.Receive(ctx, inbox) }()
	waitUntil(t, "second dial", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.dials >= 2 })
	f.events <- posted("O", wsPost{ID: "p1", UserID: "u-alice", ChannelID: "c1", Message: "@sre-manager жив?"})
	waitUntil(t, "message after reconnect", func() bool { return inbox.count() == 1 })
}

func TestTypingUntilAnswer(t *testing.T) {
	f := &fakeMM{events: make(chan string, 4), drop: make(chan struct{})}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "core-token", Bots: map[string]string{"sre-manager": "bot-token"},
		RefreshInterval: time.Hour, TypingInterval: 30 * time.Millisecond})
	inbox := &fakeInbox{}
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	go func() { _ = c.Receive(ctx, inbox) }()
	f.events <- posted("O", wsPost{ID: "p1", UserID: "u-alice", ChannelID: "c1", Message: "@sre-manager думай"})
	waitUntil(t, "typing repeats", func() bool { f.mu.Lock(); defer f.mu.Unlock(); return f.typing >= 3 })
	_, err := c.AskApproval(ctx, driver.ApprovalRequest{Message: driver.Message{Agent: "sre-manager",
		Target: driver.Target{Channel: "c1", Thread: "p1"}, Text: "Черновик: заголовок X",
		Identities: map[string]string{DefaultSystem: "sre-manager"}}, WaitID: "w1", Fingerprint: "fp", Deadline: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := f.typing
	last := f.posts[len(f.posts)-1]
	f.mu.Unlock()
	if last.Message != "Черновик: заголовок X" || last.RootID != "p1" {
		t.Fatalf("approval post: %+v", last)
	}
	time.Sleep(150 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.typing > n+1 {
		t.Fatalf("typing must stop after the answer: %d -> %d", n, f.typing)
	}
}

// The answer another core posts ends "typing" of the core that took the message.
func TestTypingEndsWithTheAnswerOfAnotherCore(t *testing.T) {
	f := &fakeMM{events: make(chan string, 4), drop: make(chan struct{})}
	srv := httptest.NewServer(f.handler(t))
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "core-token", Bots: map[string]string{"sre-manager": "bot-token"},
		RefreshInterval: time.Hour, TypingInterval: 30 * time.Millisecond})
	ctx, cancel := context.WithCancel(tenant.Background())
	defer cancel()
	go func() { _ = c.Receive(ctx, &fakeInbox{}) }()
	typed := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.typing }
	f.events <- posted("O", wsPost{ID: "p1", UserID: "u-alice", ChannelID: "c1", Message: "@sre-manager думай"})
	waitUntil(t, "typing repeats", func() bool { return typed() >= 3 })
	f.events <- posted("O", wsPost{ID: "p2", UserID: "bot-id", ChannelID: "c1", RootID: "p1", Message: "готово"})
	waitUntil(t, "typing ends", func() bool {
		n := typed()
		time.Sleep(150 * time.Millisecond)
		return typed() == n
	})
}

// The direct messages with a person are opened by their login, as the common bot.
func TestDirect(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v4/users/me", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"id":"bot-id"}`)) })
	mux.HandleFunc("GET /api/v4/users/username/{name}", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("name") != "jane.doe" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"id":"u-jane"}`))
	})
	mux.HandleFunc("POST /api/v4/channels/direct", func(w http.ResponseWriter, r *http.Request) {
		var ids []string
		if json.NewDecoder(r.Body).Decode(&ids) != nil || len(ids) != 2 || ids[0] != "bot-id" || ids[1] != "u-jane" || r.Header.Get("Authorization") != "Bearer bot-token" {
			t.Errorf("asked for %v", ids)
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"dm-jane"}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := New(Config{URL: srv.URL, Token: "bot-token"})
	if id, err := c.Direct(t.Context(), "jane.doe"); err != nil || id != "dm-jane" {
		t.Fatalf("%q %v", id, err)
	}
	if _, err := c.Direct(t.Context(), "nobody"); err == nil {
		t.Fatal("a person the chat does not know")
	}
}

// A channel is found by a link or a name, among those of the bot; a closed one only for who is in it, and every other
// case is the same refusal.
func TestFind(t *testing.T) {
	mux := http.NewServeMux()
	answer := func(path, body string) {
		mux.HandleFunc("GET /chat/api/v4"+path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(body)) })
	}
	answer("/users/me", `{"id":"bot-id","username":"charter"}`)
	answer("/users/me/teams", `[{"id":"t1","name":"ops"},{"id":"t2","name":"sales"}]`)
	dm := `{"id":"dm","type":"D","name":"bot-id__u-jane"}`
	answer("/users/me/teams/t1/channels", `[{"id":"open","type":"O","name":"test2","display_name":"Test Two"},{"id":"closed","type":"P","name":"secret","display_name":"Secret Ops"},{"id":"d1","type":"O","name":"daily","display_name":"Daily"},`+dm+`]`)
	answer("/users/me/teams/t2/channels", `[{"id":"d2","type":"P","name":"daily","display_name":"Daily"},`+dm+`]`)
	answer("/users/username/jane.doe", `{"id":"u-jane"}`)
	answer("/users/username/john.roe", `{"id":"u-john"}`)
	answer("/users/u-jane", `{"username":"jane.doe"}`)
	answer("/channels/closed/members/u-jane", `{"user_id":"u-jane"}`)
	answer("/channels/d2/members/u-jane", `{"user_id":"u-jane"}`)
	answer("/channels/open", `{"id":"open","type":"O","display_name":"Test Two"}`)
	answer("/channels/dm", dm)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := srv.URL + "/chat"
	c := New(Config{URL: base, Token: "bot-token"})
	const id = "abcdefghijklmnopqrstuvwx12"
	for _, x := range []struct {
		ref, login, id string
		err            error
	}{
		{"test2", "", "open", nil},
		{"~Test2", "john.roe", "open", nil},
		{"test two", "", "open", nil},
		{base + "/ops/channels/test2", "", "open", nil},
		{id, "john.roe", id, nil},
		{"secret", "jane.doe", "closed", nil},
		{base + "/ops/channels/secret", "jane.doe", "closed", nil},
		{"daily", "john.roe", "d1", nil},
		{"daily", "jane.doe", "", driver.ErrPlaceAmbiguous},
		{base + "/sales/channels/daily", "jane.doe", "d2", nil},
		{"secret", "john.roe", "", driver.ErrPlaceNotFound},
		{"secret", "nobody", "", driver.ErrPlaceNotFound},
		{"secret", "", "", driver.ErrPlaceNotFound},
		{"nothing", "jane.doe", "", driver.ErrPlaceNotFound},
		{"bot-id__u-jane", "jane.doe", "", driver.ErrPlaceNotFound},
		{"https://elsewhere.example.com/chat/ops/channels/test2", "jane.doe", "", driver.ErrPlaceNotFound},
		{base + "/ops/pl/postid", "jane.doe", "", driver.ErrPlaceNotFound},
		{"#", "jane.doe", "", driver.ErrPlaceNotFound},
	} {
		if p, err := c.Find(t.Context(), x.ref, x.login); p.ID != x.id || !errors.Is(err, x.err) || err != nil && x.err == nil {
			t.Errorf("%q for %q: %+v %v, want %q %v", x.ref, x.login, p, err, x.id, x.err)
		}
	}
	for id, want := range map[string]string{"open": "Test Two", "dm": "@jane.doe"} {
		if got, err := c.Title(t.Context(), id); err != nil || got != want {
			t.Errorf("title of %s: %q %v", id, got, err)
		}
	}
	if bot, err := c.Bot(t.Context()); err != nil || bot != "charter" {
		t.Errorf("bot %q %v", bot, err)
	}
}
