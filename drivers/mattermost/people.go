package mattermost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/charterhq/charter/internal/driver"
)

// statusError is an answer of the server that is not a success.
type statusError struct {
	code int
	body string
}

func (e *statusError) Error() string { return fmt.Sprintf("HTTP %d: %.200s", e.code, e.body) }

// saidNo says the server refused for good: there is no such thing or the bot may not see it. A bot that is not let in
// (401) is a matter of its token, not of what it asked for.
func saidNo(err error) bool {
	var s *statusError
	return errors.As(err, &s) && (s.code == http.StatusBadRequest || s.code == http.StatusForbidden || s.code == http.StatusNotFound)
}

// Server implements driver.People: the address is the server, whoever its bots are.
func (c *Channel) Server() string {
	at := c.cfg.URL
	if u, err := url.Parse(at); err == nil {
		u.Scheme, u.Host = strings.ToLower(u.Scheme), strings.ToLower(u.Host)
		at = u.String()
	}
	return Name + ":" + strings.TrimRight(at, "/")
}

type person struct {
	ID       string `json:"id"`
	Username string `json:"username"`
}

func (c *Channel) person(ctx context.Context, path string) (driver.Person, error) {
	var p person
	if err := c.get(ctx, c.cfg.Token, "/api/v4/users/"+path, &p); err != nil {
		if saidNo(err) {
			return driver.Person{}, fmt.Errorf("user: %w: %w", err, driver.ErrNoPerson)
		}
		return driver.Person{}, fmt.Errorf("user: %w", err)
	}
	if p.ID == "" {
		return driver.Person{}, driver.ErrNoPerson
	}
	return driver.Person{ID: p.ID, Login: p.Username}, nil
}

// ByLogin implements driver.People.
func (c *Channel) ByLogin(ctx context.Context, login string) (driver.Person, error) {
	if login == "" {
		return driver.Person{}, driver.ErrNoPerson
	}
	return c.person(ctx, "username/"+url.PathEscape(login))
}

// Person implements driver.People.
func (c *Channel) Person(ctx context.Context, id string) (driver.Person, error) {
	return c.person(ctx, url.PathEscape(id))
}

// self is the id of the account of a token; it does not change while the core runs.
func (c *Channel) self(ctx context.Context, token string) (string, error) {
	if id, ok := c.selves.Load(token); ok {
		return id.(string), nil
	}
	var me person
	if err := c.get(ctx, token, "/api/v4/users/me", &me); err != nil {
		return "", fmt.Errorf("users/me: %w", err)
	}
	if me.ID == "" {
		return "", errors.New("users/me: no id")
	}
	c.selves.Store(token, me.ID)
	return me.ID, nil
}

// Direct implements driver.People. The direct messages of the same two are the same, so they are asked for once.
func (c *Channel) Direct(ctx context.Context, person string, ids map[string]string) (string, error) {
	token := c.token(ids)
	key := [2]string{token, person}
	if ch, ok := c.directs.Load(key); ok {
		return ch.(string), nil
	}
	me, err := c.self(ctx, token)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal([]string{me, person})
	if err != nil {
		return "", err
	}
	var ch channelInfo
	if err := c.do(ctx, token, http.MethodPost, "/api/v4/channels/direct", body, &ch); err != nil {
		if saidNo(err) {
			return "", fmt.Errorf("direct channel: %w: %w", err, driver.ErrRejected)
		}
		return "", fmt.Errorf("direct channel: %w", err)
	}
	if ch.ID == "" {
		return "", errors.New("direct channel: no id")
	}
	c.directs.Store(key, ch.ID)
	return ch.ID, nil
}

// PersonOf implements driver.People: the bot that writes there reads it, then the common one.
func (c *Channel) PersonOf(ctx context.Context, channel string, ids map[string]string) (string, error) {
	who, err := c.personOf(ctx, c.token(ids), channel)
	if errors.Is(err, driver.ErrPlaceNotFound) && c.token(ids) != c.cfg.Token {
		return c.personOf(ctx, c.cfg.Token, channel)
	}
	return who, err
}

func (c *Channel) personOf(ctx context.Context, token, channel string) (string, error) {
	var ch channelInfo
	if err := c.get(ctx, token, "/api/v4/channels/"+url.PathEscape(channel), &ch); err != nil {
		if saidNo(err) {
			return "", fmt.Errorf("channel: %w: %w", err, driver.ErrPlaceNotFound)
		}
		return "", fmt.Errorf("channel: %w", err)
	}
	if ch.Type != "D" {
		return "", nil
	}
	me, err := c.self(ctx, token)
	if err != nil {
		return "", err
	}
	// the name of direct messages is the ids of the two; those of two others say nothing of whose they are to the bot
	a, b, _ := strings.Cut(ch.Name, "__")
	switch {
	case a == me && b != me && b != "":
		return b, nil
	case b == me && a != me && a != "":
		return a, nil
	}
	return "", fmt.Errorf("these direct messages are not of the bot: %w", driver.ErrPlaceNotFound)
}
