package runnerproto

import (
	"bytes"
	"encoding/json"
	"testing"
)

// Decode takes any bytes without a panic; a frame it accepts has a known type and encodes back to a
// frame that decodes to the same.
func FuzzDecode(f *testing.F) {
	for _, s := range []string{
		`{"t":"hello","instance":"i","runtimes":["python3"],"version":"1","egress":"closed"}`,
		`{"t":"http_req","id":1,"endpoint":"wiki","method":"GET","target":"/a?b=1","headers":[["Accept","*/*"]]}`,
		`{"t":"http_body","id":1,"data":"aGVsbG8=","end":true}`,
		`{"t":"exit","code":3,"stdout":"e30=","limit":"memory"}`,
		`{"t":"start","limits":{"timeout_ms":1},"files":[{"path":"a.py","data":"x"}]}`,
		`{"t":"nope"}`, `{"t":1}`, `[]`, `null`, ``, `{"t":"http_res","headers":[["a"]]}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		fr, err := Decode(b)
		if err != nil {
			return
		}
		switch fr.T {
		case THello, TStart, THTTPReq, THTTPRes, THTTPBody, TExit, TCancel:
		default:
			t.Fatalf("accepted type %q", fr.T)
		}
		out, err := Encode(fr)
		if err != nil {
			t.Fatalf("encode %+v: %v", fr, err)
		}
		again, err := Decode(out)
		if err != nil {
			t.Fatalf("decode of an encoded frame: %v", err)
		}
		x, _ := json.Marshal(fr)
		y, _ := json.Marshal(again)
		if !bytes.Equal(x, y) {
			t.Fatalf("round trip:\n%s\n%s", x, y)
		}
	})
}
