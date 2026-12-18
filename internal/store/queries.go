package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/secrets"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// ---- projects ----

const projectCols = `id, name, engine, repo, branch, subdir, config, created_at, updated_at, locked_by, locked_at`

func scanProject(row interface{ Scan(...any) error }) (model.Project, error) {
	var p model.Project
	var cfg string
	var created, updated int64
	var locked sql.NullInt64
	if err := row.Scan(&p.ID, &p.Name, &p.Engine, &p.Repo, &p.Branch, &p.Subdir, &cfg, &created, &updated, &p.LockedBy, &locked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return p, ErrNotFound
		}
		return p, err
	}
	if err := json.Unmarshal([]byte(cfg), &p.Config); err != nil {
		return p, err
	}
	p.CreatedAt, p.UpdatedAt, p.LockedAt = fromMs(created), fromMs(updated), fromNullMs(locked)
	return p, nil
}

// CreateProject inserts a project and sets its ID.
func (s *Store) CreateProject(p *model.Project) error {
	now := time.Now()
	res, err := s.db.Exec(`INSERT INTO projects (name, engine, repo, branch, subdir, config, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, p.Name, p.Engine, p.Repo, p.Branch, p.Subdir, toJSON(p.Config), ms(now), ms(now))
	if err != nil {
		return err
	}
	p.ID, _ = res.LastInsertId()
	p.CreatedAt, p.UpdatedAt = now, now
	return nil
}

// UpdateProject saves a project.
func (s *Store) UpdateProject(p *model.Project) error {
	p.UpdatedAt = time.Now()
	_, err := s.db.Exec(`UPDATE projects SET name=?, engine=?, repo=?, branch=?, subdir=?, config=?, updated_at=? WHERE id=?`,
		p.Name, p.Engine, p.Repo, p.Branch, p.Subdir, toJSON(p.Config), ms(p.UpdatedAt), p.ID)
	return err
}

// DeleteProject removes a project and its jobs, builds and results rows (files are removed by the caller).
func (s *Store) DeleteProject(id int64) error {
	_, err := s.db.Exec(`DELETE FROM projects WHERE id=?`, id)
	return err
}

// GetProject loads one project.
func (s *Store) GetProject(id int64) (model.Project, error) {
	return scanProject(s.db.QueryRow(`SELECT `+projectCols+` FROM projects WHERE id=?`, id))
}

// ListProjects returns every project by name.
func (s *Store) ListProjects() ([]model.Project, error) {
	rows, err := s.db.Query(`SELECT ` + projectCols + ` FROM projects ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Project
	for rows.Next() {
		p, err := scanProject(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// ---- jobs ----

const jobCols = `id, project_id, number, type, state, params, commit_sha, created_by, created_at, started_at, ended_at, error, cancel_requested`

func scanJob(row interface{ Scan(...any) error }) (model.Job, error) {
	var j model.Job
	var params string
	var created int64
	var started, ended sql.NullInt64
	var cancel int
	if err := row.Scan(&j.ID, &j.ProjectID, &j.Number, &j.Type, &j.State, &params, &j.Commit, &j.CreatedBy,
		&created, &started, &ended, &j.Error, &cancel); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return j, ErrNotFound
		}
		return j, err
	}
	_ = json.Unmarshal([]byte(params), &j.Params)
	j.CreatedAt = fromMs(created)
	j.StartedAt, j.EndedAt = fromNullMs(started), fromNullMs(ended)
	j.CancelRequested = cancel != 0
	return j, nil
}

func (s *Store) queryJobs(q string, args ...any) ([]model.Job, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Job
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

// CreateJob queues a job and gives it the project's next number.
func (s *Store) CreateJob(projectID int64, typ model.JobType, params model.JobParams, createdBy string) (model.Job, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return model.Job{}, err
	}
	defer tx.Rollback()
	var number int
	if err := tx.QueryRow(`SELECT next_number FROM projects WHERE id=?`, projectID).Scan(&number); err != nil {
		return model.Job{}, err
	}
	if _, err := tx.Exec(`UPDATE projects SET next_number=? WHERE id=?`, number+1, projectID); err != nil {
		return model.Job{}, err
	}
	now := time.Now()
	res, err := tx.Exec(`INSERT INTO jobs (project_id, number, type, state, params, created_by, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		projectID, number, typ, model.Queued, toJSON(params), createdBy, ms(now))
	if err != nil {
		return model.Job{}, err
	}
	id, _ := res.LastInsertId()
	if err := tx.Commit(); err != nil {
		return model.Job{}, err
	}
	return model.Job{ID: id, ProjectID: projectID, Number: number, Type: typ, State: model.Queued, Params: params,
		CreatedBy: createdBy, CreatedAt: now}, nil
}

// GetJob loads a job by id.
func (s *Store) GetJob(id int64) (model.Job, error) {
	return scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE id=?`, id))
}

// GetJobByNumber loads a project's job by its number.
func (s *Store) GetJobByNumber(projectID int64, number int) (model.Job, error) {
	return scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE project_id=? AND number=?`, projectID, number))
}

// ListJobs returns a project's newest jobs.
func (s *Store) ListJobs(projectID int64, limit int) ([]model.Job, error) {
	return s.queryJobs(`SELECT `+jobCols+` FROM jobs WHERE project_id=? ORDER BY number DESC LIMIT ?`, projectID, limit)
}

// ActiveJobs returns queued and running jobs, oldest first.
func (s *Store) ActiveJobs() ([]model.Job, error) {
	return s.queryJobs(`SELECT ` + jobCols + ` FROM jobs WHERE state IN ('queued','running') ORDER BY id`)
}

// NextQueued returns the oldest queued job of one of the types.
func (s *Store) NextQueued(types ...model.JobType) (model.Job, error) {
	return s.NextQueuedExcept(nil, types...)
}

// NextQueuedExcept returns the oldest queued job of one of the types whose project is not in skip.
func (s *Store) NextQueuedExcept(skip []int64, types ...model.JobType) (model.Job, error) {
	args := make([]any, 0, len(types)+len(skip))
	for _, t := range types {
		args = append(args, t)
	}
	q := `SELECT ` + jobCols + ` FROM jobs WHERE state='queued' AND type IN (` + marks(len(types)) + `)`
	if len(skip) > 0 {
		q += ` AND project_id NOT IN (` + marks(len(skip)) + `)`
		for _, id := range skip {
			args = append(args, id)
		}
	}
	return scanJob(s.db.QueryRow(q+` ORDER BY id LIMIT 1`, args...))
}

func marks(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

// ErrNotQueued is returned by StartJob when the job is no longer queued (it was cancelled in the meantime).
var ErrNotQueued = errors.New("the job is no longer queued")

// StartJob marks a queued job running, or returns ErrNotQueued.
func (s *Store) StartJob(id int64) error {
	res, err := s.db.Exec(`UPDATE jobs SET state='running', started_at=? WHERE id=? AND state='queued'`, ms(time.Now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotQueued
	}
	return nil
}

// FinishJob sets a job's final state.
func (s *Store) FinishJob(id int64, state model.JobState, errText string) error {
	_, err := s.db.Exec(`UPDATE jobs SET state=?, ended_at=?, error=? WHERE id=?`, state, ms(time.Now()), errText, id)
	return err
}

// SetJobCommit records the commit a job checked out.
func (s *Store) SetJobCommit(id int64, commit string) error {
	_, err := s.db.Exec(`UPDATE jobs SET commit_sha=? WHERE id=?`, commit, id)
	return err
}

// RequestCancel flags a job for cancellation. A queued job is cancelled at once.
func (s *Store) RequestCancel(id int64) error {
	if _, err := s.db.Exec(`UPDATE jobs SET state='cancelled', ended_at=? WHERE id=? AND state='queued'`, ms(time.Now()), id); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE jobs SET cancel_requested=1 WHERE id=?`, id)
	return err
}

