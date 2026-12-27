package render

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/quote"
)

func TestHelpers(t *testing.T) {
	out := json.RawMessage(`{"summary":"a  long   text — with dash","items":[
		{"id":"e1","status":"refuted"},{"id":"e2","status":"cause"},{"id":"e3","status":"refuted"},
		{"id":"e4","status":"refuted"},{"id":"e5","status":"symptom"}]}`)
	tpl := `{{ .output.summary | replace "—" "–" | clip 12 }}|` +
		`{{ range .output.items | sortBy "status" (list "cause" "symptom" "refuted") | limitPer "status" (dict "refuted" 2) | take 3 }}{{ .id }},{{ end }}|` +
		`{{ (get (byID .output.items) "e5").status }}|{{ .missing | default "none" }}|{{ round .run.seconds }}`
	got, err := Output(tpl, Run{Seconds: 41.6}, nil, out)
	if err != nil {
		t.Fatal(err)
	}
	if want := "a long text…|e2,e5,e1,|symptom|none|42"; got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestFailedBlock(t *testing.T) {
	msg, ok, err := Failed(`ok{{ define "failed" }}fail: {{ .run.error }}{{ end }}`, Run{Error: "boom"}, nil)
	if err != nil || !ok || msg != "fail: boom" {
		t.Fatalf("msg=%q ok=%v err=%v", msg, ok, err)
	}
	if _, ok, _ := Failed(`ok`, Run{}, nil); ok {
		t.Fatal("no failed block expected")
	}
}

func TestParseRejectsUnknownFunc(t *testing.T) {
	if _, err := Parse("x", `{{ nosuch }}`); err == nil {
		t.Fatal("want parse error")
	}
}

func TestWhere(t *testing.T) {
	out := `{"findings":[{"severity":"critical","t":"a"},{"severity":"minor","t":"b"},{"severity":"critical","t":"c"},"x"]}`
	got, err := Output(`{{ len (where "severity" "critical" .output.findings) }}`, Run{}, nil, json.RawMessage(out))
	if err != nil || got != "2" {
		t.Fatalf("%q %v", got, err)
	}
}

func TestChecks(t *testing.T) {
	const tmpl = `{{- $c := where "severity" "critical" .output.findings -}}
{{- if and $c (ne .output.verdict "blockers") }}verdict must be blockers: {{ len $c }} critical
{{ end -}}
{{- if gt (len .output.findings) .params.max }}warning: {{ len .output.findings }} findings, more than {{ .params.max }}
{{ end -}}
{{- if gt .output.score 3 }}score above 3
{{ end }}
   `
	run := Run{Params: map[string]any{"max": 1}}
	bad := json.RawMessage(`{"verdict":"ok","score":4,"findings":[{"severity":"critical"},{"severity":"minor"}]}`)
	res, err := Checks(tmpl, run, nil, bad, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) != 2 || res.Problems[0] != "verdict must be blockers: 1 critical" || res.Problems[1] != "score above 3" {
		t.Fatalf("problems %q", res.Problems)
	}
	if len(res.Warnings) != 1 || res.Warnings[0] != "2 findings, more than 1" {
		t.Fatalf("warnings %q", res.Warnings)
	}
	good := json.RawMessage(`{"verdict":"blockers","score":3,"findings":[{"severity":"critical"}]}`)
	if res, err := Checks(tmpl, run, nil, good, nil); err != nil || res.Problems != nil || res.Warnings != nil {
		t.Fatalf("clean result: %+v %v", res, err)
	}
	if _, err := Checks(`{{ index .output.findings 5 }}`, run, nil, good, nil); err == nil {
		t.Fatal("a template that fails must return the error")
	}
}

// quote searches a text in what the model got; source narrows the calls by an argument.
func TestChecksQuote(t *testing.T) {
	sources := []quote.Source{
		{Kind: "input", Text: `{"key":"DOC-1"}`},
		{Kind: "call", Tool: "wiki.get_page", Args: map[string]any{"id": "100"}, Text: `{"body":"answers within two seconds"}`},
		{Kind: "call", Tool: "wiki.get_page", Args: map[string]any{"id": "200"}, Text: `{"body":"general rules"}`},
	}
	const tmpl = `{{- range $i, $f := .output.findings }}{{ with quote $f.quote (source "wiki.get_page" "id" $.output.pages) }}finding {{ add $i 1 }}: quote {{ . }}
{{ end }}{{ end -}}`
	out := json.RawMessage(`{"pages":["100"],"findings":[{"quote":"Answers within two seconds."},{"quote":"general rules"},{"quote":"never said"}]}`)
	res, err := Checks(tmpl, Run{}, nil, out, sources)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) != 2 || res.Problems[0] != "finding 2: quote other_source" || res.Problems[1] != "finding 3: quote not_found" {
		t.Fatalf("problems %q", res.Problems)
	}
	if res.QuotesChecked != 3 || res.Quotes[quote.Found] != 1 || res.Quotes[quote.OtherSource] != 1 || res.Quotes[quote.NotFound] != 1 {
		t.Fatalf("quotes %d %v", res.QuotesChecked, res.Quotes)
	}
	if _, err := Checks(`{{ quote "x" 5 }}`, Run{}, nil, out, sources); err == nil {
		t.Fatal("a source that is not a source must fail the template")
	}
}

// A value of a step before stands alone in a template: anything decided by it would be decided by its mark.
func TestStepValues(t *testing.T) {
	for text, want := range map[string]string{
		"plain {{ .output.x }}": "",
		"{{ .steps.create.answer.key }} and {{ $.steps.create.answer.key }} {{- .steps.create.answer.url }}": "create.key create.url",
		"{{ if .output.x }}{{ .steps.a.answer.b }}{{ else }}{{ .steps.a.answer.c }}{{ end }}":                "a.b a.c",
		// a list of the output has a field of that name
		"{{ range .output.items }}{{ .steps }}{{ $.steps.a.answer.b }}{{ end }}": "a.b",
		"{{ if .steps.a.answer.b }}x{{ end }}":                                   "error",
		"{{ .steps.a.answer.b | printf \"%s\" }}":                                "error",
		"{{ clip 5 .steps.a.answer.b }}":                                         "error",
		"{{ $x := .steps.a.answer.b }}{{ $x }}":                                  "error",
		"{{ with .steps.a }}{{ .answer.b }}{{ end }}":                            "error",
		"{{ .steps.a.result.key }}":                                              "error",
		"{{ .steps.a.answer }}":                                                  "error",
		"{{ (index .steps \"a\").answer.b }}":                                    "error",
		"{{ define \"x\" }}{{ if .steps.a.answer.b }}{{ end }}{{ end }}":         "error",
	} {
		got, err := StepValues(text)
		var out []string
		for _, v := range got {
			out = append(out, v.Step+"."+v.Field)
		}
		if s := strings.Join(out, " "); (err != nil) != (want == "error") || err == nil && s != want {
			t.Errorf("%s: %q %v, want %q", text, s, err, want)
		}
	}
}
