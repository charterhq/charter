package secret

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// fileBackend reads file: references inside CHARTER_SECRETS_DIR. os.Root refuses a path or a symlink
// that leads out of the directory; a symlink inside it (Kubernetes ..data) is followed.
type fileBackend struct{ root *os.Root }

// errFileOff is the file backend without CHARTER_SECRETS_DIR.
var errFileOff = errors.New("backend file is off: set CHARTER_SECRETS_DIR")

func (f fileBackend) Read(_ context.Context, r Ref) (string, error) {
	if f.root == nil {
		return "", errFileOff
	}
	b, err := f.root.ReadFile(r.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", ErrNoValue
	}
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err
		}
		return "", fmt.Errorf("file:%s cannot be read: %w", r.Path, err)
	}
	return strings.TrimRight(string(b), "\r\n"), nil
}