// FailInterrupted marks jobs left running by a previous process as failed. Called at startup.
func (s *Store) FailInterrupted() error {
	now := ms(time.Now())
	if _, err := s.db.Exec(`UPDATE jobs SET state='failed', ended_at=?, error='BlondieBuilder stopped while this job was running' WHERE state='running'`, now); err != nil {
		return err
	}
	_, err := s.db.Exec(`UPDATE stages SET state='failed', ended_at=? WHERE state='running'`, now)
	return err
}

// ---- stages ----

// AddStage starts a stage.
func (s *Store) AddStage(jobID int64, idx int, name string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO stages (job_id, idx, name, state, started_at) VALUES (?, ?, ?, 'running', ?)`,
		jobID, idx, name, ms(time.Now()))
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// FinishStage sets a stage's final state.
func (s *Store) FinishStage(id int64, state model.JobState, detail string) error {
	_, err := s.db.Exec(`UPDATE stages SET state=?, ended_at=?, detail=? WHERE id=?`, state, ms(time.Now()), detail, id)
	return err
}

// SetStageUsage records what a stage cost.
func (s *Store) SetStageUsage(id int64, u usage.Summary) error {
	_, err := s.db.Exec(`UPDATE stages SET cpu_ms=?, peak_mem=?, procs=? WHERE id=?`,
		u.CPU.Milliseconds(), u.PeakMemory, toJSON(u.Top), id)
	return err
}

// StagesForJobs returns stages grouped by job id.
func (s *Store) StagesForJobs(jobIDs ...int64) (map[int64][]model.Stage, error) {
	out := map[int64][]model.Stage{}
	if len(jobIDs) == 0 {
		return out, nil
	}
	ph := strings.TrimSuffix(strings.Repeat("?,", len(jobIDs)), ",")
	args := make([]any, len(jobIDs))
	for i, id := range jobIDs {
		args[i] = id
	}
	rows, err := s.db.Query(`SELECT id, job_id, idx, name, state, started_at, ended_at, detail, cpu_ms, peak_mem, procs FROM stages WHERE job_id IN (`+ph+`) ORDER BY job_id, idx`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st model.Stage
		var started, ended sql.NullInt64
		var cpuMs int64
		var procs string
		if err := rows.Scan(&st.ID, &st.JobID, &st.Idx, &st.Name, &st.State, &started, &ended, &st.Detail,
			&cpuMs, &st.Usage.PeakMemory, &procs); err != nil {
			return nil, err
		}
		st.StartedAt, st.EndedAt = fromNullMs(started), fromNullMs(ended)
		st.Usage.CPU = time.Duration(cpuMs) * time.Millisecond
		if procs != "" {
			json.Unmarshal([]byte(procs), &st.Usage.Top)
		}
		out[st.JobID] = append(out[st.JobID], st)
	}
	return out, rows.Err()
}

// ---- builds ----

const buildCols = `b.id, b.job_id, b.project_id, j.number, b.target, b.kind, b.commit_sha, b.size_bytes, b.path, b.created_at, b.deleted_at, b.app_version`

func (s *Store) queryBuilds(q string, args ...any) ([]model.Build, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Build
	for rows.Next() {
		var b model.Build
		var created int64
		var deleted sql.NullInt64
		if err := rows.Scan(&b.ID, &b.JobID, &b.ProjectID, &b.JobNumber, &b.Target, &b.Kind, &b.Commit, &b.SizeBytes,
			&b.Path, &created, &deleted, &b.AppVersion); err != nil {
			return nil, err
		}
		b.CreatedAt, b.DeletedAt = fromMs(created), fromNullMs(deleted)
		b.Path = s.absoluteBuildPath(b.Path)
		out = append(out, b)
	}
	return out, rows.Err()
}

// AddBuild records a build.
func (s *Store) AddBuild(b *model.Build) error {
	b.CreatedAt = time.Now()
	res, err := s.db.Exec(`INSERT INTO builds (job_id, project_id, target, kind, commit_sha, size_bytes, path, created_at, app_version) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		b.JobID, b.ProjectID, b.Target, b.Kind, b.Commit, b.SizeBytes, s.relativeBuildPath(b.Path), ms(b.CreatedAt), b.AppVersion)
	if err != nil {
		return err
	}
	b.ID, _ = res.LastInsertId()
	return nil
}

