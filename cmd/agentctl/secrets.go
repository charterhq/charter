package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/charterhq/charter/internal/secret"
)

// secretsCmd stores, deletes and re-encrypts values of the db backend. A value is read from stdin only:
// arguments end up in shell history and process lists.
func secretsCmd(args []string, stdin io.Reader, out, errw io.Writer) int {
	usageErr := func() int {
		fmt.Fprintln(errw, "usage: agentctl secrets set <name> (value on stdin) | secrets delete <name> | secrets rekey")
		return 2
	}
	if len(args) == 0 {
		return usageErr()
	}
	base, token := strings.TrimRight(os.Getenv("CHARTER_URL"), "/"), os.Getenv("CHARTER_TOKEN")
	call := func(method, path string, body []byte) (int, []byte, error) {
		if base == "" || token == "" {
			return 0, nil, fmt.Errorf("CHARTER_URL and CHARTER_TOKEN must be set")
		}
		req, err := http.NewRequest(method, base+path, bytes.NewReader(body))
		if err != nil {
			return 0, nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		resp, err := (&http.Client{Timeout: 5 * time.Minute}).Do(req)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = resp.Body.Close() }()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, raw, nil
	}
	refused := func(code int, raw []byte) int {
		var e struct{ Code, Error string }
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(raw))
		}
		fmt.Fprintf(errw, "%d %s: %s\n", code, e.Code, e.Error)
		return 1
	}
	switch {
	case args[0] == "set" && len(args) == 2:
		raw, err := io.ReadAll(io.LimitReader(stdin, secret.MaxValueBytes+1))
		if err != nil {
			fmt.Fprintln(errw, "stdin cannot be read")
			return 2
		}
		value := strings.TrimRight(string(raw), "\r\n")
		switch {
		case len(value) > secret.MaxValueBytes:
			fmt.Fprintln(errw, "the value is longer than 64 KiB")
			return 2
		case len(value) < secret.MinValueLen:
			fmt.Fprintf(errw, "the value on stdin is shorter than %d characters: it could not be masked\n", secret.MinValueLen)
			return 2
		}
		body, _ := json.Marshal(map[string]string{"value": value})
		code, resp, err := call(http.MethodPut, "/v1/secrets/"+url.PathEscape(args[1])+"/value", body)
		if err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		if code != http.StatusNoContent {
			return refused(code, resp)
		}
		fmt.Fprintf(out, "stored db:%s\n", args[1])
		return 0
	case args[0] == "delete" && len(args) == 2:
		code, resp, err := call(http.MethodDelete, "/v1/secrets/"+url.PathEscape(args[1])+"/value", nil)
		if err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		if code != http.StatusNoContent {
			return refused(code, resp)
		}
		fmt.Fprintf(out, "deleted db:%s\n", args[1])
		return 0
	case args[0] == "rekey" && len(args) == 1:
		code, resp, err := call(http.MethodPost, "/v1/secrets/rekey", []byte(`{}`))
		if err != nil {
			fmt.Fprintln(errw, err)
			return 1
		}
		if code != http.StatusOK {
			return refused(code, resp)
		}
		var r struct {
			Rekeyed      int `json:"rekeyed"`
			RemainingOld int `json:"remaining_old"`
		}
		_ = json.Unmarshal(resp, &r)
		fmt.Fprintf(out, "re-encrypted %d, left under the old key %d\n", r.Rekeyed, r.RemainingOld)
		return 0
	}
	return usageErr()
}
