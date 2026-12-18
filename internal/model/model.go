// Package model holds the domain types shared by the store, the pipeline and the dashboard.
package model

import (
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// Project is one game the service builds.
type Project struct {
	ID        int64
	Name      string
	Engine    string // engine id, e.g. "unity"
	Repo      string // git URL or local path to clone from
	Branch    string
	Subdir    string // engine project folder inside the repo ("" = repo root)
	Config    Config
	CreatedAt time.Time
	UpdatedAt time.Time
	// LockedBy is the person who took control; while set, agents can only read this project.
	LockedBy string
	LockedAt *time.Time
}

// DefaultTimeoutMinutes is how long a job may run when its project sets no timeout.
const DefaultTimeoutMinutes = 90

// Timeout is how long one of this project's jobs may run.
func (c Config) Timeout() time.Duration {
	m := c.TimeoutMinutes
	if m <= 0 {
		m = DefaultTimeoutMinutes
	}
	return time.Duration(m) * time.Minute
}

// Config is a project's pipeline and settings. It is stored as JSON and can be exported and imported whole.
type Config struct {
	KeepBuilds     int `json:"keepBuilds"`
	TimeoutMinutes int `json:"timeoutMinutes"`
	// GitCredential names a credential holding an access token for cloning over HTTPS (optional; without it git
	// uses your own Git credential manager).
	GitCredential string `json:"gitCredential,omitempty"`
	// WebhookCredential names the webhook this project's updates go to; empty = the global one under Settings.
	WebhookCredential string `json:"webhookCredential,omitempty"`
	// Credentials are passed to engine processes (tests and builds) as environment variables.
	Credentials []string `json:"credentials,omitempty"`

	Test    TestConfig    `json:"test"`
	Build   BuildConfig   `json:"build"`
	Steps   []Step        `json:"steps,omitempty"`
	Publish []Destination `json:"publish,omitempty"`
	// Settings are engine-specific options, e.g. "editorPath" to pin a Unity Editor.
	Settings map[string]string `json:"settings,omitempty"`

	// DefaultRun, when set, is what "Build now" runs and what Build with parameters starts from.
	DefaultRun *RunTemplate `json:"defaultRun,omitempty"`
	// Templates are saved Build with parameters setups; picking one fills the form.
	Templates []RunTemplate `json:"templates,omitempty"`
}

// RunTemplate is a saved Build with parameters setup: branch, note, tests, build, auto publish and credentials.
type RunTemplate struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	Params  JobParams `json:"params"`
	SavedAt time.Time `json:"savedAt"`
}

// Template returns the saved template with this id.
func (c Config) Template(id string) (RunTemplate, bool) {
	for _, t := range c.Templates {
		if t.ID == id {
			return t, true
		}
	}
	return RunTemplate{}, false
}

// TestConfig is the Test stage.
type TestConfig struct {
	Enabled bool `json:"enabled"`
	// Suites are engine suite ids to run, in order (Unity: "editmode", "playmode").
	Suites []string `json:"suites"`
	// Filter selects tests in an engine-specific way (Unity: assembly name globs); empty = all test assemblies.
	Filter     string `json:"filter,omitempty"`
	NoGraphics bool   `json:"noGraphics"`
	// DotnetSolution is a solution or project file, relative to the repo root, run with `dotnet test` before the
	// engine suites (engine-free tests). Empty = skipped.
	DotnetSolution string `json:"dotnetSolution,omitempty"`
	// ContinueOnFailure lets the build go ahead when tests fail; the run is then marked unstable.
	ContinueOnFailure bool `json:"continueOnFailure"`
}

// BuildConfig is the Build stage.
type BuildConfig struct {
	Enabled   bool             `json:"enabled"`
	Kind      engine.BuildKind `json:"kind"`
	Targets   []engine.Target  `json:"targets"`
	Profile   string           `json:"profile,omitempty"`
	ExtraArgs string           `json:"extraArgs,omitempty"`
}

// Step is a custom command run at a fixed point in the pipeline.
type Step struct {
	Name        string   `json:"name"`
	When        string   `json:"when"`            // StepBeforeTests, StepBeforeBuild or StepAfterBuild
	Shell       string   `json:"shell,omitempty"` // "cmd" (default) or "powershell"
	Command     string   `json:"command"`
	Credentials []string `json:"credentials,omitempty"`
	Enabled     bool     `json:"enabled"`
}

// Step points.
const (
	StepBeforeTests = "before-tests"
	StepBeforeBuild = "before-build"
	StepAfterBuild  = "after-build"
)

// Destination is somewhere builds are published.
type Destination struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Type string `json:"type"` // publisher id: "itch", "script"
	Mode string `json:"mode"` // ModeAuto, ModeAsk or ModeNotify
	// Targets this destination takes (empty = all).
	Targets []engine.Target `json:"targets,omitempty"`
	// Kinds this destination takes (empty = release only), so a development build is never uploaded by accident.
	Kinds       []engine.BuildKind `json:"kinds,omitempty"`
	Settings    map[string]string  `json:"settings,omitempty"`
	Credentials []string           `json:"credentials,omitempty"`
}

