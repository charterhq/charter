// Package signing signs approval decisions that come back from chat buttons.
//
// Chat callbacks are not signed by the chat server, so the core puts its own HMAC
// into the button context and checks it, together with the draft fingerprint.
package signing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
)

// Sign returns the HMAC of a decision on a wait for a draft fingerprint.
func Sign(secret []byte, waitID, fingerprint, decision string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(waitID + "\x00" + fingerprint + "\x00" + decision))
	return hex.EncodeToString(mac.Sum(nil))
}

// Verify checks a signature in constant time.
func Verify(secret []byte, waitID, fingerprint, decision, sig string) bool {
	return hmac.Equal([]byte(Sign(secret, waitID, fingerprint, decision)), []byte(sig))
}

// SignPress is Sign for a button of a question about several changes: it covers which steps the press is about too.
func SignPress(secret []byte, parts ...string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("steps"))
	for _, p := range parts {
		_, _ = fmt.Fprintf(mac, "\x00%d\x00%s", len(p), p) // with its length: no two lists of parts read the same
	}
	return hex.EncodeToString(mac.Sum(nil))
}

// VerifyPress checks a signature of SignPress in constant time.
func VerifyPress(secret []byte, sig string, parts ...string) bool {
	return hmac.Equal([]byte(SignPress(secret, parts...)), []byte(sig))
}
