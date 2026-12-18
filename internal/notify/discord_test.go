package notify

import "testing"

func TestCheckURL(t *testing.T) {
	good := []string{
		"https://discord.com/api/webhooks/123456/abc-DEF_ghi",
		"https://discordapp.com/api/webhooks/1/x",
		" https://ptb.discord.com/api/webhooks/1/x ",
	}
	bad := []string{
		"", "abc123", "http://discord.com/api/webhooks/1/x", "https://discord.com/channels/1/2",
		"https://discord.com/api/webhooks/1", "https://hooks.slack.com/services/T/B/x", "https://evil.com/api/webhooks/1/x",
	}
	for _, u := range good {
		if err := CheckURL(u); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	for _, u := range bad {
		if CheckURL(u) == nil {
			t.Errorf("%q accepted", u)
		}
	}
}