// GetBuild loads a build.
func (s *Store) GetBuild(id int64) (model.Build, error) {
	list, err := s.queryBuilds(`SELECT `+buildCols+` FROM builds b JOIN jobs j ON j.id=b.job_id WHERE b.id=?`, id)
	if err != nil {
		return model.Build{}, err
	}
	if len(list) == 0 {
		return model.Build{}, ErrNotFound
	}
	return list[0], nil
}

// BuildsForJob returns a job's builds.
func (s *Store) BuildsForJob(jobID int64) ([]model.Build, error) {
	return s.queryBuilds(`SELECT `+buildCols+` FROM builds b JOIN jobs j ON j.id=b.job_id WHERE b.job_id=? ORDER BY b.target`, jobID)
}

// LiveBuilds returns a project's builds that still have files, newest first.
func (s *Store) LiveBuilds(projectID int64) ([]model.Build, error) {
	return s.queryBuilds(`SELECT `+buildCols+` FROM builds b JOIN jobs j ON j.id=b.job_id WHERE b.project_id=? AND b.deleted_at IS NULL ORDER BY b.id DESC`, projectID)
}

// MarkBuildDeleted records that a build's files are gone.
func (s *Store) MarkBuildDeleted(id int64) error {
	_, err := s.db.Exec(`UPDATE builds SET deleted_at=? WHERE id=?`, ms(time.Now()), id)
	return err
}