// Publish modes.
const (
	ModeAuto   = "auto"   // upload as soon as a matching build succeeds
	ModeAsk    = "ask"    // show a Publish button; one click uploads
	ModeNotify = "notify" // never upload; tell you the build is ready to upload yourself
)

// Accepts reports whether the destination takes builds of this target and kind.
func (d Destination) Accepts(t engine.Target, k engine.BuildKind) bool {
	if len(d.Targets) > 0 && !contains(d.Targets, t) {
		return false
	}
	kinds := d.Kinds
	if len(kinds) == 0 {
		kinds = []engine.BuildKind{engine.KindRelease}
	}
	return contains(kinds, k)
}

func contains[T comparable](list []T, v T) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// AllCredentials lists every credential name the config refers to.
func (c Config) AllCredentials() []string {
	seen := map[string]bool{}
	var out []string
	add := func(names ...string) {
		for _, n := range names {
			n = strings.TrimSpace(n)
			if n != "" && !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	add(c.GitCredential, c.WebhookCredential)
	add(c.Credentials...)
	for _, s := range c.Steps {
		add(s.Credentials...)
	}
	for _, d := range c.Publish {
		add(d.Credentials...)
	}
	return out
}

// Destination returns the destination with this id.
func (c Config) Destination(id string) (Destination, bool) {
	for _, d := range c.Publish {
		if d.ID == id {
			return d, true
		}
	}
	return Destination{}, false
}

// JobType is what a job does.
type JobType string

const (
	JobPipeline JobType = "pipeline" // checkout, tests, build, auto publishes
	JobPublish  JobType = "publish"  // upload one build to one destination
	JobTask     JobType = "task"     // a script task, usually from an automation
)

// JobState is where a job is.
type JobState string

const (
	Queued    JobState = "queued"
	Running   JobState = "running"
	Succeeded JobState = "succeeded"
	Unstable  JobState = "unstable" // finished, but tests failed and the project lets builds continue
	Failed    JobState = "failed"
	Cancelled JobState = "cancelled"
	Skipped   JobState = "skipped" // stages only: nothing to do
)

// Done reports whether the state is final.
func (s JobState) Done() bool { return s != Queued && s != Running }

// JobParams are a run's choices ("Build with parameters"). Zero values mean "use the project's config".
type JobParams struct {
	Ref       string           `json:"ref,omitempty"` // branch, tag or commit; empty = project branch
	Kind      engine.BuildKind `json:"kind,omitempty"`
	Targets   []engine.Target  `json:"targets,omitempty"`
	SkipTests bool             `json:"skipTests,omitempty"`
	SkipBuild bool             `json:"skipBuild,omitempty"`
	Suites    []string         `json:"suites,omitempty"`
	Filter    string           `json:"filter,omitempty"`
	Tests     []string         `json:"tests,omitempty"`     // only these tests (re-run failed)
	NoPublish bool             `json:"noPublish,omitempty"` // skip auto publishes for this run
	BuildID   int64            `json:"buildId,omitempty"`   // publish jobs
	Dest      string           `json:"dest,omitempty"`      // publish jobs: destination id
	Note      string           `json:"note,omitempty"`
	// Creds, when set, replaces the project's credential choices for this run (Build with parameters).
	Creds *RunCredentials `json:"creds,omitempty"`
	// Task is the script a task job runs.
	Task  *TaskSpec         `json:"task,omitempty"`
	Extra map[string]string `json:"extra,omitempty"`
}

// RunCredentials are the credentials one run uses, chosen on Build with parameters. Every field is explicit:
// "" means none for that role.
type RunCredentials struct {
	Git     string   `json:"git"`     // GitHub token for the clone
	Webhook string   `json:"webhook"` // where this run's updates go ("" = the global webhook)
	Itch    string   `json:"itch"`    // butler key for this run's itch.io uploads ("" = each destination's own)
	Env     []string `json:"env"`     // credentials passed to tests and builds
}

// Names lists every credential the run chose.
func (rc *RunCredentials) Names() []string {
	if rc == nil {
		return nil
	}
	var out []string
	for _, n := range append([]string{rc.Git, rc.Webhook, rc.Itch}, rc.Env...) {
		if n != "" {
			out = append(out, n)
		}
	}
	return out
}

// Job is one run.
type Job struct {
	ID              int64
	ProjectID       int64
	Number          int
	Type            JobType
	State           JobState
	Params          JobParams
	Commit          string
	CreatedBy       string
	CreatedAt       time.Time
	StartedAt       *time.Time
	EndedAt         *time.Time
	Error           string
	CancelRequested bool
}

// Duration is how long the job ran (so far).
func (j Job) Duration() time.Duration {
	if j.StartedAt == nil {
		return 0
	}
	end := time.Now()
	if j.EndedAt != nil {
		end = *j.EndedAt
	}
	return end.Sub(*j.StartedAt)
}

// Stage is one step of a job, shown in the stage view.
type Stage struct {
	ID        int64
	JobID     int64
	Idx       int
	Name      string
	State     JobState
	StartedAt *time.Time
	EndedAt   *time.Time
	Detail    string
	Usage     usage.Summary // CPU time, peak memory and the biggest processes (zero for stages run no process)
}

// Duration is how long the stage ran (so far).
func (s Stage) Duration() time.Duration {
	if s.StartedAt == nil {
		return 0
	}
	end := time.Now()
	if s.EndedAt != nil {
		end = *s.EndedAt
	}
	return end.Sub(*s.StartedAt)
}

// Build is a player a job produced.
type Build struct {
	ID         int64
	JobID      int64
	ProjectID  int64
	JobNumber  int
	Target     engine.Target
	Kind       engine.BuildKind
	Commit     string
	SizeBytes  int64
	Path       string // folder holding the build
	AppVersion string // the game's own version when the engine reported it, else ""
	CreatedAt  time.Time
	DeletedAt  *time.Time
}

// TestRun is one suite's results in a job.
type TestRun struct {
	ID          int64
	JobID       int64
	ProjectID   int64
	Suite       string
	Passed      int
	Failed      int
	Skipped     int
	DurationMs  int64
	ResultsPath string
	Note        string // why the suite was skipped or crashed
}

// TestCase is one test's result.
type TestCase struct {
	ID         int64
	TestRunID  int64
	FullName   string
	Assembly   string
	Outcome    string
	DurationMs int64
	Message    string
	Stack      string
	JobNumber  int // filled by history queries
}

// AuditEntry records who did what.
type AuditEntry struct {
	ID        int64
	At        time.Time
	Actor     string
	Command   string
	ProjectID int64
	Detail    string
}

// Approval is a request from an agent that waits for a person: publish a build, delete a build, or anything else
// the agent asks for with a reason.
type Approval struct {
	ID          int64
	ProjectID   int64
	Kind        string // ApprovePublish, ApproveDeleteBuild or ApproveRequest
	Summary     string // what will happen, in one line
	Reason      string // why the agent asks
	Payload     ApprovalPayload
	RequestedBy string
	CreatedAt   time.Time
	State       string // ApprovalPending, ApprovalApproved or ApprovalRejected
	DecidedBy   string
	DecidedAt   *time.Time
	Note        string // the person's answer, passed back to the agent
	JobNumber   int    // the job an approved publish started
}

// ApprovalPayload is what an approval acts on.
type ApprovalPayload struct {
	BuildID int64  `json:"buildId,omitempty"`
	Dest    string `json:"dest,omitempty"`
	Details string `json:"details,omitempty"`
}

// Approval kinds and states.
const (
	ApprovePublish     = "publish"
	ApproveDeleteBuild = "delete-build"
	ApproveRequest     = "request"

	ApprovalPending  = "pending"
	ApprovalApproved = "approved"
	ApprovalRejected = "rejected"
)

// TaskSpec is a script task: a command run in the project's clone (or a scratch folder), with chosen credentials.
type TaskSpec struct {
	Name        string   `json:"name"`
	Script      string   `json:"script"`
	Shell       string   `json:"shell,omitempty"` // "cmd" (default) or "powershell"
	Credentials []string `json:"credentials,omitempty"`
	// Checkout runs the task in a fresh checkout of the project's repository; otherwise in a scratch folder.
	Checkout bool `json:"checkout"`
}

// Automation runs a build setup or a script task on a schedule, every few hours, on new commits, or on demand.
type Automation struct {
	ID         int64
	ProjectID  int64
	Name       string
	Enabled    bool
	Trigger    AutomationTrigger
	Action     AutomationAction
	LastRunAt  *time.Time
	LastJob    int
	LastCommit string // newest commit seen on the branch (commit triggers)
	NextRunAt  *time.Time
	CreatedAt  time.Time
}

// AutomationTrigger says when an automation runs.
type AutomationTrigger struct {
	Kind        string `json:"kind"`                  // TriggerSchedule, TriggerInterval, TriggerCommits or TriggerManual
	Time        string `json:"time,omitempty"`        // schedule: "HH:MM", local time
	Days        []int  `json:"days,omitempty"`        // schedule: weekdays, 0 = Sunday; empty = every day
	Hours       int    `json:"hours,omitempty"`       // interval
	PollMinutes int    `json:"pollMinutes,omitempty"` // commits: how often to look (default 5)
}

// AutomationAction says what an automation does.
type AutomationAction struct {
	Kind  string    `json:"kind"`            // ActionBuild or ActionScript
	Setup string    `json:"setup,omitempty"` // build: "" = project settings, "default" = build default, else a template id
	Task  *TaskSpec `json:"task,omitempty"`  // script
}

// Trigger and action kinds.
const (
	TriggerSchedule = "schedule"
	TriggerInterval = "interval"
	TriggerCommits  = "commits"
	TriggerManual   = "manual"

	ActionBuild  = "build"
	ActionScript = "script"
)
