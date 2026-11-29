package files

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"strings"
	"testing"
)

func pngBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 200, A: 255})
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestClassify(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	var jb, gb bytes.Buffer
	_ = jpeg.Encode(&jb, img, nil)
	_ = gif.Encode(&gb, img, nil)
	heic := append([]byte{0, 0, 0, 24}, []byte("ftypheic\x00\x00\x00\x00mif1heic")...)

	cases := []struct {
		name string
		data []byte
		kind string
		mt   string
		err  error
	}{
		{"shot.png", pngBytes(t), Image, "image/png", nil},
		{"photo.jpg", jb.Bytes(), Image, "image/jpeg", nil},
		{"a.gif", gb.Bytes(), Image, "image/gif", nil},
		{"screenshot", pngBytes(t), Image, "image/png", nil},
		{"app.log", []byte("2026-01-01 level=error msg=\"boom\"\n"), Text, "text/plain", nil},
		{"notes.md", []byte("# Привет\n"), Text, "text/plain", nil},
		{"empty.txt", nil, Text, "text/plain", nil},
		{"logo.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`), Text, "text/plain", nil},
		{"page.html", []byte("<html><script>alert(1)</script></html>"), Text, "text/plain", nil},
		{"doc.pdf", textPDF("Hello"), PDF, "application/pdf", nil},
		{"fake.png", []byte("just text"), "", "", ErrMismatch},
		{"fake.pdf", pngBytes(t), "", "", ErrMismatch},
		{"bin.txt", []byte{0x7f, 'E', 'L', 'F', 0, 1, 2}, "", "", ErrUnsupported},
		{"latin1.txt", []byte{'c', 'a', 'f', 0xe9}, "", "", ErrUnsupported},
		{"IMG_0001.HEIC", heic, "", "", ErrHEIC},
	}
	for _, c := range cases {
		kind, mt, err := Classify(c.name, c.data)
		if c.err != nil {
			if !errors.Is(err, c.err) {
				t.Errorf("%s: err = %v, want %v", c.name, err, c.err)
			}
			if !errors.Is(err, ErrUnsupported) {
				t.Errorf("%s: %v is not ErrUnsupported", c.name, err)
			}
			continue
		}
		if err != nil || kind != c.kind || mt != c.mt {
			t.Errorf("%s: got %q %q %v, want %q %q", c.name, kind, mt, err, c.kind, c.mt)
		}
	}
}

func TestSafeName(t *testing.T) {
	cases := map[string]string{
		"../../etc/passwd":                "passwd",
		`C:\Users\me\shot.png`:            "shot.png",
		"bad\x00name\n.txt":               "badname.txt",
		"":                                "file",
		"..":                              "file",
		"  отчет за март.pdf  ":           "отчет за март.pdf",
		strings.Repeat("я", 200) + ".png": strings.Repeat("я", 125) + ".png",
	}
	for in, want := range cases {
		if got := SafeName(in); got != want {
			t.Errorf("SafeName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestClip(t *testing.T) {
	s := strings.Repeat("ж", 100)
	if got, cut := Clip(s, 1000); cut || got != s {
		t.Fatal("short text clipped")
	}
	got, cut := Clip(s, 60)
	if !cut || !strings.Contains(got, "characters left out") || !strings.HasPrefix(got, "ж") || !strings.HasSuffix(got, "ж") {
		t.Fatalf("Clip = %q", got)
	}
}

func TestPDFText(t *testing.T) {
	got, err := PDFText(textPDF("Unique marker 4711"))
	if err != nil || !strings.Contains(got, "Unique marker 4711") {
		t.Fatalf("text PDF: %q %v", got, err)
	}
	got, err = PDFText(textPDF(""))
	if err != nil || got != "" {
		t.Fatalf("PDF without text: %q %v", got, err)
	}
	if _, err := PDFText([]byte("%PDF-1.4\nbroken")); !errors.Is(err, ErrUnreadable) {
		t.Fatalf("broken PDF: %v", err)
	}
}

// textPDF builds a one-page PDF with the text drawn in Helvetica, or no text at all.
func textPDF(text string) []byte {
	content := ""
	if text != "" {
		content = fmt.Sprintf("BT /F1 12 Tf 72 720 Td (%s) Tj ET", text)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offsets := make([]int, len(objs))
	for i, o := range objs {
		offsets[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	xref := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, off := range offsets {
		fmt.Fprintf(&b, "%010d 00000 n \n", off)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, xref)
	return b.Bytes()
}