// ---- tests ----

// AddTestRun stores a suite's results and cases.
func (s *Store) AddTestRun(r *model.TestRun, cases []model.TestCase) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO test_runs (job_id, project_id, suite, passed, failed, skipped, duration_ms, results_path, note) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.JobID, r.ProjectID, r.Suite, r.Passed, r.Failed, r.Skipped, r.DurationMs, r.ResultsPath, r.Note)
	if err != nil {
		return err
	}
	r.ID, _ = res.LastInsertId()
	stmt, err := tx.Prepare(`INSERT INTO test_cases (test_run_id, full_name, assembly, outcome, duration_ms, message, stack) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, c := range cases {
		if _, err := stmt.Exec(r.ID, c.FullName, c.Assembly, c.Outcome, c.DurationMs, c.Message, c.Stack); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// TestRunsForJob returns a job's suite results.
func (s *Store) TestRunsForJob(jobID int64) ([]model.TestRun, error) {
	rows, err := s.db.Query(`SELECT id, job_id, project_id, suite, passed, failed, skipped, duration_ms, results_path, note FROM test_runs WHERE job_id=? ORDER BY id`, jobID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.TestRun
	for rows.Next() {
		var r model.TestRun
		if err := rows.Scan(&r.ID, &r.JobID, &r.ProjectID, &r.Suite, &r.Passed, &r.Failed, &r.Skipped, &r.DurationMs, &r.ResultsPath, &r.Note); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *Store) queryCases(q string, args ...any) ([]model.TestCase, error) {
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.TestCase
	for rows.Next() {
		var c model.TestCase
		if err := rows.Scan(&c.ID, &c.TestRunID, &c.FullName, &c.Assembly, &c.Outcome, &c.DurationMs, &c.Message, &c.Stack, &c.JobNumber); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

const caseCols = `c.id, c.test_run_id, c.full_name, c.assembly, c.outcome, c.duration_ms, c.message, c.stack, j.number`

// FailedCasesForJob returns a job's failed tests.
func (s *Store) FailedCasesForJob(jobID int64) ([]model.TestCase, error) {
	return s.queryCases(`SELECT `+caseCols+` FROM test_cases c JOIN test_runs r ON r.id=c.test_run_id JOIN jobs j ON j.id=r.job_id
		WHERE r.job_id=? AND c.outcome='failed' ORDER BY c.assembly, c.full_name`, jobID)
}

// CaseHistory returns a test's results across a project's newest runs.
func (s *Store) CaseHistory(projectID int64, fullName string, limit int) ([]model.TestCase, error) {
	return s.queryCases(`SELECT `+caseCols+` FROM test_cases c JOIN test_runs r ON r.id=c.test_run_id JOIN jobs j ON j.id=r.job_id
		WHERE r.project_id=? AND c.full_name=? ORDER BY j.number DESC LIMIT ?`, projectID, fullName, limit)
}

// FlakyNames returns which of the names both passed and failed in the project's last `window` runs.
func (s *Store) FlakyNames(projectID int64, names []string, window int) (map[string]bool, error) {
	out := map[string]bool{}
	for _, n := range names {
		hist, err := s.CaseHistory(projectID, n, window)
		if err != nil {
			return nil, err
		}
		var pass, fail bool
		for _, h := range hist {
			pass = pass || h.Outcome == "passed"
			fail = fail || h.Outcome == "failed"
		}
		out[n] = pass && fail
	}
	return out, nil
}

// ---- credentials (secrets.Storage) ----

var _ secrets.Storage = (*Store)(nil)

// PutCredential stores an encrypted credential.
func (s *Store) PutCredential(name, kind, description string, blob []byte, now time.Time) error {
	_, err := s.db.Exec(`INSERT INTO credentials (name, kind, description, blob, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(name) DO UPDATE SET kind=excluded.kind, description=excluded.description, blob=excluded.blob, updated_at=excluded.updated_at`,
		name, kind, description, blob, ms(now), ms(now))
	return err
}

// GetCredential returns an encrypted credential.
func (s *Store) GetCredential(name string) ([]byte, bool, error) {
	var blob []byte
	err := s.db.QueryRow(`SELECT blob FROM credentials WHERE name=?`, name).Scan(&blob)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return blob, err == nil, err
}

// ListCredentials returns credential metadata.
func (s *Store) ListCredentials() ([]secrets.Meta, error) {
	rows, err := s.db.Query(`SELECT name, kind, description, created_at, updated_at FROM credentials`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []secrets.Meta
	for rows.Next() {
		var m secrets.Meta
		var c, u int64
		if err := rows.Scan(&m.Name, &m.Kind, &m.Description, &c, &u); err != nil {
			return nil, err
		}
		m.CreatedAt, m.UpdatedAt = fromMs(c), fromMs(u)
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteCredential removes a credential.
func (s *Store) DeleteCredential(name string) error {
	_, err := s.db.Exec(`DELETE FROM credentials WHERE name=?`, name)
	return err
}

// ---- settings ----

// Setting returns a setting or def.
func (s *Store) Setting(key, def string) string {
	var v string
	if err := s.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return def
	}
	return v
}

// SetSetting saves a setting.
func (s *Store) SetSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// ---- audit ----

// Audit records an action.
func (s *Store) Audit(actor, command string, projectID int64, detail string) {
	s.db.Exec(`INSERT INTO audit (at, actor, command, project_id, detail) VALUES (?, ?, ?, ?, ?)`, ms(time.Now()), actor, command, projectID, detail)
}

// ListAudit returns the newest audit entries.
func (s *Store) ListAudit(limit int) ([]model.AuditEntry, error) {
	rows, err := s.db.Query(`SELECT id, at, actor, command, project_id, detail FROM audit ORDER BY id DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.AuditEntry
	for rows.Next() {
		var e model.AuditEntry
		var at int64
		if err := rows.Scan(&e.ID, &at, &e.Actor, &e.Command, &e.ProjectID, &e.Detail); err != nil {
			return nil, err
		}
		e.At = fromMs(at)
		out = append(out, e)
	}
	return out, rows.Err()
}

// ---- agent keys ----

// AgentKey is an API key's record; the key itself is never stored, only its hash.
type AgentKey struct {
	ID         int64
	Name       string
	Prefix     string // the first characters, so people can tell keys apart
	CreatedAt  time.Time
	LastUsedAt *time.Time
}

// AddAgentKey stores a new key's hash.
func (s *Store) AddAgentKey(name, hash, prefix string) error {
	_, err := s.db.Exec(`INSERT INTO agent_keys (name, hash, prefix, created_at) VALUES (?, ?, ?, ?)`, name, hash, prefix, ms(time.Now()))
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errors.New("an agent with that name already has a key")
	}
	return err
}

