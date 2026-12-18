// Package notify posts job events to Discord.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ErrNotDiscord says a webhook address isn't a Discord webhook, the only kind updates are posted to.
var ErrNotDiscord = errors.New("this is not a Discord webhook address; it should look like https://discord.com/api/webhooks/<number>/<token> (Discord: channel > Edit channel > Integrations > Webhooks > Copy webhook URL)")

// CheckURL reports whether u is a Discord webhook address.
func CheckURL(u string) error {
	p, err := url.Parse(strings.TrimSpace(u))
	if err != nil || p.Scheme != "https" {
		return ErrNotDiscord
	}
	host := strings.ToLower(p.Hostname())
	switch host {
	case "discord.com", "discordapp.com", "ptb.discord.com", "canary.discord.com":
	default:
		return ErrNotDiscord
	}
	parts := strings.Split(strings.Trim(p.Path, "/"), "/")
	if len(parts) != 4 || parts[0] != "api" || parts[1] != "webhooks" || parts[2] == "" || parts[3] == "" {
		return ErrNotDiscord
	}
	return nil
}

// Discord posts to a webhook.
type Discord struct {
	// Webhook returns the webhook URL, or "" when none is set. It reads the credential each time, so changing
	// it in the dashboard takes effect at once.
	Webhook func() string
	Client  *http.Client
}

// Send posts a message; it does nothing when no webhook is set. Errors are returned for logging only.
func (d *Discord) Send(ctx context.Context, text string) error {
	if d == nil || d.Webhook == nil {
		return nil
	}
	addr := d.Webhook()
	if addr == "" {
		return nil
	}
	if err := CheckURL(addr); err != nil {
		return err
	}
	addr = strings.TrimSpace(addr)
	if len(text) > 1900 {
		text = text[:1900] + "…"
	}
	body, _ := json.Marshal(map[string]any{
		"content":          text,
		"username":         "BlondieBuilder",
		"allowed_mentions": map[string]any{"parse": []string{}},
	})
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, addr, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	client := d.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		var why struct {
			Message string `json:"message"`
		}
		json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&why)
		if why.Message != "" {
			return fmt.Errorf("Discord answered %s: %s", resp.Status, why.Message)
		}
		return fmt.Errorf("Discord answered %s", resp.Status)
	}
	return nil
}
