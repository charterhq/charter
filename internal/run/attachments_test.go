package run_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/charterhq/charter/drivers/stub"
	"github.com/charterhq/charter/internal/driver"
	"github.com/charterhq/charter/internal/files"
	"github.com/charterhq/charter/internal/run"
	"github.com/charterhq/charter/internal/tenant"
)

func tinyPNG(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// modelEngine starts an engine whose model is a function.
func modelEngine(t *testing.T, pool *pgxpool.Pool, f funcModel) *run.Engine {
	t.Helper()
	drv, _, _, _ := stub.Set(&stub.Model{})
	drv.Model = f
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

type inputFiles struct {
	Message struct {
		Files []run.FileRef `json:"files"`
		Links []string      `json:"links"`
	} `json:"message"`
	History []struct {
		Role  string        `json:"role"`
		Files []run.FileRef `json:"files"`
	} `json:"history"`
}

// A person attaches an image and a log: the message carries them as parts, the input lists them, the
// step carries their content, and a sent file cannot be sent again or deleted.
func TestAttachmentsReachTheModel(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	var mu sync.Mutex
	var reqs []driver.StepRequest
	eng := modelEngine(t, pool, func(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
		mu.Lock()
		reqs = append(reqs, req)
		mu.Unlock()
		return driver.StepResult{Output: json.RawMessage(`{"reply":"seen"}`)}, nil
	})
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")

	img, err := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: "shot.png", Data: tinyPNG(t)})
	if err != nil || img.Kind != files.Image || img.MediaType != "image/png" {
		t.Fatalf("upload image: %+v %v", img, err)
	}
	log, err := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: "../app.log", Data: []byte("level=error marker-4711")})
	if err != nil || log.Name != "app.log" || log.Kind != files.Text {
		t.Fatalf("upload log: %+v %v", log, err)
	}
	if _, err := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: "a.zip", Data: []byte("PK\x03\x04\x00\x00")}); !errors.Is(err, files.ErrUnsupported) {
		t.Fatalf("zip: %v", err)
	}
	// a draft is its uploader's only
	if _, err := eng.File(ctx, obj.ID, img.ID, "bob"); !errors.Is(err, run.ErrFileNotFound) {
		t.Fatalf("bob reads a draft: %v", err)
	}

	id, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "what is wrong?",
		run.Attachments{Files: []string{img.ID, log.ID}, Links: []string{"https://example.com/runbook"}})
	if err != nil {
		t.Fatal(err)
	}
	if status := waitDone(t, pool, id); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	msgs, _ := eng.Messages(ctx, obj.ID, conv.ID, run.MessagePage{})
	var p []run.Part
	for _, m := range msgs {
		if m.Role == "user" {
			p = m.Parts
		}
	}
	if len(p) != 3 || p[0].Type != "file" || p[0].ID != img.ID || p[0].Name != "shot.png" || p[0].MediaType != "image/png" ||
		p[1].ID != log.ID || p[2].Type != "link" || p[2].URL != "https://example.com/runbook" {
		t.Fatalf("parts %+v", p)
	}

	req := reqs[0]
	var in inputFiles
	_ = json.Unmarshal(req.Input, &in)
	if len(in.Message.Files) != 2 || !in.Message.Files[0].Attached || in.Message.Links[0] != "https://example.com/runbook" {
		t.Fatalf("input %s", req.Input)
	}
	if strings.Contains(string(req.Input), "marker-4711") {
		t.Fatal("file content in the run input")
	}
	if len(req.Attachments) != 2 || req.Attachments[0].MediaType != "image/png" || len(req.Attachments[0].Data) == 0 ||
		req.Attachments[1].Text != "level=error marker-4711" {
		t.Fatalf("attachments %+v", req.Attachments)
	}

	// sent: anyone who sees the object reads it, nobody sends or deletes it again
	if f, err := eng.File(ctx, obj.ID, img.ID, "bob"); err != nil || f.Size != img.Size {
		t.Fatalf("bob reads a sent file: %v", err)
	}
	var fe *run.FilesError
	if _, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m2", "alice", nil, "again", run.Attachments{Files: []string{img.ID}}); !errors.As(err, &fe) {
		t.Fatalf("second send: %v", err)
	}
	if err := eng.DeleteDraft(ctx, obj.ID, img.ID, "alice"); !errors.Is(err, run.ErrFileSent) {
		t.Fatalf("delete sent: %v", err)
	}

	// the next turn sees the file of the earlier message again
	id2, _, _, _ := eng.Say(ctx, obj.ID, conv.ID, "m3", "alice", nil, "and the left corner?", run.Attachments{})
	if status := waitDone(t, pool, id2); status != run.StatusOK {
		t.Fatalf("status %s", status)
	}
	in = inputFiles{}
	_ = json.Unmarshal(reqs[len(reqs)-1].Input, &in)
	var turnFiles int
	for _, h := range in.History {
		turnFiles += len(h.Files)
	}
	if turnFiles != 2 || len(reqs[len(reqs)-1].Attachments) != 2 {
		t.Fatalf("history %s, %d attachments", reqs[len(reqs)-1].Input, len(reqs[len(reqs)-1].Attachments))
	}
}

