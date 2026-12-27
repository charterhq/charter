package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/charterhq/charter/internal/audit"
	"github.com/charterhq/charter/internal/object"
)

// The questions of a preparation: what only a person can answer before it goes on. The package writes them with
// a template over the object and says where an answer goes; the core shows them, writes the answers as the words
// of the person and goes on with the preparation, with no turn of a model in between.

// Limits of the questions a template writes and of an answer, in characters.
const (
	maxQuestions    = 10
	maxOptions      = 4
	maxQuestionText = 300
	maxAnswerText   = 2000
)

// Question is a question as people see it. It is open while it has no Answer.
type Question struct {
	ID   string `json:"id"`
	Text string `json:"text"`
	// Hint is what the answer changes, a line.
	Hint    string           `json:"hint,omitempty"`
	Options []QuestionOption `json:"options"`
	// Own: an answer in one's own words is taken beside the options.
	Own bool `json:"own"`
	// About is the field of the state the answer makes more exact, for a window that shows it there.
	About  string `json:"about,omitempty"`
	Answer string `json:"answer,omitempty"`
}

// QuestionOption is an answer to pick; its Label is what is written down.
type QuestionOption struct {
	Label     string `json:"label"`
	Suggested bool   `json:"suggested,omitempty"`
}

// questionDoc is a question as the template writes it.
type questionDoc struct {
	ID      string      `json:"id"`
	Text    string      `json:"text"`
	Hint    string      `json:"hint"`
	Options []optionDoc `json:"options"`
	Own     *bool       `json:"own"`
	About   string      `json:"about"`
	Answer  string      `json:"answer"`
	Write   writeDoc    `json:"write"`
}

type optionDoc struct {
	Label     string `json:"label"`
	Suggested bool   `json:"suggested"`
	// Set are fields of the state the choice settles besides the answer.
	Set map[string]any `json:"set"`
}

// writeDoc says where an answer goes: the text field Field, or the property Answer of the item ID of the
// collection Field; Set are other properties of that item.
type writeDoc struct {
	Field  string         `json:"field"`
	ID     string         `json:"id"`
	Answer string         `json:"answer"`
	Set    map[string]any `json:"set"`
}

// CheckQuestions says what is wrong with what a questions template wrote; nil – it is a list of questions.
func CheckQuestions(text string) error {
	_, err := readQuestions(text)
	return err
}

// readQuestions reads what the template wrote: a JSON array, nothing at all is no questions.
func readQuestions(text string) ([]questionDoc, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	var out []questionDoc
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return nil, fmt.Errorf("questions are not a JSON array: %w", err)
	}
	seen := map[string]bool{}
	open := 0
	kept := out[:0]
	for _, q := range out {
		q.Text = strings.TrimSpace(q.Text)
		switch {
		case q.ID == "" || q.Text == "" || q.Write.Field == "":
			return nil, fmt.Errorf("question %q needs id, text and write.field", q.ID)
		case (q.Write.ID == "") != (q.Write.Answer == ""):
			return nil, fmt.Errorf("question %q: write.id and write.answer go together", q.ID)
		case seen[q.ID]:
			return nil, fmt.Errorf("question %q is there twice", q.ID)
		}
		seen[q.ID] = true
		if q.Answer == "" {
			if open++; open > maxQuestions {
				continue // the rest comes when these are answered
			}
		}
		q.Text, q.Hint = clip(q.Text, maxQuestionText), clip(strings.TrimSpace(q.Hint), maxQuestionText)
		var options []optionDoc
		for _, o := range q.Options {
			o.Label = clip(strings.TrimSpace(o.Label), maxQuestionText)
			if o.Label != "" && len(options) < maxOptions && !slices.ContainsFunc(options, func(x optionDoc) bool { return x.Label == o.Label }) {
				options = append(options, o)
			}
		}
		q.Options = options
		kept = append(kept, q)
	}
	return kept, nil
}

// clip cuts a text to n characters.
func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// own: without options there is nothing to pick, so one's own words are always taken.
func (q questionDoc) own() bool { return q.Own == nil || *q.Own || len(q.Options) == 0 }

func (q questionDoc) shown() Question {
	out := Question{ID: q.ID, Text: q.Text, Hint: q.Hint, Options: []QuestionOption{}, Own: q.own(), About: q.About, Answer: q.Answer}
	for _, o := range q.Options {
		out.Options = append(out.Options, QuestionOption{Label: o.Label, Suggested: o.Suggested})
	}
	return out
}

