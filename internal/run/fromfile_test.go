package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

func fromOp(path string, from map[string]string, more ...map[string]any) string {
	ops := append([]map[string]any{{"op": "put", "field": "package", "id": path, "value": map[string]string{"path": path}, "from": from}}, more...)
	b, _ := json.Marshal(map[string]any{"reply": "done", "state_ops": ops})
	return string(b)
}

// named names knowledge/rules.md in agent.yml: a file nobody names does not load.
var named = map[string]any{"op": "edit", "field": "package", "id": "agent.yml", "old": "  scenarios:\n", "new": "  knowledge: [{path: knowledge/rules.md}]\n  scenarios:\n"}

// A put may name a file of the conversation: the core copies it byte for byte and says where it came from.
// It takes a sent file of this object only, and only into the knowledge.
func TestKnowledgeFromFile(t *testing.T) {
	pool := newDB(t)
	p := writerPackage()
	scn := p.Scenarios["intake"]
	scn.Tools = []string{run.BuiltinFiles}
	p.Scenarios["intake"] = scn
	applyPackage(t, pool, "1.0.0", p)
	upload(t, pool, "alice", "", triage(t, "1.0.0", nil))
	upload(t, pool, "alice", "", triage(t, "1.0.0", func(p, c string) string {
		return strings.ReplaceAll(c, "ticket-triage", "ticket-other")
	}))
	model := &stub.Model{}
	eng := startPublisherWith(t, pool, model)
	ctx := tenant.Background()
	open := func(agent string) (string, string) {
		id, _, err := eng.OpenAgentDraft(ctx, agent, "alert-triage", "platform", as("alice"))
		if err != nil {
			t.Fatal(err)
		}
		conv, _, err := eng.OpenConversation(ctx, id, "", "alice")
		if err != nil {
			t.Fatal(err)
		}
		return id, conv.ID
	}
	send := func(object, conv, name, text string, sent bool) string {
		f, err := eng.UploadFile(ctx, run.Upload{ObjectID: object, ConversationID: conv, By: "alice", Name: name, Data: []byte(text)})
		if err != nil {
			t.Fatal(err)
		}
		if sent {
			model.Outputs = append(model.Outputs, `{"reply":"seen"}`)
			id, _, _, err := eng.Say(ctx, object, conv, uuid.NewString(), "alice", nil, "here", run.Attachments{Files: []string{f.ID}})
			if err != nil {
				t.Fatal(err)
			}
			if s := waitDone(t, pool, id); s != run.StatusOK {
				t.Fatalf("%s: %s", s, runError(t, pool, id))
			}
		}
		return f.ID
	}
	id, conv := open("ticket-triage")
	otherID, otherConv := open("ticket-other")

	text := "# Правила\r\n\r\n" + strings.Repeat("- строка  с пробелами \t\n", 1200) + "Конец"
	rules := send(id, conv, "rules.md", text, true)
	kept := send(id, conv, "draft.md", "not sent", false)
	foreign := send(otherID, otherConv, "other.md", "of another object", true)

	model.Outputs = append(model.Outputs, fromOp("knowledge/rules.md", map[string]string{"file": rules}, named))
	if status, why := say(t, pool, eng, id, conv, "keep it"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	f, err := eng.GetDraftFile(ctx, id, "knowledge/rules.md")
	want := fmt.Sprintf("Source: rules.md, %s\n\n", time.Now().UTC().Format(time.DateOnly)) + text
	if err != nil || f.Draft == nil || *f.Draft != want {
		t.Fatalf("the copy differs from the file: %v", err)
	}

	// of a PDF it is the text of its pages, kept beside the bytes
	pdf := send(id, conv, "scan.txt", "placeholder", true)
	if _, err := pool.Exec(ctx, `UPDATE conversation_files SET kind = 'pdf', name = 'rules.pdf', text = 'text of the pages' WHERE id = $1`, pdf); err != nil {
		t.Fatal(err)
	}
	model.Outputs = append(model.Outputs, fromOp("knowledge/rules.md", map[string]string{"file": pdf}), fromOp("knowledge/rules.md", map[string]string{"file": rules}))
	if status, why := say(t, pool, eng, id, conv, "take the PDF"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	if f, err := eng.GetDraftFile(ctx, id, "knowledge/rules.md"); err != nil || !strings.HasPrefix(*f.Draft, "Source: rules.pdf, ") || !strings.HasSuffix(*f.Draft, "\n\ntext of the pages") {
		t.Fatalf("a PDF: %+v %v", f, err)
	}
	if status, why := say(t, pool, eng, id, conv, "no, the first one"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}

	// the next turn names the file, and has the long copy by its size only
	var in string
	model.Outputs = append(model.Outputs, `{"reply":"seen"}`)
	if status, why := say(t, pool, eng, id, conv, "and now?"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	if err := pool.QueryRow(ctx, `SELECT (input -> 'object')::text FROM runs WHERE object_id = $1 ORDER BY received_at DESC LIMIT 1`, id).Scan(&in); err != nil ||
		!strings.Contains(in, `"attached"`) || !strings.Contains(in, rules) || strings.Contains(in, kept) {
		t.Fatalf("the files of the object in the input: %v %.300s", err, in)
	}
	var got struct {
		State struct {
			Package []struct {
				Path, Content string
				Size          int
			}
		}
	}
	if err := json.Unmarshal([]byte(in), &got); err != nil {
		t.Fatal(err)
	}
	for _, f := range got.State.Package {
		if f.Path == "knowledge/rules.md" && (f.Content != "" || f.Size != len(want)) {
			t.Fatalf("a long file in the input: %d of %d", len(f.Content), f.Size)
		}
	}

	model.Outputs = append(model.Outputs, fromOp("knowledge/rules.md", map[string]string{"file": rules, "first": "Конец"}))
	if status, why := say(t, pool, eng, id, conv, "only the end"); status != run.StatusOK {
		t.Fatalf("%s: %s", status, why)
	}
	if f, err := eng.GetDraftFile(ctx, id, "knowledge/rules.md"); err != nil || !strings.HasSuffix(*f.Draft, "\n\nКонец") || len(*f.Draft) > 100 {
		t.Fatalf("a piece: %+v %v", f, err)
	}

	for name, c := range map[string]struct{ out, why string }{
		"a file not sent":        {fromOp("knowledge/a.md", map[string]string{"file": kept}), "no such file"},
		"a file of other object": {fromOp("knowledge/a.md", map[string]string{"file": foreign}), "no such file"},
		"not an id":              {fromOp("knowledge/a.md", map[string]string{"file": "rules.md"}), "no such file"},
		"not knowledge":          {fromOp(instructions, map[string]string{"file": rules}), "has to be in knowledge/"},
		"out of knowledge":       {fromOp("knowledge/../persona.md", map[string]string{"file": rules}), "has to be in knowledge/"},
		"a line many times":      {fromOp("knowledge/a.md", map[string]string{"file": rules, "first": "- строка  с пробелами"}), "1200 times"},
		"another field": {strings.Replace(fromOp("x", map[string]string{"file": rules}), `"field":"package"`, `"field":"work"`, 1),
			"only a put of a file"},
	} {
		model.Outputs = append(model.Outputs, c.out, c.out, c.out)
		before, _ := eng.GetObject(ctx, id)
		if status, why := say(t, pool, eng, id, conv, name); status != run.StatusOK || !strings.Contains(why, c.why) {
			t.Errorf("%s: %s %s", name, status, why)
		}
		if after, err := eng.GetObject(ctx, id); err != nil || after.Rev != before.Rev {
			t.Errorf("%s: a refused change is in the draft: %v", name, err)
		}
	}
}

// A case brings the texts of the files its input lists: the model gets them and a put takes from them.
func TestEvalKnowledgeFromFile(t *testing.T) {
	pool := newDB(t)
	eng := startPublisherWith(t, pool, &stub.Model{Outputs: []string{fromOp("knowledge/rules.md", map[string]string{"file": "file-1"}, named)}})
	scn := writerPackage().Scenarios["intake"]
	in := json.RawMessage(`{"message":{"text":"keep it","files":[{"id":"file-1","name":"rules.md","type":"text/markdown","attached":true}]},"object":{"state":{"work":"x"}}}`)
	base := triage(t, "1.0.0", nil)
	res, err := eng.Evaluate(tenant.Background(), "alert-triage", scn, nil, nil, in,
		run.EvalOptions{ObjectSchema: json.RawMessage(filesSchema), Base: base, Files: map[string]string{"file-1": "one\ntwo\n"}})
	if err != nil || res.Problem != "" || fmt.Sprint(res.Changed) != "[agent.yml knowledge/rules.md]" {
		t.Fatalf("%+v %v", res, err)
	}
}

// A new draft gets charter.files when it holds a long knowledge file: the input has only its size.
func TestLongKnowledgeOfNewDraft(t *testing.T) {
	pool := newDB(t)
	p := writerPackage()
	scn := p.Scenarios["intake"]
	scn.Tools = []string{run.BuiltinFiles}
	p.Scenarios["intake"] = scn
	p.Object.Schema = strings.Replace(filesSchema, `"x-charter-check":"package",`, "", 1)
	applyPackage(t, pool, "1.0.0", p)
	text := strings.Repeat("a line of rules\n", 1000)
	var got string
	eng := modelEngine(t, pool, func(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
		if strings.Contains(string(req.Input), "a line of rules") {
			got = "the text is in the input"
		} else if req.ToolPort == nil {
			got = "no tool"
		} else if b, err := req.ToolPort.Call(ctx, run.FilesTool, json.RawMessage(`{"path":"knowledge/rules.md"}`)); err != nil || !strings.Contains(string(b), "a line of rules") {
			got = fmt.Sprintf("%.200s %v", b, err)
		}
		return driver.StepResult{Output: json.RawMessage(`{"reply":"read"}`)}, nil
	})
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	item, _ := json.Marshal([]map[string]string{{"id": "k1", "path": "knowledge/rules.md", "content": text}})
	if _, err := eng.EditState(ctx, obj.ID, map[string]run.FieldEdit{"package": {Value: item}}, "alice"); err != nil {
		t.Fatal(err)
	}
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if status, why := say(t, pool, eng, obj.ID, conv.ID, "what do the rules say?"); status != run.StatusOK || got != "" {
		t.Fatalf("%s %s: %s", status, why, got)
	}
}
