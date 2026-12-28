package mattermost

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/signing"
)

// A question about several changes: a button for each of them turns it off and on, and the message is drawn anew. What
// is turned off is kept in the buttons, signed, so two messages about one question do not mix; what falls away with a
// change is asked of the core (Preview).

const (
	// maxToggles is how many changes get a button of their own: more are chosen in the interface.
	maxToggles = 6
	// maxArg and maxStepText bound what a message shows of a change, in runes: the interface has it whole.
	maxArg      = 300
	maxStepText = 900
	maxLabel    = 40
)

// toggle is the decision of the button of a change, beside approve and reject.
const toggle = "toggle"

// Marks of a change that goes and of one that is left out: a pair of one size.
const (
	boxOn  = "✅ "
	boxOff = "⬜ "
)

// question is a question about several changes as a message draws it.
type question struct {
	wait, fp, deadline, link string
	// bot is the account that wrote the message: it draws it anew.
	bot string
	// off are the changes people turned off by hand.
	off   []string
	steps []driver.ApprovalStep
}

func (q question) waiting() []string {
	var out []string
	for _, s := range q.steps {
		if s.State == driver.StepWaiting {
			out = append(out, s.ID)
		}
	}
	return out
}

// text is every change with exactly what goes; cut says that some of it is not whole. A blank line ends each: else a
// line after a quote would be of the quote.
func (q question) text(asked []string) (text string, cut bool) {
	for _, s := range q.steps {
		line, whole := stepLine(s, slices.Contains(asked, s.ID))
		text += line + "\n"
		cut = cut || !whole
	}
	return text, cut
}

// attachment is the question with its buttons. asked are the changes the question was opened with.
func (c *Channel) attachment(q question, asked []string) map[string]any {
	text, cut := q.text(asked)
	ticked := q.waiting()
	toggles := len(asked) > 1 && len(asked) <= maxToggles
	text += c.cfg.ApprovalNote + " " + q.deadline
	if q.link != "" && (cut || len(asked) > maxToggles) {
		text += "\n" + q.link
	}
	actions := []map[string]any{}
	if toggles {
		for i, id := range asked {
			s := q.steps[slices.IndexFunc(q.steps, func(s driver.ApprovalStep) bool { return s.ID == id })]
			on := s.State == driver.StepWaiting
			if !on && !slices.Contains(q.off, id) {
				continue // it went with another: that one brings it back
			}
			mark := boxOff
			if on {
				mark = boxOn
			}
			actions = append(actions, c.press(q, asked, "step"+strconv.Itoa(i), mark+short(s.Title, maxLabel), toggle, id, ticked))
		}
	}
	if len(ticked) > 0 {
		label := c.cfg.ApproveLabel
		if len(ticked) < len(asked) {
			label = fmt.Sprintf("%s %d/%d", label, len(ticked), len(asked))
		}
		b := c.press(q, asked, "approve", label, "approve", "", ticked)
		b["style"] = "primary"
		actions = append(actions, b)
	}
	return map[string]any{"text": text, "actions": append(actions, c.press(q, asked, "reject", c.cfg.RejectLabel, "reject", "", ticked))}
}

// press is a button; its context is signed whole.
func (c *Channel) press(q question, asked []string, id, name, decision, step string, ticked []string) map[string]any {
	ctx := map[string]string{"wait_id": q.wait, "fingerprint": q.fp, "decision": decision, "step": step, "steps": strings.Join(ticked, ","),
		"off": strings.Join(q.off, ","), "asked": strings.Join(asked, ","), "deadline": q.deadline, "link": q.link, "bot": q.bot}
	ctx["sig"] = signing.SignPress(c.cfg.Secret, pressParts(ctx)...)
	return map[string]any{"id": id, "name": name, "type": "button",
		"integration": map[string]any{"url": c.cfg.CallbackURL + "/v1/drivers/" + Name + "/actions/" + q.wait, "context": ctx}}
}

func pressParts(ctx map[string]string) []string {
	return []string{ctx["wait_id"], ctx["fingerprint"], ctx["decision"], ctx["step"], ctx["steps"], ctx["off"], ctx["asked"], ctx["deadline"], ctx["link"], ctx["bot"]}
}

// stepLine is a change in a message: its title and exactly what goes; whole is false when something is cut.
func stepLine(s driver.ApprovalStep, asked bool) (line string, whole bool) {
	title := "**" + inline(s.Title) + "**"
	switch {
	case s.State == driver.StepDone:
		return "✓ " + title + "\n", true
	case s.State != driver.StepWaiting && asked:
		return boxOff + "~~" + inline(s.Title) + "~~ – " + inline(s.Why) + "\n", true
	case s.State != driver.StepWaiting:
		return "✗ " + title + " – " + inline(s.Why) + "\n", true
	}
	line, whole = boxOn+title+"\n", true
	var args map[string]json.RawMessage
	if json.Unmarshal(s.Args, &args) != nil {
		v, all := value(s.Args, s.Later)
		return line + "> " + v + "\n", all
	}
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	size := 0
	for _, k := range keys {
		v, all := value(args[k], s.Later)
		if size += utf8.RuneCountInString(v); size > maxStepText {
			return line + "> …\n", false
		}
		whole = whole && all
		line += "> " + inline(k) + ": "
		if name := s.Shown[k]; name != "" {
			line += "**" + inline(name) + "** "
		}
		line += v + "\n"
	}
	return line, whole
}