// AgentByHash finds the agent a key hash belongs to and records that it was used.
func (s *Store) AgentByHash(hash string) (AgentKey, bool) {
	var k AgentKey
	var created int64
	var used sql.NullInt64
	err := s.db.QueryRow(`SELECT id, name, prefix, created_at, last_used_at FROM agent_keys WHERE hash=?`, hash).
		Scan(&k.ID, &k.Name, &k.Prefix, &created, &used)
	if err != nil {
		return k, false
	}
	k.CreatedAt, k.LastUsedAt = fromMs(created), fromNullMs(used)
	if k.LastUsedAt == nil || time.Since(*k.LastUsedAt) > time.Minute {
		s.db.Exec(`UPDATE agent_keys SET last_used_at=? WHERE id=?`, ms(time.Now()), k.ID)
	}
	return k, true
}

// AgentKeyHashByName returns the stored hash for a name (used to check the command line's key file).
func (s *Store) AgentKeyHashByName(name string) (string, bool) {
	var h string
	err := s.db.QueryRow(`SELECT hash FROM agent_keys WHERE name=?`, name).Scan(&h)
	return h, err == nil
}

// ListAgentKeys returns every key record by name.
func (s *Store) ListAgentKeys() ([]AgentKey, error) {
	rows, err := s.db.Query(`SELECT id, name, prefix, created_at, last_used_at FROM agent_keys ORDER BY name COLLATE NOCASE`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AgentKey
	for rows.Next() {
		var k AgentKey
		var created int64
		var used sql.NullInt64
		if err := rows.Scan(&k.ID, &k.Name, &k.Prefix, &created, &used); err != nil {
			return nil, err
		}
		k.CreatedAt, k.LastUsedAt = fromMs(created), fromNullMs(used)
		out = append(out, k)
	}
	return out, rows.Err()
}

// DeleteAgentKey revokes a key by id.
func (s *Store) DeleteAgentKey(id int64) error {
	_, err := s.db.Exec(`DELETE FROM agent_keys WHERE id=?`, id)
	return err
}

// DeleteAgentKeyByName revokes a key by name.
func (s *Store) DeleteAgentKeyByName(name string) error {
	_, err := s.db.Exec(`DELETE FROM agent_keys WHERE name=?`, name)
	return err
}

// ---- human takeover ----

// SetProjectLock gives a person control of a project (agents become read-only); an empty by releases it.
func (s *Store) SetProjectLock(id int64, by string) error {
	var at any
	if by != "" {
		at = ms(time.Now())
	}
	_, err := s.db.Exec(`UPDATE projects SET locked_by=?, locked_at=? WHERE id=?`, by, at, id)
	return err
}

const approvalCols = `id, project_id, kind, summary, reason, payload, requested_by, created_at, state, decided_by, decided_at, note, job_number`

func scanApproval(row interface{ Scan(...any) error }) (model.Approval, error) {
	var a model.Approval
	var payload string
	var created int64
	var decided sql.NullInt64
	if err := row.Scan(&a.ID, &a.ProjectID, &a.Kind, &a.Summary, &a.Reason, &payload, &a.RequestedBy, &created, &a.State,
		&a.DecidedBy, &decided, &a.Note, &a.JobNumber); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return a, ErrNotFound
		}
		return a, err
	}
	json.Unmarshal([]byte(payload), &a.Payload)
	a.CreatedAt, a.DecidedAt = fromMs(created), fromNullMs(decided)
	return a, nil
}

