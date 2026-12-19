package main

import "testing"

func TestThreadText(t *testing.T) {
	if got := threadText([]string{"main"}); got != "main" {
		t.Fatalf("one message: %q", got)
	}
	want := "main\n--- thread 1 ---\nfirst\n--- thread 2 ---\nsecond"
	if got := threadText([]string{"main", "first", "second"}); got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}
