package run

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charterhq/charter/internal/driver"
)

func TestPlanMaterials(t *testing.T) {
	spent := func(c []int, p []carried) (n int) {
		for i := range c {
			if p[i].whole {
				n += c[i]
			}
			n += p[i].part
		}
		return n
	}
	for _, tc := range []struct {
		name      string
		free      int
		now, past []int
		whole     int // texts of the message that go whole
		read      int
	}{
		{"all fit", 100_000, []int{20_000, 30_000}, nil, 2, 50_000},
		{"nothing to carry", 100_000, nil, nil, 0, 60_000},
		{"one is too long", 90_000, []int{5_000, 200_000, 5_000}, nil, 2, 30_000},
		{"over what is put at once", 800_000, []int{130_000}, nil, 0, 60_000},
		{"a small window", 3_000, []int{9_000, 9_000}, nil, 0, 1_000},
		{"no room", -500, []int{9_000}, nil, 0, 0},
	} {
		n, p, read := planMaterials(tc.free, tc.now, tc.past)
		whole := 0
		for _, c := range n {
			if c.whole {
				whole++
			}
		}
		if whole != tc.whole || read != tc.read {
			t.Errorf("%s: %d whole, %d to read: %+v", tc.name, whole, read, n)
		}
		if total := spent(tc.now, n) + spent(tc.past, p) + read; total > max(tc.free, 0) {
			t.Errorf("%s: %d tokens in a room of %d", tc.name, total, tc.free)
		}
	}
	// ten texts in windows of all sizes: never more than the room, and with some room each has its ends
	ten := make([]int, 10)
	for i := range ten {
		ten[i] = 40_000
	}
	for _, free := range []int{0, 1_000, 5_000, 20_000, 200_000} {
		n, _, read := planMaterials(free, ten, nil)
		if total := spent(ten, n) + read; total > free {
			t.Errorf("ten texts: %d tokens in %d", total, free)
		}
		if free >= 5_000 && n[0].part == 0 && !n[0].whole {
			t.Errorf("ten texts in %d: named only", free)
		}
	}
	// files of earlier messages take what is left, the newest first, and not all of it
	n, p, _ := planMaterials(200_000, []int{10_000}, []int{20_000, 25_000, 9_000})
	if !n[0].whole || !p[0].whole || p[1].whole || !p[2].whole {
		t.Errorf("earlier files: %+v %+v", n, p)
	}
}

func TestMaterialEnds(t *testing.T) {
	var b strings.Builder
	for i := range 200_000 {
		fmt.Fprintf(&b, "строка %d\n", i)
	}
	for _, text := range []string{b.String()[:300_000], b.String(), strings.Repeat("x", 90_000)} {
		text = strings.ToValidUTF8(text, "")
		m := newMaterial("1", "a.log", "text/plain", text)
		got := m.ends(1000)
		if !utf8.ValidString(got) || tokensOf(got) > 1100 {
			t.Fatalf("the ends take %d tokens", tokensOf(got))
		}
		var left, from int
		head, rest, _ := strings.Cut(got, "\n[Charter: ")
		if _, err := fmt.Sscanf(rest, "%d bytes left out from offset %d", &left, &from); err != nil {
			t.Fatal(err)
		}
		_, tail, _ := strings.Cut(rest, "]\n")
		if from != len(head) || len(head)+left+len(tail) != len(text) || !strings.HasPrefix(text, head) || !strings.HasSuffix(text, tail) {
			t.Fatalf("offset %d, head %d, left %d, tail %d of %d", from, len(head), left, len(tail), len(text))
		}
	}
}

func TestMarkFiles(t *testing.T) {
	in := json.RawMessage(`{"conversation":"c","message":{"text":"x","files":[{"id":"a","type":"text/plain","attached":true},{"id":"b","type":"text/plain","attached":true},{"id":"i","type":"image/png","attached":true}]},"history":[{"role":"user","text":"y","files":[{"id":"c","type":"text/plain","attached":true}]},{"role":"agent","text":"z"}]}`)
	now, past := inputFileRefs(markFiles(in, map[string]carried{"a": {whole: true}, "b": {part: 500}}))
	if !now[0].Attached || now[0].Truncated || !now[1].Attached || !now[1].Truncated || !now[2].Attached || past[0].Attached {
		t.Fatalf("%+v %+v", now, past)
	}
}

