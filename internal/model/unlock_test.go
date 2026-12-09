package model

import "testing"

func TestUnlockDomainMatch(t *testing.T) {
	list := AllUnlockDomains([]string{"example.org", "bad domain", "netflix.com"})
	for _, d := range list {
		if d == "bad domain" {
			t.Fatal("invalid extra domain must be dropped")
		}
	}
	cases := map[string]bool{
		"netflix.com":            true,
		"www.netflix.com":        true,
		"WWW.Netflix.COM":        true,
		"www.netflix.com:443":    true,
		"www.netflix.com.":       true,
		"notnetflix.com":         false,
		"netflix.com.evil.com":   false,
		"api.openai.com":         true,
		"sub.example.org":        true,
		"example.com":            false,
		"":                       false,
		"www.googlevideo.com":    true,
		"music.youtube.com":      true,
		"youtube.com.evil.co.uk": false,
	}
	for host, want := range cases {
		if got := UnlockDomainMatch(list, host); got != want {
			t.Errorf("match %q = %v, want %v", host, got, want)
		}
	}
}
