package scripts

import (
	"encoding/base64"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// A system writes a key back in many ways: as it is, URL-encoded, in a JSON string with or without an
// escaped slash, in HTML, as the header of basic. None of them reaches the script.
func TestHideKeyForms(t *testing.T) {
	const key = "k3y/with+odd<chars>&0123"
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("user:"+key))
	j, _ := json.Marshal(key)
	js := strings.Trim(string(j), `"`)
	written := []string{key, url.PathEscape(key), url.QueryEscape(key), js, strings.ReplaceAll(js, "/", `\/`), html.EscapeString(key), basic,
		strings.TrimPrefix(basic, "Basic ")}
	body := strings.Join(written, " | ")
	resp := &http.Response{Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}
	_, cred, _ := strings.Cut(basic, " ")
	if !hideKeys(resp, keyForms([]string{key, basic, cred}), 1<<20) {
		t.Fatal("within the limit")
	}
	got, _ := io.ReadAll(resp.Body)
	for _, w := range written {
		if strings.Contains(string(got), w) {
			t.Fatalf("%q stays in %s", w, got)
		}
	}
	if strings.Count(string(got), "[hidden]") != len(written) {
		t.Fatalf("hidden: %s", got)
	}
}