// The rule for files leaves programs as they are, and still hides keys.
func TestHideFileKeys(t *testing.T) {
	root := filepath.Join("..", "..", "internal")
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if got := hideFileKeys(string(b)); got != string(b) {
			i := strings.Index(got, HiddenKey)
			t.Errorf("%s: %q", p, string(b)[max(i-10, 0):min(i+60, len(b))])
		}
		return nil
	})
	for _, key := range []string{"sk-" + "proj-4fJk29dLqP0xVbN7wQe", "gl" + "pat-aB3dE6gH9jK2mN5pQ8sT", "aB3dE6gH9jK2mN5pQ8sT1vW4"} {
		if got := hideFileKeys("token = " + key + "\n"); strings.Contains(got, key) || !strings.Contains(got, HiddenKey) {
			t.Errorf("a key is left: %s", got)
		}
	}
}

type fakeTexts map[string]string

func (f fakeTexts) Text(ctx context.Context, id string) (material, string, error) {
	return caseFileTexts{names: map[string]string{id: id + ".log"}, texts: f}.Text(ctx, id)
}
func (f fakeTexts) List(ctx context.Context) ([]textItem, error) {
	return caseFileTexts{texts: f}.List(ctx)
}

func TestReadPort(t *testing.T) {
	long := strings.Repeat("INFO an order is moved\n", 8000)
	text := long + "ERROR code QX-5582 <refused>\n" + long
	one := strings.Repeat(`{"a":1},`, 20_000) + `{"code":"ZR-1140"}` + strings.Repeat(`,{"a":1}`, 20_000)
	port := func(left int) readPort {
		return newReadPort(noTools{}, fakeTexts{"a": text, "b": one, "c": "short"}, &readBudget{left: left}, driver.ToolScope{}, func(m json.RawMessage) json.RawMessage { return m })
	}
	call := func(p readPort, args string) (out struct {
		Files   []readItem
		Found   []foundPlace
		Total   map[string]int
		Stopped string
		Note    string
	}) {
		t.Helper()
		res, err := p.Call(context.Background(), ReadTool, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", args, err)
		}
		if err := json.Unmarshal(res, &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	p := port(50_000)
	f := call(p, `{"find":["error","zr-1140","nowhere"]}`)
	if len(f.Found) != 2 || f.Total["a"] != 1 || f.Total["b"] != 1 || f.Found[0].Line != 8001 || f.Found[0].Offset != len(long) || !strings.Contains(f.Found[0].Text, "<refused>") {
		t.Fatalf("found %+v", f)
	}
	if at := f.Found[1]; !strings.HasPrefix(one[at.Offset:], "ZR-1140") || !strings.Contains(at.Text, "ZR-1140") || utf8.RuneCountInString(at.Text) > findAround {
		t.Fatalf("a file of one line: %+v", at)
	}
	// from the place found, then on by next
	r := call(p, fmt.Sprintf(`{"files":["a"],"offset":%d,"size":100}`, f.Found[0].Offset)).Files[0]
	if !strings.HasPrefix(r.Text, "ERROR code QX-5582") || len(r.Text) != 100 || r.Next != r.To || r.Size != len(text) {
		t.Fatalf("read %+v", r)
	}
	if r := call(p, `{"files":["c"]}`).Files[0]; r.Text != "short" || r.Next != 0 {
		t.Fatalf("a short file: %+v", r)
	}
	if n := call(p, `{}`).Files; len(n) != 3 {
		t.Fatalf("the list: %+v", n)
	}
	// the same again gives no text and ends the calls
	if a := call(p, `{"files":["c"]}`); a.Note == "" || !strings.Contains(a.Note, "already") || len(a.Files) != 0 || !p.AnswerNow() {
		t.Fatalf("again: %+v", a)
	}
	// the budget is of texts: it ends, and the model is told
	small := port(3_000)
	if a := call(small, `{"files":["a","b"]}`); a.Stopped == "" || tokensOf(a.Files[0].Text) > 3_000 {
		t.Fatalf("over the budget: %d files, %q", len(a.Files), a.Stopped)
	}
	for _, bad := range []string{`{"files":["x"]}`, `{"files":["a","b"],"offset":1}`, `{"find":["x"],"offset":1}`, `[]`} {
		if _, err := port(100).Call(context.Background(), ReadTool, json.RawMessage(bad)); err == nil {
			t.Errorf("%s is taken", bad)
		}
	}
	res, _ := port(50_000).Call(context.Background(), ReadTool, json.RawMessage(`{"find":["QX-5582"]}`))
	if b := string(bareRead(res)); strings.Contains(b, "refused") || !strings.Contains(b, "not kept here") {
		t.Fatalf("kept in the journal: %s", b)
	}
}