// CreateApproval files a request in the approvals inbox.
func (s *Store) CreateApproval(a *model.Approval) error {
	a.CreatedAt, a.State = time.Now(), model.ApprovalPending
	res, err := s.db.Exec(`INSERT INTO approvals (project_id, kind, summary, reason, payload, requested_by, created_at, state) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		a.ProjectID, a.Kind, a.Summary, a.Reason, toJSON(a.Payload), a.RequestedBy, ms(a.CreatedAt), a.State)
	if err != nil {
		return err
	}
	a.ID, _ = res.LastInsertId()
	return nil
}

// GetApproval loads one request.
func (s *Store) GetApproval(id int64) (model.Approval, error) {
	return scanApproval(s.db.QueryRow(`SELECT `+approvalCols+` FROM approvals WHERE id=?`, id))
}

// ListApprovals returns requests in a state ("" = any), newest first.
func (s *Store) ListApprovals(state string, limit int) ([]model.Approval, error) {
	q := `SELECT ` + approvalCols + ` FROM approvals`
	var args []any
	if state != "" {
		q += ` WHERE state=?`
		args = append(args, state)
	}
	q += ` ORDER BY id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Approval
	for rows.Next() {
		a, err := scanApproval(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// PendingApprovals counts requests waiting for a person.
func (s *Store) PendingApprovals() int {
	var n int
	s.db.QueryRow(`SELECT COUNT(*) FROM approvals WHERE state='pending'`).Scan(&n)
	return n
}

// DecideApproval records a decision; it fails when the request was already decided.
func (s *Store) DecideApproval(id int64, state, by, note string, jobNumber int) error {
	res, err := s.db.Exec(`UPDATE approvals SET state=?, decided_by=?, decided_at=?, note=?, job_number=? WHERE id=? AND state='pending'`,
		state, by, ms(time.Now()), note, jobNumber, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrAlreadyDecided
	}
	return nil
}

// ErrAlreadyDecided is returned by DecideApproval when someone decided the request first.
var ErrAlreadyDecided = errors.New("this request was already decided")

// SetApprovalJob records the job an approved request started.
func (s *Store) SetApprovalJob(id int64, jobNumber int) error {
	_, err := s.db.Exec(`UPDATE approvals SET job_number=? WHERE id=?`, jobNumber, id)
	return err
}

// ReopenApproval puts an approved request back to pending, when carrying it out failed.
func (s *Store) ReopenApproval(id int64) error {
	_, err := s.db.Exec(`UPDATE approvals SET state='pending', decided_by='', decided_at=NULL, note='', job_number=0 WHERE id=?`, id)
	return err
}

// ---- automations ----

const automationCols = `id, project_id, name, enabled, trigger_json, action_json, last_run_at, last_job, last_commit, next_run_at, created_at`

func scanAutomation(row interface{ Scan(...any) error }) (model.Automation, error) {
	var a model.Automation
	var enabled int
	var trig, act string
	var last, next sql.NullInt64
	var created int64
	if err := row.Scan(&a.ID, &a.ProjectID, &a.Name, &enabled, &trig, &act, &last, &a.LastJob, &a.LastCommit, &next, &created); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return a, ErrNotFound
		}
		return a, err
	}
	a.Enabled = enabled != 0
	json.Unmarshal([]byte(trig), &a.Trigger)
	json.Unmarshal([]byte(act), &a.Action)
	a.LastRunAt, a.NextRunAt, a.CreatedAt = fromNullMs(last), fromNullMs(next), fromMs(created)
	return a, nil
}

// SaveAutomation creates (ID 0) or updates an automation's definition. Run state is kept on update.
func (s *Store) SaveAutomation(a *model.Automation) error {
	en := 0
	if a.Enabled {
		en = 1
	}
	if a.ID == 0 {
		a.CreatedAt = time.Now()
		res, err := s.db.Exec(`INSERT INTO automations (project_id, name, enabled, trigger_json, action_json, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			a.ProjectID, a.Name, en, toJSON(a.Trigger), toJSON(a.Action), ms(a.CreatedAt))
		if err != nil {
			return err
		}
		a.ID, _ = res.LastInsertId()
		return nil
	}
	// A changed trigger gets a fresh next-run time from the scheduler.
	_, err := s.db.Exec(`UPDATE automations SET project_id=?, name=?, enabled=?, trigger_json=?, action_json=?, next_run_at=NULL WHERE id=?`,
		a.ProjectID, a.Name, en, toJSON(a.Trigger), toJSON(a.Action), a.ID)
	return err
}

// SetAutomationEnabled turns an automation on or off.
func (s *Store) SetAutomationEnabled(id int64, on bool) error {
	en := 0
	if on {
		en = 1
	}
	_, err := s.db.Exec(`UPDATE automations SET enabled=?, next_run_at=NULL WHERE id=?`, en, id)
	return err
}

// RecordAutomationRun stores that an automation started a job.
func (s *Store) RecordAutomationRun(id int64, job int, next *time.Time) error {
	_, err := s.db.Exec(`UPDATE automations SET last_run_at=?, last_job=?, next_run_at=? WHERE id=?`, ms(time.Now()), job, nullMs(next), id)
	return err
}

// SetAutomationNext stores when an automation runs next.
func (s *Store) SetAutomationNext(id int64, next *time.Time) error {
	_, err := s.db.Exec(`UPDATE automations SET next_run_at=? WHERE id=?`, nullMs(next), id)
	return err
}

// SetAutomationCommit stores the newest commit seen on the watched branch.
func (s *Store) SetAutomationCommit(id int64, commit string) error {
	_, err := s.db.Exec(`UPDATE automations SET last_commit=? WHERE id=?`, commit, id)
	return err
}

// GetAutomation loads one automation.
func (s *Store) GetAutomation(id int64) (model.Automation, error) {
	return scanAutomation(s.db.QueryRow(`SELECT `+automationCols+` FROM automations WHERE id=?`, id))
}

// ListAutomations returns automations (projectID 0 = all), by project then name.
func (s *Store) ListAutomations(projectID int64) ([]model.Automation, error) {
	q := `SELECT ` + automationCols + ` FROM automations`
	var args []any
	if projectID != 0 {
		q += ` WHERE project_id=?`
		args = append(args, projectID)
	}
	q += ` ORDER BY project_id, name COLLATE NOCASE`
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []model.Automation
	for rows.Next() {
		a, err := scanAutomation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// DeleteAutomation removes an automation.
func (s *Store) DeleteAutomation(id int64) error {
	_, err := s.db.Exec(`DELETE FROM automations WHERE id=?`, id)
	return err
}

// HeavyStage is a stage with the job and project it belongs to.
type HeavyStage struct {
	ProjectID int64
	JobNumber int
	Stage     model.Stage
}

// HeavyStages lists the stages since a time that used the most memory, then the most CPU.
func (s *Store) HeavyStages(since time.Time, limit int) ([]HeavyStage, error) {
	rows, err := s.db.Query(`SELECT j.project_id, j.number, st.id, st.job_id, st.idx, st.name, st.state, st.started_at,
		st.ended_at, st.detail, st.cpu_ms, st.peak_mem, st.procs
		FROM stages st JOIN jobs j ON j.id = st.job_id
		WHERE st.started_at >= ? AND (st.peak_mem > 0 OR st.cpu_ms > 0)
		ORDER BY st.peak_mem DESC, st.cpu_ms DESC LIMIT ?`, ms(since), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HeavyStage
	for rows.Next() {
		var h HeavyStage
		var started, ended sql.NullInt64
		var cpuMs int64
		var procs string
		st := &h.Stage
		if err := rows.Scan(&h.ProjectID, &h.JobNumber, &st.ID, &st.JobID, &st.Idx, &st.Name, &st.State, &started,
			&ended, &st.Detail, &cpuMs, &st.Usage.PeakMemory, &procs); err != nil {
			return nil, err
		}
		st.StartedAt, st.EndedAt = fromNullMs(started), fromNullMs(ended)
		st.Usage.CPU = time.Duration(cpuMs) * time.Millisecond
		if procs != "" {
			json.Unmarshal([]byte(procs), &st.Usage.Top)
		}
		out = append(out, h)
	}
	return out, rows.Err()
}