// value is what a model wrote as one line of code: no markup of its own and no line that looks like one of ours.
// later are the words for the marks of what a step before is still to give: they stand outside of the code.
func value(raw json.RawMessage, later map[string]string) (string, bool) {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = string(raw)
	}
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' }), " ⏎ ")
	s = strings.ReplaceAll(s, "`", "'")
	s = strings.ReplaceAll(s, "\x01", "")
	marks := slices.Sorted(maps.Keys(later))
	for i, m := range marks {
		s = strings.ReplaceAll(s, m, "\x01"+strconv.Itoa(i)+"\x01")
	}
	if s == "" {
		s = " "
	}
	cut := short(s, maxArg)
	whole := cut == s
	for i, m := range marks {
		cut = strings.ReplaceAll(cut, "\x01"+strconv.Itoa(i)+"\x01", "` **"+inline(later[m])+"** `")
	}
	// a value that is only a mark leaves no code around it
	return strings.ReplaceAll("`"+strings.ReplaceAll(cut, "\x01", "")+"`", "``", ""), whole
}

// inline is a short text of a package or the core in a line of ours.
func inline(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return strings.NewReplacer("*", "", "_", "\\_", "`", "'", "~", "", "[", "(", "]", ")", "@", "@\u200b", "<", "(", ">", ")", "#", "\\#").Replace(s)
}

func short(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

// pressed takes a press of a button of a question about several changes; the signature is checked.
func (c *Channel) pressed(w http.ResponseWriter, r *http.Request, a driver.Approvals, ctx map[string]string, by driver.Person, postID string) {
	list := func(k string) []string { return strings.FieldsFunc(ctx[k], func(r rune) bool { return r == ',' }) }
	q := question{wait: ctx["wait_id"], fp: ctx["fingerprint"], deadline: ctx["deadline"], link: ctx["link"], bot: ctx["bot"], off: list("off")}
	asked := list("asked")
	var err error
	said := ""
	switch ctx["decision"] {
	case toggle:
		if i := slices.Index(q.off, ctx["step"]); i >= 0 {
			q.off = slices.Delete(q.off, i, i+1)
		} else {
			q.off = append(q.off, ctx["step"])
		}
		q.steps, err = a.Preview(r.Context(), q.wait, slices.DeleteFunc(slices.Clone(asked), func(id string) bool { return slices.Contains(q.off, id) }))
	case "approve":
		steps := list("steps")
		q.steps, _ = a.Preview(r.Context(), q.wait, steps) // for the message: what was agreed to stays in it
		if len(steps) == 0 {                               // no button says so: an empty list is a no, never a yes
			http.Error(w, "nothing is agreed to", http.StatusBadRequest)
			return
		}
		err, said = a.ResolveSteps(r.Context(), q.wait, by, q.fp, steps), c.say(c.cfg.ApprovedText, by.Login)
	case "reject":
		q.steps, _ = a.Preview(r.Context(), q.wait, nil)
		err, said = a.Resolve(r.Context(), q.wait, by, q.fp, false), c.say(c.cfg.RejectedText, by.Login)
	default:
		http.Error(w, "unknown decision", http.StatusBadRequest)
		return
	}
	if err != nil {
		c.refuse(w, q.wait, err)
		return
	}
	left, _ := q.text(asked)
	attachment := map[string]any{"text": left + said}
	if ctx["decision"] == toggle {
		attachment = c.attachment(q, asked)
	}
	out := map[string]any{}
	if said != "" {
		out["ephemeral_text"] = said
	}
	// the server puts the whole message in the place of the old one, and a press does not carry its text
	if text, err := c.textOf(r.Context(), q.bot, postID); err != nil {
		c.log().Warn("mattermost: the message of a question is not drawn anew", "wait", q.wait, "err", err)
		if said == "" {
			c.refuse(w, q.wait, err)
			return
		}
	} else {
		out["update"] = map[string]any{"message": text, "props": map[string]any{"attachments": []map[string]any{attachment}}}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

// refuse tells who pressed why it is not taken.
func (c *Channel) refuse(w http.ResponseWriter, wait string, err error) {
	text := ""
	switch {
	case errors.Is(err, driver.ErrWaitClosed):
		text = c.cfg.ClosedText
	case errors.Is(err, driver.ErrFingerprint), errors.Is(err, driver.ErrStepsChanged):
		text = c.cfg.ChangedText
	case errors.Is(err, driver.ErrSameApprover):
		text = c.cfg.SameApproverText
	case errors.Is(err, driver.ErrSuspended):
		text = c.cfg.SuspendedText
	case errors.Is(err, driver.ErrNotYours):
		text = c.cfg.NotYoursText
	default:
		c.log().Error("mattermost: resolve wait", "wait", wait, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// Mattermost shows ephemeral_text to the clicking user only.
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ephemeral_text": text})
}

// textOf is the text of a message of the bot.
func (c *Channel) textOf(ctx context.Context, bot, id string) (string, error) {
	if id == "" || strings.ContainsAny(id, "/?#.") {
		return "", errors.New("the press names no message")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.cfg.URL+"/api/v4/posts/"+id, http.NoBody)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.token(map[string]string{c.cfg.System: bot}))
	resp, err := c.cfg.HTTP.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d: %.200s", resp.StatusCode, bytes.TrimSpace(raw))
	}
	var p struct {
		Message string `json:"message"`
	}
	return p.Message, json.Unmarshal(raw, &p)
}
