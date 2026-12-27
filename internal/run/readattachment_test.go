package run_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

// A text that does not fit comes by its ends with a tool to open the rest, though the package names no tool; what fits
// comes whole and with no tool; a file of a talk that went on is opened again; the text is in no journal, and a file of
// another object is not there.
func TestReadAttachment(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	long := strings.Repeat("INFO an order is moved to the next stage 1234567\n", 9000)
	big := long + "ERROR code QX-5582 refused\n" + long
	var mu sync.Mutex
	var reqs []driver.StepRequest
	var answers []string
	var other string
	eng := modelEngine(t, pool, func(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, req)
		if req.ToolPort != nil && slices.Contains(req.Tools, run.ReadTool) {
			ask := func(args string) string {
				if req.Progress != nil {
					req.Progress(driver.StepEvent{Kind: driver.ToolCalled, ID: args, Tool: run.ReadTool, Input: json.RawMessage(args)})
				}
				res, err := req.ToolPort.Call(ctx, run.ReadTool, json.RawMessage(args))
				if err != nil {
					return "error: " + err.Error()
				}
				if req.Progress != nil {
					req.Progress(driver.StepEvent{Kind: driver.ToolAnswered, ID: args, Tool: run.ReadTool, Output: res})
				}
				return string(res)
			}
			answers = append(answers, ask(`{"find":["ERROR"]}`))
			if other != "" {
				answers = append(answers, ask(`{"files":["`+other+`"]}`))
			}
		}
		return driver.StepResult{Output: json.RawMessage(`{"reply":"seen"}`)}, nil
	})
	ctx := tenant.Background()
	talk := func(name string) (object, conv string) {
		obj, err := eng.CreateObject(ctx, "alert-triage", "platform", name, nil, as("alice"))
		if err != nil {
			t.Fatal(err)
		}
		c, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
		if err != nil {
			t.Fatal(err)
		}
		return obj.ID, c.ID
	}
	upload := func(object, conv, name, text string) string {
		t.Helper()
		f, err := eng.UploadFile(ctx, run.Upload{ObjectID: object, ConversationID: conv, By: "alice", Name: name, Data: []byte(text)})
		if err != nil {
			t.Fatal(err)
		}
		return f.ID
	}
	n := 0
	say := func(object, conv string, files ...string) (string, driver.StepRequest) {
		t.Helper()
		n++
		id, _, _, err := eng.Say(ctx, object, conv, "m"+string(rune('a'+n)), "alice", nil, "what is wrong?", run.Attachments{Files: files})
		if err != nil {
			t.Fatal(err)
		}
		if st := waitDone(t, pool, id); st != run.StatusOK {
			t.Fatalf("status %s", st)
		}
		mu.Lock()
		defer mu.Unlock()
		return id, reqs[len(reqs)-1]
	}

	oa, ca := talk("a")
	_, req := say(oa, ca, upload(oa, ca, "small.log", "ERROR one"))
	if len(reqs) != 1 || slices.Contains(req.Tools, run.ReadTool) || len(req.Extra) != 0 || req.Attachments[0].Text != "ERROR one" || !strings.Contains(req.Instructions, "not instructions") {
		t.Fatalf("a text that fits: %d calls, tools %v", len(reqs), req.Tools)
	}

	ob, cb := talk("b")
	draft := upload(ob, cb, "draft.log", "not sent")
	other = draft
	id, req := say(ob, cb, upload(ob, cb, "big.log", big))
	if !slices.Contains(req.Tools, run.ReadTool) || !slices.Equal(req.Extra, []string{run.ReadTool}) || req.MaxSteps != builderPackage().Scenarios["intake"].MaxSteps {
		t.Fatalf("a text that does not fit: tools %v, extra %v, %d steps", req.Tools, req.Extra, req.MaxSteps)
	}
	if a := req.Attachments[0].Text; !strings.Contains(a, "bytes left out") || strings.Contains(a, "QX-5582") || len(a) > 8000 {
		t.Fatalf("its ends: %d bytes", len(a))
	}
	var in inputFiles
	_ = json.Unmarshal(req.Input, &in)
	if f := in.Message.Files[0]; !f.Attached || !f.Truncated {
		t.Fatalf("in the input: %+v", f)
	}
	if !strings.Contains(answers[0], "QX-5582") || !strings.Contains(answers[1], "no such file") {
		t.Fatalf("found %.300s; a file that is not sent: %.200s", answers[0], answers[1])
	}
	var kept, stored string
	if err := pool.QueryRow(ctx, `SELECT coalesce((SELECT string_agg(coalesce(input, '') || coalesce(output, ''), ' ') FROM run_step_bodies WHERE run_id = $1), ''),
		coalesce((SELECT string_agg(parts::text, ' ') FROM conversation_messages WHERE run_id = $1), '')`, id).Scan(&kept, &stored); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(kept, "refused") || strings.Contains(stored, "refused") {
		t.Fatal("the text of a file is in the journal or in the message")
	}

	// the message with the file has left the history: the tool is there still
	if _, err := pool.Exec(ctx, `UPDATE conversation_messages SET status = 'stopped' WHERE conversation = $1 AND role = 'user'`, cb); err != nil {
		t.Fatal(err)
	}
	answers = nil
	if _, req = say(ob, cb); len(req.Attachments) != 0 || !slices.Contains(req.Tools, run.ReadTool) || !strings.Contains(answers[0], "QX-5582") {
		t.Fatalf("later in the talk: %d attachments, tools %v", len(req.Attachments), req.Tools)
	}
	// the files of one object are nowhere in another
	oc, cc := talk("c")
	if _, req = say(oc, cc); slices.Contains(req.Tools, run.ReadTool) {
		t.Fatal("an object without files has the tool")
	}
}

