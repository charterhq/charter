package runnerproto

import (
	"errors"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	in := Frame{T: TStart, Call: "c1", Runtime: "python3", Entry: "main.py",
		Files: []File{{Path: "main.py", Data: "print(1)\n"}}, Stdin: []byte(`{"a":1}`),
		Limits: &Limits{TimeoutMS: 1000, CPUMS: 500, MemoryBytes: 1 << 20, OutputBytes: 1 << 10}}
	b, err := Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if out.Call != "c1" || out.Files[0].Data != "print(1)\n" || string(out.Stdin) != `{"a":1}` || out.Limits.CPUMS != 500 {
		t.Fatalf("round trip lost data: %+v", out)
	}
}

func TestDecodeRefuses(t *testing.T) {
	if _, err := Decode([]byte(`{"t":"shell"}`)); !errors.Is(err, ErrUnknown) {
		t.Fatalf("unknown type: %v", err)
	}
	if _, err := Decode([]byte(`not json`)); err == nil {
		t.Fatal("bad json passed")
	}
}