// questionsOf renders the questions of the preparation of a transition over the object. A template that writes
// no questions hides them and nothing else: the checks of the transition still say what holds it.
func (e *Engine) questionsOf(o objectRow, tr TransitionView, cc checkContext) []questionDoc {
	if tr.Prepare == nil || tr.Prepare.Questions == "" {
		return nil
	}
	d := cc.data(o)
	d.From, d.To = tr.From, tr.To
	text, err := object.RenderView("questions "+tr.To, tr.Prepare.Questions, d)
	var qs []questionDoc
	if err == nil {
		qs, err = readQuestions(text)
	}
	if err != nil {
		e.log.Warn("the questions of a preparation did not render", "agent", o.Agent, "object", o.ID, "to", tr.To, "err", err)
		return nil
	}
	return qs
}

func shownQuestions(qs []questionDoc) []Question {
	out := make([]Question, 0, len(qs))
	for _, q := range qs {
		out = append(out, q.shown())
	}
	return out
}

// Answer is what a person says to a question: the label of an option or their own words.
type Answer struct {
	Option string `json:"option,omitempty"`
	Text   string `json:"text,omitempty"`
}

// Answered is what came of the answers: they are written, whatever the rest says.
type Answered struct {
	// Preparation goes on when no question is left, or is blocked by what is not a question.
	Preparation *Preparation `json:"preparation,omitempty"`
	// Left is how many questions are still open.
	Left int `json:"left"`
	// Refused says why the preparation did not go on.
	Refused string `json:"refused,omitempty"`
}

// QuestionClosedError: a question was answered or changed after the person saw it; Questions are those of now.
type QuestionClosedError struct {
	ID        string
	Questions []Question
}

func (e *QuestionClosedError) Error() string {
	return fmt.Sprintf("question %q is closed or has changed", e.ID)
}

// ErrNoRole: the caller sees the object and has no role on it.
var ErrNoRole = errors.New("only a person with a role on the object answers")

