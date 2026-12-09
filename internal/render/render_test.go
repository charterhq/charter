package render

import (
	"encoding/json"
	"testing"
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
	problems, warnings, err := Checks(tmpl, run, nil, bad)
	if err != nil {
		t.Fatal(err)
	}
	if len(problems) != 2 || problems[0] != "verdict must be blockers: 1 critical" || problems[1] != "score above 3" {
		t.Fatalf("problems %q", problems)
	}
	if len(warnings) != 1 || warnings[0] != "2 findings, more than 1" {
		t.Fatalf("warnings %q", warnings)
	}
	good := json.RawMessage(`{"verdict":"blockers","score":3,"findings":[{"severity":"critical"}]}`)
	if problems, warnings, err := Checks(tmpl, run, nil, good); err != nil || problems != nil || warnings != nil {
		t.Fatalf("clean result: %q %q %v", problems, warnings, err)
	}
	if _, _, err := Checks(`{{ index .output.findings 5 }}`, run, nil, good); err == nil {
		t.Fatal("a template that fails must return the error")
	}
}