// A message with someone else's file fails whole: nothing is sent, the draft stays a draft.
func TestAttachmentsOfAnother(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	eng := modelEngine(t, pool, func(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
		return driver.StepResult{Output: json.RawMessage(`{"reply":"ok"}`)}, nil
	})
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	f, _ := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: "a.txt", Data: []byte("x")})
	var fe *run.FilesError
	if _, _, _, err := eng.Say(ctx, obj.ID, conv.ID, "m1", "bob", nil, "mine", run.Attachments{Files: []string{f.ID}}); !errors.As(err, &fe) {
		t.Fatalf("bob sends alice's file: %v", err)
	}
	msgs, _ := eng.Messages(ctx, obj.ID, conv.ID, run.MessagePage{})
	if m := msgs[len(msgs)-1]; m.Role == "user" {
		t.Fatalf("messages %+v", msgs)
	}
	if err := eng.DeleteDraft(ctx, obj.ID, f.ID, "bob"); !errors.Is(err, run.ErrFileNotFound) {
		t.Fatalf("bob deletes: %v", err)
	}
	if err := eng.DeleteDraft(ctx, obj.ID, f.ID, "alice"); err != nil {
		t.Fatal(err)
	}
}

// Drafts expire after a day; a person cannot keep more than the quota of drafts.
func TestAttachmentDrafts(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	eng := modelEngine(t, pool, func(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
		return driver.StepResult{Output: json.RawMessage(`{"reply":"ok"}`)}, nil
	})
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	for i := range files.DraftsPerUser {
		if _, err := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: fmt.Sprintf("%d.txt", i), Data: []byte("x")}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := eng.UploadFile(ctx, run.Upload{ObjectID: obj.ID, ConversationID: conv.ID, By: "alice", Name: "more.txt", Data: []byte("x")}); !errors.Is(err, run.ErrQuota) {
		t.Fatalf("over quota: %v", err)
	}
	if _, err := pool.Exec(ctx, `UPDATE conversation_files SET created_at = now() - interval '25 hours'`); err != nil {
		t.Fatal(err)
	}
	c, err := eng.CleanupObjects(ctx)
	if err != nil || c.Drafts != int64(files.DraftsPerUser) {
		t.Fatalf("cleanup %+v %v", c, err)
	}
}

// A model that refuses the request is not asked again: the run fails at once.
func TestModelRejectedIsFinal(t *testing.T) {
	pool := newDB(t)
	applyPackage(t, pool, "1.0.0", builderPackage())
	var calls atomic.Int32
	eng := modelEngine(t, pool, func(ctx context.Context, req driver.StepRequest) (driver.StepResult, error) {
		calls.Add(1)
		return driver.StepResult{}, fmt.Errorf("HTTP 400: image input is not supported: %w", driver.ErrRejected)
	})
	ctx := tenant.Background()
	obj, _ := eng.CreateObject(ctx, "alert-triage", "platform", "a", nil, as("alice"))
	conv, _, _ := eng.OpenConversation(ctx, obj.ID, "", "alice")
	id, _, _, _ := eng.Say(ctx, obj.ID, conv.ID, "m1", "alice", nil, "hi", run.Attachments{})
	if status := waitDone(t, pool, id); status != run.StatusFailed {
		t.Fatalf("status %s", status)
	}
	if calls.Load() != 1 {
		t.Fatalf("model asked %d times", calls.Load())
	}
	if ans := lastAnswer(t, eng, obj.ID, conv.ID); ans.Status != "failed" {
		t.Fatalf("answer %+v", ans)
	}
}