// AnswerQuestions writes the answers of a person to the questions of the preparation to stage to and goes on with
// it when none is left. rev is the revision the person saw: an answer to a question that changed since is
// refused with those of now, and nothing is written.
func (e *Engine) AnswerQuestions(ctx context.Context, objectID, to string, rev int64, answers map[string]Answer, who audit.Actor) (Answered, error) {
	var out Answered
	tx, err := e.pool.Begin(ctx)
	if err != nil {
		return out, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	o, err := e.loadObject(ctx, tx, objectID, true)
	if err != nil {
		return out, err
	}
	var role bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM object_members WHERE object_id = $1 AND account_id = $2)`,
		o.ID, nullAccount(who.Account)).Scan(&role); err != nil {
		return out, err
	}
	switch {
	case !role:
		return out, ErrNoRole
	case o.ArchivedAt != nil:
		return out, ErrArchived
	case o.frozen():
		return out, ErrFrozen
	}
	tr, ok := o.prepared(to)
	if !ok {
		return out, ErrNoPreparation
	}
	if p, err := preparationNow(ctx, tx, o.ID); err != nil {
		return out, err
	} else if p != nil && p.State == PrepareRunning {
		return out, ErrActionBusy
	}
	cc, err := e.checkContext(ctx, tx, o)
	if err != nil {
		return out, err
	}
	asked := e.questionsOf(o, tr, cc)
	state, changed, err := e.answered(ctx, tx, o, asked, rev, answers)
	if err != nil {
		return out, err
	}
	if err := e.saveState(ctx, tx, o, state, changed, FieldSource{Source: "person", By: who.Name}, nil); err != nil {
		return out, err
	}
	if err := writeAudit(ctx, tx, who, audit.ObjectAnswer, o.ID.String(),
		map[string]any{"to": tr.To, "questions": slices.Sorted(maps.Keys(answers))}); err != nil {
		return out, err
	}
	if o, err = e.loadObject(ctx, tx, objectID, true); err != nil {
		return out, err
	}
	if cc, err = e.checkContext(ctx, tx, o); err != nil {
		return out, err
	}
	for _, q := range e.questionsOf(o, tr, cc) {
		if q.Answer == "" {
			out.Left++
		}
	}
	if out.Left == 0 {
		if err := e.goOn(ctx, tx, o, tr, who, &out); err != nil {
			return out, err
		}
	}
	return out, tx.Commit(ctx)
}

// goOn starts the preparation after the last answer. A refusal is told and keeps the answers.
func (e *Engine) goOn(ctx context.Context, tx pgx.Tx, o objectRow, tr TransitionView, who audit.Actor, out *Answered) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	p, started, err := e.startPrepare(ctx, sp, o.ID.String(), tr.To, "", who, initiatorOf(who))
	if err == nil {
		if started {
			out.Preparation = &p
		}
		return sp.Commit(ctx)
	}
	if rerr := sp.Rollback(ctx); rerr != nil {
		return rerr
	}
	var notReady *NotReadyError
	var incomplete *IncompleteError
	switch {
	case errors.As(err, &notReady):
		// what else holds it is told where the questions stood
		p = Preparation{ID: uuid.NewString(), To: tr.To, State: PrepareBlocked, Problems: notReady.Problems, By: who.Name}
		out.Preparation = &p
		return p.save(ctx, tx, o.ID, e.now())
	case startRefused(err), errors.As(err, &incomplete):
		out.Refused = err.Error()
		return nil
	}
	return err
}

// answered is the state with the answers in it and the paths they changed.
func (e *Engine) answered(ctx context.Context, tx pgx.Tx, o objectRow, asked []questionDoc, rev int64, answers map[string]Answer) (map[string]any, []string, error) {
	if len(answers) == 0 {
		return nil, nil, &InvalidError{Problems: []string{"answers are required"}}
	}
	state := maps.Clone(o.State)
	var changed, problems []string
	touch := func(path string) {
		if !slices.Contains(changed, path) {
			changed = append(changed, path)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(answers)) {
		i := slices.IndexFunc(asked, func(q questionDoc) bool { return q.ID == id && q.Answer == "" })
		if i < 0 {
			return nil, nil, &QuestionClosedError{ID: id, Questions: shownQuestions(asked)}
		}
		q := asked[i]
		text, set, problem := q.take(answers[id])
		if problem != "" {
			problems = append(problems, fmt.Sprintf("%s: %s", id, problem))
			continue
		}
		if set == nil { // a label is a text of the package
			text, _ = hideKeys(e.mask.In(ctx).String(text))
		}
		path := q.Write.Field
		if q.Write.ID != "" {
			path += "/" + q.Write.ID
		}
		for _, p := range append(slices.Collect(maps.Keys(set)), path) {
			later, err := changedAfter(ctx, tx, o.ID, p, rev)
			if err != nil {
				return nil, nil, err
			}
			if later {
				return nil, nil, &QuestionClosedError{ID: id, Questions: shownQuestions(asked)}
			}
		}
		if q.Write.ID == "" {
			state[q.Write.Field] = text
		} else if !writeItem(state, q.Write, text) {
			return nil, nil, &QuestionClosedError{ID: id, Questions: shownQuestions(asked)}
		}
		touch(path)
		for _, f := range slices.Sorted(maps.Keys(set)) {
			state[f] = set[f]
			touch(f)
		}
	}
	if len(problems) > 0 {
		return nil, nil, &InvalidError{Problems: problems}
	}
	return state, changed, nil
}

// take is what the answer writes: its text and, of an option, the fields it settles (not nil); problem says why
// it is no answer to the question.
func (q questionDoc) take(a Answer) (text string, set map[string]any, problem string) {
	text = strings.TrimSpace(a.Text)
	switch {
	case (a.Option == "") == (text == ""):
		return "", nil, "an answer is an option or a text"
	case a.Option != "":
		i := slices.IndexFunc(q.Options, func(o optionDoc) bool { return o.Label == a.Option })
		if i < 0 {
			return "", nil, "no such option"
		}
		set := q.Options[i].Set
		if set == nil {
			set = map[string]any{}
		}
		return a.Option, set, ""
	case !q.own():
		return "", nil, "pick one of the options"
	case len([]rune(text)) > maxAnswerText:
		return "", nil, fmt.Sprintf("longer than %d characters", maxAnswerText)
	}
	return text, nil, ""
}

// writeItem puts the answer into the item of the collection; false – there is no such item any more.
func writeItem(state map[string]any, w writeDoc, text string) bool {
	items, _ := state[w.Field].([]any)
	i := slices.IndexFunc(items, func(it any) bool {
		m, ok := it.(map[string]any)
		return ok && fmt.Sprint(m["id"]) == w.ID
	})
	if i < 0 {
		return false
	}
	item := maps.Clone(items[i].(map[string]any))
	maps.Copy(item, w.Set)
	item[w.Answer] = text
	items = slices.Clone(items)
	items[i] = item
	state[w.Field] = items
	return true
}

// changedAfter says whether the path, the field it is in or an item under it changed after rev.
func changedAfter(ctx context.Context, tx pgx.Tx, objectID uuid.UUID, path string, rev int64) (bool, error) {
	field, _, _ := strings.Cut(path, "/")
	var later bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM object_fields WHERE object_id = $1 AND rev > $4
		AND (path = $2 OR path = $3 OR starts_with(path, $2 || '/')))`, objectID, path, field, rev).Scan(&later)
	return later, err
}
