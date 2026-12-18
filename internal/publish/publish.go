// Package publish sends builds to stores and hosts. Each destination type is a Publisher; new ones register
// here without touching the pipeline.
package publish

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// Field is one setting a publisher needs; the dashboard builds the destination form from these.
type Field struct {
	Key         string
	Label       string
	Help        string
	Placeholder string
	Required    bool
	// Credential marks a field whose value is the name of a credential (the dashboard shows a picker).
	Credential bool
	// CredentialKind is the credential category the picker offers first (secrets.Kind ids).
	CredentialKind string
	// Multiline marks a field edited in a text area (scripts).
	Multiline bool
}

// Request is one upload.
type Request struct {
	Dest    model.Destination
	Build   model.Build
	Project model.Project
	Version string // the game's own version (e.g. "2.2.0"), else "build-12-1a2b3c4"
	Run     engine.Runner
	Log     io.Writer
	TmpDir  string
	// Secret returns a credential value by name; only credentials the destination lists are available.
	Secret func(name string) (string, bool)
	// Settings are global settings (tool paths).
	Settings func(key, def string) string
}

// Publisher is a destination type.
type Publisher interface {
	ID() string
	Name() string
	Fields() []Field
	Publish(ctx context.Context, req Request) (detail string, err error)
}

var registry = map[string]Publisher{}

// Register adds a publisher.
func Register(p Publisher) { registry[p.ID()] = p }

// Get returns a publisher by id.
func Get(id string) (Publisher, bool) {
	p, ok := registry[id]
	return p, ok
}

// All returns every publisher by name.
func All() []Publisher {
	var out []Publisher
	for _, p := range registry {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out
}

// Expand fills {version}, {target}, {kind}, {number}, {commit} and {project} in a template. {version} is the game's
// own version when the engine reported one, else "build-{number}-{commit}".
func Expand(tmpl string, b model.Build, p model.Project) string {
	commit := b.Commit
	if len(commit) > 7 {
		commit = commit[:7]
	}
	version := b.AppVersion
	if version == "" {
		version = fmt.Sprintf("build-%d-%s", b.JobNumber, commit)
	}
	return strings.NewReplacer(
		"{version}", version,
		"{target}", string(b.Target),
		"{kind}", string(b.Kind),
		"{number}", fmt.Sprint(b.JobNumber),
		"{commit}", commit,
		"{project}", p.Name,
	).Replace(tmpl)
}

func init() {
	Register(itch{})
	Register(script{})
}
