// Package files checks what people attach to a message: the kind of a file by its content, the limits,
// a safe name, and the text of a PDF. It knows nothing of storage or of the model.
package files

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Kinds of files the core takes.
const (
	Image = "image"
	Text  = "text"
	PDF   = "pdf"
)

// Limits. An image is smaller than other files: model providers refuse large images.
const (
	MaxImage       = 5 << 20
	MaxFile        = 10 << 20
	PerMessage     = 10
	DraftsPerUser  = 20
	BytesPerObject = 500 << 20
	maxName        = 255
)

// Allowed lists what may be attached, for people reading an error.
var Allowed = []string{"image/png", "image/jpeg", "image/gif", "image/webp", "text/*", "application/pdf"}

var (
	// ErrUnsupported means the core does not take files of this type.
	ErrUnsupported = errors.New("this type of file is not supported")
	// ErrHEIC is a photo in HEIC, which models do not read: it has to be saved as JPEG.
	ErrHEIC = fmt.Errorf("%w: HEIC photos are not supported, save it as JPEG", ErrUnsupported)
	// ErrMismatch means the name says one type and the content another.
	ErrMismatch = fmt.Errorf("%w: the content does not match the file extension", ErrUnsupported)
	// ErrUnreadable means the file has the right type but cannot be read: a broken or encrypted PDF.
	ErrUnreadable = errors.New("the file cannot be read")
)

var images = map[string]bool{"image/png": true, "image/jpeg": true, "image/gif": true, "image/webp": true}

// binaryExt maps extensions of binary types the core knows to the media type their content must have.
var binaryExt = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".pdf": "application/pdf",
}

// Classify says what a file is by its content: an image, a PDF or UTF-8 text. Anything else, and a
// known binary extension over other content, is refused.
func Classify(name string, data []byte) (kind, mediaType string, err error) {
	if isHEIC(data) {
		return "", "", ErrHEIC
	}
	detected, _, _ := strings.Cut(http.DetectContentType(data), ";")
	switch {
	case images[detected]:
		kind, mediaType = Image, detected
	case detected == "application/pdf":
		kind, mediaType = PDF, detected
	case isText(data):
		kind, mediaType = Text, "text/plain"
	default:
		return "", "", ErrUnsupported
	}
	if want, ok := binaryExt[strings.ToLower(path.Ext(name))]; ok && want != mediaType {
		return "", "", ErrMismatch
	}
	return kind, mediaType, nil
}

// Limit is the largest size of a file of the kind.
func Limit(kind string) int64 {
	if kind == Image {
		return MaxImage
	}
	return MaxFile
}

// isText: valid UTF-8 without NUL bytes. An empty file is text.
func isText(b []byte) bool {
	return utf8.Valid(b) && bytes.IndexByte(b, 0) < 0
}

// isHEIC looks for an ISO media box with a HEIF brand.
func isHEIC(b []byte) bool {
	if len(b) < 12 || string(b[4:8]) != "ftyp" {
		return false
	}
	switch string(b[8:12]) {
	case "heic", "heix", "heim", "heis", "hevc", "hevx", "mif1", "msf1", "avif":
		return true
	}
	return false
}

// SafeName keeps the last element of a name, without control characters, up to 255 bytes with the
// extension kept.
func SafeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	if i := strings.LastIndex(name, "/"); i >= 0 {
		name = name[i+1:]
	}
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, name))
	if name == "" || name == "." || name == ".." {
		return "file"
	}
	if len(name) <= maxName {
		return name
	}
	ext := path.Ext(name)
	if len(ext) > 16 {
		ext = ""
	}
	base := name[:len(name)-len(ext)]
	for len(base)+len(ext) > maxName {
		_, size := utf8.DecodeLastRuneInString(base)
		base = base[:len(base)-size]
	}
	return base + ext
}

// Clip keeps the start and the end of a long text with a mark of what was left out.
func Clip(s string, max int) (string, bool) {
	if len(s) <= max {
		return s, false
	}
	head, tail := max*2/3, max/3
	for head > 0 && !utf8.RuneStart(s[head]) {
		head--
	}
	start := len(s) - tail
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return s[:head] + fmt.Sprintf("\n\n[… %d characters left out …]\n\n", start-head) + s[start:], true
}
