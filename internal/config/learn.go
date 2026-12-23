package config

import (
	"fmt"
	"net/url"
	"strings"
)

const learnMedia = "https://media.charterhq.io/learn"

// LearnMedia is where browsers take the films of the lessons from: CHARTER_LEARN_MEDIA, an address or a path on
// the host of the core for a copy of one's own; "off" gives "", and the lessons are texts.
func LearnMedia() (string, error) {
	v := strings.TrimRight(strings.TrimSpace(Env("CHARTER_LEARN_MEDIA")), "/")
	switch {
	case v == "":
		return learnMedia, nil
	case v == "off":
		return "", nil
	case strings.HasPrefix(v, "/") && !strings.HasPrefix(v, "//"):
		return v, nil
	}
	if u, err := url.Parse(v); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("CHARTER_LEARN_MEDIA is an https:// address, a path from / or off")
	}
	return v, nil
}
