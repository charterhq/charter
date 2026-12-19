package secret

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// LookupEnv reads a setting that holds a secret, strictly: NAME, else the file NAME_FILE names, without
// its trailing newline. A file that cannot be read is an error, not "not set". set says either is given.
func LookupEnv(name string) (value string, set bool, err error) {
	if v := os.Getenv(name); v != "" {
		return v, true, nil
	}
	f := os.Getenv(name + "_FILE")
	if f == "" {
		return "", false, nil
	}
	b, err := os.ReadFile(f)
	if err != nil {
		var pe *fs.PathError
		if errors.As(err, &pe) {
			err = pe.Err // the path of the file is not for the journal
		}
		return "", true, fmt.Errorf("%s_FILE cannot be read: %w", name, err)
	}
	return strings.TrimRight(string(b), "\r\n"), true, nil
}

// envBackend reads env: references; a _FILE is read again on every read.
type envBackend struct{}

func (envBackend) Read(_ context.Context, r Ref) (string, error) {
	if !strings.HasPrefix(r.Path, EnvPrefix) {
		return "", fmt.Errorf("env:%s is not a CHARTER_SECRET_* variable", r.Path)
	}
	v, set, err := LookupEnv(r.Path)
	switch {
	case err != nil:
		return "", err
	case !set || v == "":
		return "", ErrNoValue
	}
	return v, nil
}
