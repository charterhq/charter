package render

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestPartsCutsAtThread(t *testing.T) {
	out := json.RawMessage(`{"verdict":"ok","items":[{"id":"a"},{"id":"b"},{"id":" "}]}`)
	tpl := `Verdict: {{ .output.verdict }}
{{ range .output.items }}{{ thread }}item {{ .id }}
{{ end }}{{ thread }}   {{ thread }}tail`
	parts, ok, err := Parts(tpl, "", Run{}, nil, out, nil)
	if err != nil || !ok {
		t.Fatalf("ok=%v err=%v", ok, err)
	}
	want := []string{"Verdict: ok", "item a", "item b", "item", "tail"}
	if !reflect.DeepEqual(parts, want) {
		t.Fatalf("got %q want %q", parts, want)
	}
	joined, err := Output(tpl, Run{}, nil, out)
	if err != nil || joined != strings.Join(want, "\n\n") {
		t.Fatalf("joined %q err=%v", joined, err)
	}
}

func TestPartsWithoutThreadIsOneMessage(t *testing.T) {
	tpl := "  one\n\ntwo  "
	parts, ok, err := Parts(tpl, "", Run{}, nil, nil, nil)
	if err != nil || !ok || !reflect.DeepEqual(parts, []string{"one\n\ntwo"}) {
		t.Fatalf("parts=%q ok=%v err=%v", parts, ok, err)
	}
	if got, _ := Output(tpl, Run{}, nil, nil); got != "one\n\ntwo" {
		t.Fatalf("output %q", got)
	}
}

func TestPartsEmptyMainTakesFirstPart(t *testing.T) {
	parts, _, _ := Parts(`{{ thread }}first{{ thread }}second`, "", Run{}, nil, nil, nil)
	if !reflect.DeepEqual(parts, []string{"first", "second"}) {
		t.Fatalf("got %q", parts)
	}
}

func TestPartsOfABlock(t *testing.T) {
	tpl := `main{{ define "done" }}done{{ thread }}{{ .action.state }}{{ end }}`
	parts, ok, err := Parts(tpl, DoneBlock, Run{}, nil, nil, json.RawMessage(`{"state":"done"}`))
	if err != nil || !ok || !reflect.DeepEqual(parts, []string{"done", "done"}) {
		t.Fatalf("parts=%q ok=%v err=%v", parts, ok, err)
	}
	if _, ok, _ := Parts(tpl, RejectedBlock, Run{}, nil, nil, nil); ok {
		t.Fatal("a missing block is not ok")
	}
}

// No exported function but Parts lets the mark of {{thread}} out: a NUL in Postgres text fails the
// write, and the step would repeat forever.
func TestOnlyPartsSeesTheMark(t *testing.T) {
	tpl := `a{{ thread }}b{{ define "failed" }}f{{ thread }}g{{ end }}{{ define "done" }}d{{ thread }}e{{ end }}`
	var got []string
	s, _ := Output(tpl, Run{}, nil, nil)
	got = append(got, s)
	s, _ = OutputWith(tpl, Run{}, nil, nil, nil)
	got = append(got, s)
	s, _, _ = Block(tpl, DoneBlock, Run{}, nil, nil, nil)
	got = append(got, s)
	s, _, _ = Failed(tpl, Run{}, nil)
	got = append(got, s)
	res, err := Checks(`{{ thread }}x`, Run{}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, res.Problems...)
	for _, s := range got {
		if strings.ContainsRune(s, 0) {
			t.Fatalf("mark leaked: %q", s)
		}
	}
	if got[0] != "a\n\nb" || got[3] != "f\n\ng" {
		t.Fatalf("got %q", got)
	}
}

func TestUsesThread(t *testing.T) {
	for tpl, want := range map[string]bool{
		`a`:              false,
		`a{{ thread }}b`: true,
		`{{ range .x }}{{ if .y }}{{ thread }}{{ end }}{{ end }}`: true,
		`{{ define "done" }}{{ thread }}{{ end }}`:                true,
		`{{ .thread }}`: false,
	} {
		if got := UsesThread(tpl); got != want {
			t.Errorf("%q: got %v", tpl, got)
		}
	}
}
