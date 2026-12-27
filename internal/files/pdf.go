package files

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/ledongthuc/pdf"
)

// PDF limits: pages read and characters kept. The model gets a clipped text anyway.
const (
	pdfPages = 300
	pdfChars = 400_000
)

// PDFText returns the text layer of a PDF, "" when it has none (a scan). A broken or encrypted file is
// ErrUnreadable. The reader is a PDF interpreter over untrusted bytes: its panics are errors.
func PDFText(data []byte) (text string, err error) {
	defer func() {
		if p := recover(); p != nil {
			text, err = "", fmt.Errorf("%w: %v", ErrUnreadable, p)
		}
	}()
	r, err := pdf.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	var b strings.Builder
	fonts := map[string]*pdf.Font{}
	for i := 1; i <= r.NumPage() && i <= pdfPages && b.Len() < pdfChars; i++ {
		p := r.Page(i)
		if p.V.IsNull() {
			continue
		}
		for _, name := range p.Fonts() {
			if _, ok := fonts[name]; !ok {
				f := p.Font(name)
				fonts[name] = &f
			}
		}
		s, err := p.GetPlainText(fonts)
		if err != nil {
			return "", fmt.Errorf("%w: page %d: %v", ErrUnreadable, i, err)
		}
		b.WriteString(s)
		b.WriteString("\n")
	}
	out := strings.TrimSpace(b.String())
	if len(out) > pdfChars {
		out, _ = Clip(out, pdfChars)
	}
	if out != "" && r.NumPage() > pdfPages {
		// whoever reads the text knows that it is not all of the document
		out += fmt.Sprintf("\n\n[Charter: only the first %d of %d pages of the document are here]", pdfPages, r.NumPage())
	}
	return out, nil
}
