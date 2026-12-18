package workspace

import (
	"strings"
	"testing"
)

func TestTokenGoesOnlyToTheRepositoryHost(t *testing.T) {
	env, mask := AuthEnv("https://github.com/me/game.git", "tok123")
	joined := strings.Join(env, "\n")
	if !strings.Contains(joined, "GIT_CONFIG_KEY_0=http.https://github.com/.extraHeader") || mask == "" ||
		!strings.Contains(joined, "Authorization: Basic "+mask) {
		t.Fatalf("env = %q", env)
	}
	if strings.Contains(joined, "tok123") {
		t.Fatal("the raw token is in the environment")
	}
	if env, _ := AuthEnv("https://user@git.example.com:8443/a/b.git", "t"); !strings.Contains(strings.Join(env, "\n"), "http.https://git.example.com:8443/.extraHeader") {
		t.Fatalf("port and user = %q", env)
	}
	for _, repo := range []string{"git@github.com:me/game.git", "file:///D:/Games/G", `D:\Games\G`} {
		if env, mask := AuthEnv(repo, "t"); env != nil || mask != "" {
			t.Fatalf("%s got a token: %q", repo, env)
		}
	}
	if env, _ := AuthEnv("https://github.com/me/game.git", ""); env != nil {
		t.Fatal("no token, no header")
	}
}
