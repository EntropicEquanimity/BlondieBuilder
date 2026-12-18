package publish

import (
	"testing"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

func TestExpandVersion(t *testing.T) {
	p := model.Project{Name: "Game"}
	b := model.Build{JobNumber: 22, Commit: "4b9415b0123456", Target: "webgl", Kind: "release"}
	if got := Expand("{version}", b, p); got != "build-22-4b9415b" {
		t.Errorf("no app version: got %q, want build-22-4b9415b", got)
	}
	b.AppVersion = "2.2.0"
	if got := Expand("{version}", b, p); got != "2.2.0" {
		t.Errorf("app version: got %q, want 2.2.0", got)
	}
	if got := Expand("{project} {version} ({target}, {commit})", b, p); got != "Game 2.2.0 (webgl, 4b9415b)" {
		t.Errorf("mixed: got %q", got)
	}
}
