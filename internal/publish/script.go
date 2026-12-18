package publish

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/proc"
)

// script runs your own command to publish (steamcmd, rsync, a web host's CLI, ...).
type script struct{}

func (script) ID() string   { return "script" }
func (script) Name() string { return "Script" }

func (script) Fields() []Field {
	return []Field{
		{Key: "command", Label: "Script", Required: true, Multiline: true,
			Placeholder: `steamcmd +login %STEAM_USER% +run_app_build "%BB_BUILD_DIR%\..\app_build.vdf" +quit`,
			Help:        "Runs in the build folder. Variables: BB_BUILD_DIR, BB_TARGET, BB_KIND, BB_VERSION, BB_PROJECT, BB_COMMIT, plus the credentials listed below."},
		{Key: "shell", Label: "Shell", Placeholder: "cmd", Help: "cmd (batch) or powershell."},
	}
}

func (script) Publish(ctx context.Context, req Request) (string, error) {
	body := strings.TrimSpace(req.Dest.Settings["command"])
	if body == "" {
		return "", errors.New("the script is empty")
	}
	cmd, err := proc.Script(req.Dest.Settings["shell"], body, req.Build.Path, req.TmpDir)
	if err != nil {
		return "", err
	}
	cmd.Env = []string{
		"BB_BUILD_DIR=" + req.Build.Path,
		"BB_TARGET=" + string(req.Build.Target),
		"BB_KIND=" + string(req.Build.Kind),
		"BB_VERSION=" + req.Version,
		"BB_PROJECT=" + req.Project.Name,
		"BB_COMMIT=" + req.Build.Commit,
	}
	for _, name := range req.Dest.Credentials {
		if v, ok := req.Secret(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	code, err := req.Run.Run(ctx, cmd)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", fmt.Errorf("script exited with code %d", code)
	}
	return "script finished", nil
}
