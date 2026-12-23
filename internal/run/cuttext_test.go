package run

import (
	"strings"
	"testing"

	"github.com/charterhq/charter/internal/object"
)

func TestCutText(t *testing.T) {
	const text = "# Rules\r\n\r\n- one\r\n- two  \r\n- one\r\nThe end"
	for _, c := range []struct{ name, first, last, want, problem string }{
		{name: "whole", want: text},
		{name: "piece", first: "# Rules", last: "- two", want: "# Rules\r\n\r\n- one\r\n- two  \r\n"},
		{name: "from a line on", first: "- two", want: "- two  \r\n- one\r\nThe end"},
		{name: "one line", first: "The end", last: "The end", want: "The end"},
		{name: "the last line repeats", first: "- two", last: "- one", want: "- two  \r\n- one\r\n"},
		{name: "a line twice", first: "- one", problem: "2 times"},
		{name: "no line", last: "- three", problem: "no such line"},
		{name: "a part of a line", first: "# Rul", problem: "no such line"},
		{name: "two lines", first: "# Rules\n- one", problem: "no such line"},
		{name: "the other way round", first: "The end", last: "# Rules", problem: "from first on"},
	} {
		got, problem := cutText(text, c.first, c.last)
		if got != c.want || !strings.Contains(problem, c.problem) || (problem == "") != (c.problem == "") {
			t.Errorf("%s: %q %q", c.name, got, problem)
		}
	}
	if _, problem := cutText(" \n", "", ""); !strings.Contains(problem, "no text") {
		t.Errorf("an empty file: %q", problem)
	}
	if _, problem := cutText(strings.Repeat("x", fromLimit+1), "", ""); !strings.Contains(problem, "take the piece") {
		t.Errorf("a long file: %q", problem)
	}
	if got, problem := cutText("one\nA long paragraph that goes on and on\ntwo", "A long paragraph", "A long paragraph"); got != "A long paragraph that goes on and on\n" {
		t.Errorf("the beginning of a line: %q %q", got, problem)
	}
	if _, problem := cutText("ok\ntoken glpat-"+"abcdefGHIJKL12345678", "", ""); !strings.Contains(problem, "line 2") || strings.Contains(problem, "glpat") {
		t.Errorf("a key: %q", problem)
	}
	if _, problem := cutText("see skills/Case-Flow2/README-first.md and https://example.com/Abc123def456Ghi789", "", ""); problem != "" {
		t.Errorf("a path is no key: %q", problem)
	}
}

func TestShortState(t *testing.T) {
	long := strings.Repeat("x", longKnowledge+1)
	state := map[string]any{"work": "w", "package": []any{
		map[string]any{"id": "f1", "path": "agent.yml", "content": long},
		map[string]any{"id": "f2", "path": "knowledge/a.md", "content": long},
		map[string]any{"id": "f3", "path": "knowledge/b.md", "content": "short"}}}
	out, cut := shortState([]object.Field{{Name: "work"}, {Name: "package", Files: true}}, state)
	got := out["package"].([]any)
	at := func(l []any, i int) map[string]any { return l[i].(map[string]any) }
	if !cut || at(got, 0)["content"] != long || at(got, 1)["content"] != nil || at(got, 1)["size"] != len(long) || at(got, 2)["content"] != "short" {
		t.Errorf("%v", got)
	}
	if at(state["package"].([]any), 1)["content"] != long {
		t.Error("the state itself changed")
	}
}
