package api_test

import (
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func upload(t *testing.T, e env, path, token string, body []byte) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, e.srv.URL+path, bytes.NewReader(body))
	authorize(e, req, token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestFilesOverHTTP(t *testing.T) {
	e, _ := setupObjects(t, `{"reply":"I see it."}`)
	code, obj := call(t, e, http.MethodPost, "/v1/agents/builder/objects", "alice-token", map[string]any{"connection": "platform", "title": "a"})
	id, _ := obj["id"].(string)
	if id == "" {
		t.Fatalf("create: %d %v", code, obj)
	}
	_, opened := call(t, e, http.MethodPost, "/v1/objects/"+id+"/conversations", "alice-token", map[string]any{})
	conv := opened["conversation"].(map[string]any)["id"].(string)
	files := "/v1/objects/" + id + "/conversations/" + conv + "/files?name="

	var img bytes.Buffer
	_ = png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 1, 1)))
	code, f := upload(t, e, files+url.QueryEscape("shot.png"), "alice-token", img.Bytes())
	if code != http.StatusCreated || f["kind"] != "image" || f["media_type"] != "image/png" {
		t.Fatalf("upload: %d %v", code, f)
	}
	fid := f["id"].(string)
	code, page := upload(t, e, files+"page.html", "alice-token", []byte("<html><script>alert(1)</script></html>"))
	if code != http.StatusCreated || page["kind"] != "text" {
		t.Fatalf("html: %d %v", code, page)
	}

	if code, out := upload(t, e, files+"a.zip", "alice-token", []byte("PK\x03\x04\x00\x00\x00")); code != http.StatusUnsupportedMediaType || out["code"] != "unsupported_type" {
		t.Fatalf("zip: %d %v", code, out)
	}
	if code, out := upload(t, e, files+"big.png", "alice-token", append(img.Bytes(), make([]byte, 5<<20)...)); code != http.StatusRequestEntityTooLarge || out["code"] != "too_large" {
		t.Fatalf("big image: %d %v", code, out)
	}
	if code, out := upload(t, e, files+"big.log", "alice-token", bytes.Repeat([]byte("a"), 10<<20+1)); code != http.StatusRequestEntityTooLarge || out["limit"] != float64(10<<20) {
		t.Fatalf("big log: %d %v", code, out)
	}
	if code, _ := upload(t, e, files+"x.txt", "bob-token", []byte("x")); code != http.StatusNotFound {
		t.Fatalf("bob uploads: %d", code)
	}

	// links must be http(s); a message may be files only
	msgs := "/v1/objects/" + id + "/conversations/" + conv + "/messages"
	if code, out := call(t, e, http.MethodPost, msgs, "alice-token", map[string]any{"message_id": "m0",
		"parts": []map[string]any{{"type": "link", "url": "javascript:alert(1)"}}}); code != http.StatusUnprocessableEntity || out["code"] != "invalid" {
		t.Fatalf("javascript link: %d %v", code, out)
	}
	code, said := call(t, e, http.MethodPost, msgs, "alice-token", map[string]any{"message_id": "m1",
		"parts": []map[string]any{{"type": "file", "id": fid}, {"type": "file", "id": page["id"]}, {"type": "link", "url": "https://example.com/x"}}})
	if code != http.StatusAccepted {
		t.Fatalf("say: %d %v", code, said)
	}
	if code, out := call(t, e, http.MethodPost, msgs, "alice-token", map[string]any{"message_id": "m2",
		"parts": []map[string]any{{"type": "file", "id": fid}}}); code != http.StatusUnprocessableEntity || out["code"] != "invalid" {
		t.Fatalf("send twice: %d %v", code, out)
	}
	_, list := call(t, e, http.MethodGet, msgs, "alice-token", nil)
	var parts []any
	for _, m := range list["messages"].([]any) {
		if m.(map[string]any)["role"] == "user" {
			parts = m.(map[string]any)["parts"].([]any)
		}
	}
	if len(parts) != 3 || parts[0].(map[string]any)["name"] != "shot.png" || parts[2].(map[string]any)["url"] != "https://example.com/x" {
		t.Fatalf("parts %v", parts)
	}

	get := func(fid, token string) *http.Response {
		req, _ := http.NewRequest(http.MethodGet, e.srv.URL+"/v1/objects/"+id+"/files/"+fid, nil)
		authorize(e, req, token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}
	resp := get(fid, "alice-token")
	body, _ := io.ReadAll(resp.Body)
	h := resp.Header
	if resp.StatusCode != http.StatusOK || !bytes.Equal(body, img.Bytes()) || h.Get("Content-Type") != "image/png" ||
		!strings.HasPrefix(h.Get("Content-Disposition"), "inline") || h.Get("X-Content-Type-Options") != "nosniff" ||
		!strings.Contains(h.Get("Content-Security-Policy"), "sandbox") || h.Get("ETag") == "" {
		t.Fatalf("download: %d %v", resp.StatusCode, h)
	}
	resp = get(page["id"].(string), "alice-token")
	if ct := resp.Header.Get("Content-Type"); ct != "text/plain; charset=utf-8" || !strings.HasPrefix(resp.Header.Get("Content-Disposition"), "attachment") {
		t.Fatalf("html served as %s, %s", ct, resp.Header.Get("Content-Disposition"))
	}
	if resp := get(fid, "bob-token"); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bob downloads: %d", resp.StatusCode)
	}

	// a draft: deleted by its uploader, not after it is sent
	code, d := upload(t, e, files+"d.txt", "alice-token", []byte("draft"))
	if code != http.StatusCreated {
		t.Fatal(code)
	}
	if code, _ := call(t, e, http.MethodDelete, "/v1/objects/"+id+"/files/"+d["id"].(string), "alice-token", nil); code != http.StatusNoContent {
		t.Fatalf("delete draft: %d", code)
	}
	if code, out := call(t, e, http.MethodDelete, "/v1/objects/"+id+"/files/"+fid, "alice-token", nil); code != http.StatusConflict || out["code"] != "sent" {
		t.Fatalf("delete sent: %d %v", code, out)
	}
}
