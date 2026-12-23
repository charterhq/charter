package config

import "testing"

func TestLearnMedia(t *testing.T) {
	for _, c := range []struct {
		in, want string
		bad      bool
	}{
		{"", "https://media.charterhq.io/learn", false},
		{"off", "", false},
		{"https://files.example.com/learn/", "https://files.example.com/learn", false},
		{"/media/learn", "/media/learn", false},
		{"//files.example.com", "", true},
		{"files.example.com", "", true},
		{"javascript:alert(1)", "", true},
		{"https://files.example.com/?a=b", "", true},
	} {
		t.Setenv("CHARTER_LEARN_MEDIA", c.in)
		got, err := LearnMedia()
		if got != c.want || (err != nil) != c.bad {
			t.Errorf("%q: %q, %v", c.in, got, err)
		}
	}
}
