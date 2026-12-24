package mattermost

import (
	"context"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/charterhq/charter/internal/driver"
)

// rawID is how Mattermost writes the id of anything.
var rawID = regexp.MustCompile(`^[a-z0-9]{26}$`)

type channelInfo struct {
	ID          string `json:"id"`
	TeamID      string `json:"team_id"`
	Type        string `json:"type"`
	Name        string `json:"name"`
	DisplayName string `json:"display_name"`
}

// public: anybody of the team opens it.
func (c channelInfo) public() bool { return c.Type == "O" }

// Find is the channel a link or a name leads to, among those the common bot is in. See driver.PlaceFinder: a
// closed channel is found only for who is in it, and nothing tells it from one that is not there.
func (c *Channel) Find(ctx context.Context, ref, login string) (driver.Place, error) {
	ref = strings.TrimSpace(ref)
	if rawID.MatchString(ref) {
		return driver.Place{ID: ref}, nil
	}
	team, name, link, err := c.parseRef(ref)
	if err != nil {
		return driver.Place{}, err
	}
	var teams []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
	if err := c.get(ctx, c.cfg.Token, "/api/v4/users/me/teams", &teams); err != nil {
		return driver.Place{}, fmt.Errorf("teams of the bot: %w", err)
	}
	var byName, byTitle []channelInfo
	seen := map[string]bool{}
	for _, t := range teams {
		if link && !strings.EqualFold(t.Name, team) {
			continue
		}
		var all []channelInfo
		if err := c.get(ctx, c.cfg.Token, "/api/v4/users/me/teams/"+url.PathEscape(t.ID)+"/channels", &all); err != nil {
			return driver.Place{}, fmt.Errorf("channels of the bot: %w", err)
		}
		for _, ch := range all {
			// direct messages are listed in every team and are found as the caller's own, never by a name
			if seen[ch.ID] || ch.Type == "D" || ch.Type == "G" {
				continue
			}
			seen[ch.ID] = true
			switch {
			case strings.EqualFold(ch.Name, name) || link && ch.ID == name:
				byName = append(byName, ch)
			case !link && strings.EqualFold(strings.TrimSpace(ch.DisplayName), name):
				byTitle = append(byTitle, ch)
			}
		}
	}
	// several names count only as far as the person sees them
	found, err := c.visible(ctx, append(byName, byTitle...), login)
	if err != nil {
		return driver.Place{}, err
	}
	switch len(found) {
	case 0:
		return driver.Place{}, driver.ErrPlaceNotFound
	case 1:
		return driver.Place{ID: found[0].ID, Title: found[0].DisplayName}, nil
	}
	return driver.Place{}, driver.ErrPlaceAmbiguous
}

// parseRef takes a reference apart: a link to a channel of this chat, or a name, with ~ or # before it as people
// write them.
func (c *Channel) parseRef(ref string) (team, name string, link bool, err error) {
	if !strings.Contains(ref, "://") {
		if name = strings.TrimSpace(strings.TrimLeft(ref, "~#")); name == "" {
			return "", "", false, driver.ErrPlaceNotFound
		}
		return "", name, false, nil
	}
	u, err := url.Parse(ref)
	if err != nil {
		return "", "", false, driver.ErrPlaceNotFound
	}
	own, err := url.Parse(c.cfg.URL)
	// the address is only compared, never opened
	if err != nil || !strings.EqualFold(u.Host, own.Host) {
		return "", "", false, driver.ErrPlaceNotFound
	}
	path, ok := strings.CutPrefix(u.Path, strings.TrimRight(own.Path, "/"))
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if !ok || len(parts) < 3 || parts[1] != "channels" || parts[2] == "" {
		return "", "", false, driver.ErrPlaceNotFound
	}
	return parts[0], parts[2], true, nil
}

// visible are the channels the person may know of: the public ones, and the closed ones they are in.
func (c *Channel) visible(ctx context.Context, all []channelInfo, login string) ([]channelInfo, error) {
	var out []channelInfo
	person := ""
	for _, ch := range all {
		if ch.public() {
			out = append(out, ch)
			continue
		}
		if login == "" {
			continue
		}
		if person == "" {
			var p struct {
				ID string `json:"id"`
			}
			if err := c.get(ctx, c.cfg.Token, "/api/v4/users/username/"+url.PathEscape(login), &p); err != nil || p.ID == "" {
				login = "" // the chat has no such person: closed channels are not theirs
				continue
			}
			person = p.ID
		}
		var m struct {
			UserID string `json:"user_id"`
		}
		// not a member and any other refusal are the same to the person
		if err := c.get(ctx, c.cfg.Token, "/api/v4/channels/"+url.PathEscape(ch.ID)+"/members/"+url.PathEscape(person), &m); err == nil && m.UserID == person {
			out = append(out, ch)
		}
	}
	return out, ctx.Err()
}

// Title is the name of a channel, for direct messages the login of the person.
func (c *Channel) Title(ctx context.Context, id string) (string, error) {
	var ch channelInfo
	if err := c.get(ctx, c.cfg.Token, "/api/v4/channels/"+url.PathEscape(id), &ch); err != nil {
		return "", fmt.Errorf("channel: %w", err)
	}
	if ch.Type != "D" {
		return ch.DisplayName, nil
	}
	var me struct {
		ID string `json:"id"`
	}
	if err := c.get(ctx, c.cfg.Token, "/api/v4/users/me", &me); err != nil {
		return "", fmt.Errorf("users/me: %w", err)
	}
	// the name of direct messages is the ids of the two
	a, b, _ := strings.Cut(ch.Name, "__")
	if a == me.ID {
		a = b
	}
	var person struct {
		Username string `json:"username"`
	}
	if err := c.get(ctx, c.cfg.Token, "/api/v4/users/"+url.PathEscape(a), &person); err != nil {
		return "", fmt.Errorf("user: %w", err)
	}
	return "@" + person.Username, nil
}

// Bot is the login of the common bot.
func (c *Channel) Bot(ctx context.Context) (string, error) {
	var me struct {
		Username string `json:"username"`
	}
	if err := c.get(ctx, c.cfg.Token, "/api/v4/users/me", &me); err != nil {
		return "", fmt.Errorf("users/me: %w", err)
	}
	return me.Username, nil
}