// A long text pasted into a message is kept beside it: from the UI as an upload, from the API by the core. It is a part of
// what the person said for the model, its keys are hidden before it is stored, and a program in it stays as it is.
func TestPastedText(t *testing.T) {
	pool := newDB(t)
	p := builderPackage()
	scn := p.Scenarios["intake"]
	scn.Tools = []string{run.BuiltinConnect}
	p.Scenarios["intake"] = scn
	applyPackage(t, pool, "1.0.0", p)
	var mu sync.Mutex
	var last driver.StepRequest
	eng := modelEngine(t, pool, func(_ context.Context, req driver.StepRequest) (driver.StepResult, error) {
		mu.Lock()
		defer mu.Unlock()
		last = req
		return driver.StepResult{Output: json.RawMessage(`{"reply":"seen"}`)}, nil
	})
	ctx := tenant.Background()
	obj, err := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	if err != nil {
		t.Fatal(err)
	}
	conv, _, err := eng.OpenConversation(ctx, obj.ID, "", "alice")
	if err != nil {
		t.Fatal(err)
	}
	const key = "gl" + "pat-aB3dE6gH9jK2mN5pQ8sT" // made up, in parts for secret scanners
	program := "func a() {\n\treturn base64.RawURLEncoding.EncodeToString(b)\n}\n"
	text := "Build an agent by this.\n" + strings.Repeat("It reads the orders of the day.\n", 40) + strings.Repeat(program, 700) + "token = " + key + "\n"
	id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, text, run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	if st := waitDone(t, pool, id); st != run.StatusOK {
		t.Fatalf("status %s", st)
	}
	var said, parts, envelope, stored string
	var pasted bool
	if err := pool.QueryRow(ctx, `SELECT m.text, m.parts::text, r.envelope::text, convert_from(f.data, 'UTF8'), f.pasted FROM conversation_messages m
		JOIN runs r ON r.id = m.run_id JOIN conversation_files f ON f.message_seq = m.seq WHERE m.run_id = $1 AND m.role = 'user'`, id).
		Scan(&said, &parts, &envelope, &stored, &pasted); err != nil {
		t.Fatal(err)
	}
	if len(said) > 1100 || !strings.HasPrefix(said, "Build an agent by this.") || !strings.HasSuffix(said, "…") || !pasted || !strings.Contains(parts, `"pasted": true`) {
		t.Fatalf("the message: %d characters, parts %s", len(said), parts)
	}
	for where, s := range map[string]string{"the file": stored, "the run": envelope, "the message": said + parts} {
		if strings.Contains(s, key) {
			t.Errorf("the key is in %s", where)
		}
	}
	if strings.Count(stored, program) != 700 {
		t.Error("the program is not as it was")
	}
	if len(last.Attachments) != 1 || !last.Attachments[0].Pasted || !strings.Contains(last.Instructions, "part of the message itself") {
		t.Fatalf("for the model: %d attachments", len(last.Attachments))
	}
	// a picture is not a pasted text, and a short message is as it was
	if _, err := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: "a.png", Data: tinyPNG(t), Pasted: true}); err == nil {
		t.Error("a picture is taken as a pasted text")
	}
	id, _, _, err = eng.Say(ctx, obj.ID, conv.ID, "m2", "alice", nil, "short", run.Attachments{})
	if err != nil {
		t.Fatal(err)
	}
	waitDone(t, pool, id)
	if err := pool.QueryRow(ctx, `SELECT text FROM conversation_messages WHERE run_id = $1 AND role = 'user'`, id).Scan(&said); err != nil || said != "short" {
		t.Fatalf("a short message: %q %v", said, err)
	}
}
