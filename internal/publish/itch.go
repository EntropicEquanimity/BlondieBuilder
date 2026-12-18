package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
)

// itch uploads with butler (https://itch.io/docs/butler/).
type itch struct{}

func (itch) ID() string   { return "itch" }
func (itch) Name() string { return "itch.io (butler)" }

func (itch) Fields() []Field {
	return []Field{
		{Key: "project", Label: "itch.io project", Placeholder: "yourname/your-game", Required: true,
			Help: "The user/game part of your itch.io page address."},
		{Key: "channel", Label: "Channel", Placeholder: "{target}",
			Help: "Channel per build; {target} becomes windows, webgl and so on. itch.io tags platforms from channel names containing win, linux, mac or osx."},
		{Key: "apiKey", Label: "API key credential", Placeholder: "ITCH_API_KEY", Required: true, Credential: true, CredentialKind: "itch-butler",
			Help: "A credential holding your butler API key (itch.io > Settings > API keys)."},
		{Key: "version", Label: "Version label", Placeholder: "{version}",
			Help: "Shown on itch.io as the build's version. {version} is the game's own version (Unity: Player Settings > Version), or build-{number}-{commit} when the engine reports none."},
	}
}

func (itch) Publish(ctx context.Context, req Request) (string, error) {
	project := strings.TrimSpace(req.Dest.Settings["project"])
	if !strings.Contains(project, "/") {
		return "", errors.New(`set the itch.io project as "user/game"`)
	}
	channel := req.Dest.Settings["channel"]
	if channel == "" {
		channel = "{target}"
	}
	channel = Expand(channel, req.Build, req.Project)
	keyName := req.Dest.Settings["apiKey"]
	key, ok := req.Secret(keyName)
	if !ok || key == "" {
		return "", fmt.Errorf("credential %q is missing or not listed on this destination", keyName)
	}
	version := req.Version
	if v := req.Dest.Settings["version"]; v != "" {
		version = Expand(v, req.Build, req.Project)
	}
	butler := req.Settings("butler.path", "butler")
	target := project + ":" + channel
	code, err := req.Run.Run(ctx, engine.Command{
		Path: butler,
		Args: []string{"push", req.Build.Path, target, "--userversion", version},
		Env:  []string{"BUTLER_API_KEY=" + key},
	})
	if err != nil {
		return "", fmt.Errorf("run butler (%s): %w. Install butler and set its path under Settings", butler, err)
	}
	if code != 0 {
		return "", fmt.Errorf("butler exited with code %d", code)
	}
	return "pushed to " + target + " as " + version, nil
}
