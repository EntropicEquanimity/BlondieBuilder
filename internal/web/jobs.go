package web

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/engine"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/model"
)

// ---- starting builds ----

// ---- job page ----

type failureRow struct {
	model.TestCase
	Flaky bool
}

func (s *Server) loadJob(w http.ResponseWriter, r *http.Request) (model.Project, engine.Engine, model.Job, bool) {
	p, e, ok := s.loadProject(w, r)
	if !ok {
		return p, e, model.Job{}, false
	}
	n := atoi(r.PathValue("n"), -1)
	j, err := s.Store.GetJobByNumber(p.ID, n)
	if err != nil {
		http.NotFound(w, r)
		return p, e, j, false
	}
	return p, e, j, true
}

func (s *Server) jobPage(w http.ResponseWriter, r *http.Request) {
	p, e, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	stages, _ := s.Store.StagesForJobs(j.ID)
	runs, _ := s.Store.TestRunsForJob(j.ID)
	fails, _ := s.Store.FailedCasesForJob(j.ID)
	names := make([]string, len(fails))
	for i, f := range fails {
		names[i] = f.FullName
	}
	flaky, _ := s.Store.FlakyNames(p.ID, names, 10)
	rows := make([]failureRow, len(fails))
	for i, f := range fails {
		rows[i] = failureRow{TestCase: f, Flaky: flaky[f.FullName]}
	}
	builds, _ := s.Store.BuildsForJob(j.ID)
	var publishBuild *model.Build
	if j.Type == model.JobPublish {
		if b, err := s.Store.GetBuild(j.Params.BuildID); err == nil {
			publishBuild = &b
		}
	}
	var logSize int64
	if st, err := os.Stat(s.Exec.LogPath(p.ID, j.Number)); err == nil {
		logSize = st.Size()
	}
	title := fmt.Sprintf("%s #%d", p.Name, j.Number)
	s.render(w, r, "job", title, "home", map[string]any{
		"P": p, "J": j, "Stages": stages[j.ID], "Runs": runs, "Failures": rows,
		"Builds": s.buildRows(p, e, builds), "PublishBuild": publishBuild, "LogSize": logSize,
		"Dest": destName(p, j.Params.Dest),
	})
}

func destName(p model.Project, id string) string {
	if d, ok := p.Config.Destination(id); ok {
		return d.Name
	}
	return id
}

func (s *Server) jobStages(w http.ResponseWriter, r *http.Request) {
	_, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	stages, _ := s.Store.StagesForJobs(j.ID)
	s.partial(w, r, "job", "stages", map[string]any{"Stages": stages[j.ID], "J": j})
}

func (s *Server) jobStatus(w http.ResponseWriter, r *http.Request) {
	_, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]any{"state": j.State, "done": j.State.Done(), "duration": humanDuration(j.Duration())})
}

func (s *Server) jobLogRaw(w http.ResponseWriter, r *http.Request) {
	p, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	if r.URL.Query().Get("download") != "" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%d.log"`, safeFile(p.Name), j.Number))
	}
	http.ServeFile(w, r, s.Exec.LogPath(p.ID, j.Number))
}

// maxLiveLog is how much of an existing log the live view loads; the full log is a download.
const maxLiveLog = 2 << 20

// jobLogStream sends the log as server-sent events: what exists so far, then new output until the job ends.
func (s *Server) jobLogStream(w http.ResponseWriter, r *http.Request) {
	p, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	send := func(event string, data any) {
		b, _ := json.Marshal(data)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		flusher.Flush()
	}
	logPath := s.Exec.LogPath(p.ID, j.Number)
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
	}()
	buf := make([]byte, 64*1024)
	ticker := time.NewTicker(400 * time.Millisecond)
	defer ticker.Stop()
	lastCheck := time.Time{}
	done := false
	var carry []byte    // the start of a character split across two reads
	skipToLine := false // after jumping into the middle of a big log, start at the next whole line
	for {
		if f == nil {
			if ff, err := os.Open(logPath); err == nil {
				f = ff
				if st, err := f.Stat(); err == nil && st.Size() > maxLiveLog {
					f.Seek(st.Size()-maxLiveLog, io.SeekStart)
					send("truncated", st.Size())
					skipToLine = true
				}
			}
		}
		if f != nil {
			for {
				n, err := f.Read(buf)
				if n > 0 {
					data := append(carry, buf[:n]...)
					if skipToLine {
						if i := bytes.IndexByte(data, '\n'); i >= 0 {
							data, skipToLine = data[i+1:], false
						} else {
							data = nil
						}
					}
					cut := completeUTF8(data)
					if cut > 0 {
						send("chunk", string(data[:cut]))
					}
					carry = append([]byte(nil), data[cut:]...)
				}
				if err != nil || n == 0 {
					break
				}
			}
		}
		if done {
			if len(carry) > 0 {
				send("chunk", string(carry))
			}
			send("done", nil)
			return
		}
		if time.Since(lastCheck) > time.Second {
			lastCheck = time.Now()
			if cur, err := s.Store.GetJob(j.ID); err == nil && cur.State.Done() {
				done = true // one more read to drain, then stop
				continue
			}
		}
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
		}
	}
}

// completeUTF8 is how much of b ends on a whole UTF-8 character: a character cut off at the end of a read waits
// for the next read instead of turning into U+FFFD.
func completeUTF8(b []byte) int {
	for i := len(b) - 1; i >= 0 && i >= len(b)-utf8.UTFMax; i-- {
		if utf8.RuneStart(b[i]) {
			if utf8.FullRune(b[i:]) {
				return len(b)
			}
			return i
		}
	}
	return len(b)
}

func (s *Server) jobCancel(w http.ResponseWriter, r *http.Request) {
	p, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	s.Queue.Cancel(j.ID)
	s.Store.Audit(actor(r), "cancel job", p.ID, fmt.Sprintf("#%d", j.Number))
	redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", p.ID, j.Number), "Cancel requested")
}

func (s *Server) jobRerun(w http.ResponseWriter, r *http.Request) {
	p, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	params := j.Params
	if j.Type == model.JobPipeline && j.Commit != "" && r.FormValue("sameCommit") == "on" {
		params.Ref = j.Commit
	}
	nj, err := s.Store.CreateJob(p.ID, j.Type, params, actor(r))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "rerun job", p.ID, fmt.Sprintf("#%d as #%d", j.Number, nj.Number))
	s.Queue.Wake()
	redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", p.ID, nj.Number), "")
}

// jobRerunFailed runs only the tests that failed in a job, on the same commit, without building.
func (s *Server) jobRerunFailed(w http.ResponseWriter, r *http.Request) {
	p, _, j, ok := s.loadJob(w, r)
	if !ok {
		return
	}
	fails, _ := s.Store.FailedCasesForJob(j.ID)
	runs, _ := s.Store.TestRunsForJob(j.ID)
	if len(fails) == 0 {
		redirectErr(w, r, fmt.Sprintf("/projects/%d/jobs/%d", p.ID, j.Number), errors.New("no failed tests to re-run"))
		return
	}
	failedSuites := map[int64]string{}
	for _, tr := range runs {
		failedSuites[tr.ID] = tr.Suite
	}
	params := model.JobParams{Ref: j.Commit, SkipBuild: true, NoPublish: true, Note: fmt.Sprintf("failed tests of #%d", j.Number)}
	seenSuite, seenAsm := map[string]bool{}, map[string]bool{}
	var asms []string
	for _, f := range fails {
		params.Tests = append(params.Tests, f.FullName)
		if suite := failedSuites[f.TestRunID]; suite != "" && !seenSuite[suite] {
			seenSuite[suite] = true
			params.Suites = append(params.Suites, suite)
		}
		if f.Assembly != "" && !seenAsm[f.Assembly] {
			seenAsm[f.Assembly] = true
			asms = append(asms, f.Assembly)
		}
	}
	params.Filter = strings.Join(asms, ";")
	nj, err := s.Store.CreateJob(p.ID, model.JobPipeline, params, actor(r))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "rerun failed tests", p.ID, fmt.Sprintf("#%d as #%d", j.Number, nj.Number))
	s.Queue.Wake()
	redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", p.ID, nj.Number), "")
}

// ---- builds ----

func (s *Server) loadBuild(w http.ResponseWriter, r *http.Request) (model.Build, model.Project, bool) {
	id, ok := pathID(r, "id")
	if !ok {
		http.NotFound(w, r)
		return model.Build{}, model.Project{}, false
	}
	b, err := s.Store.GetBuild(id)
	if err != nil {
		http.NotFound(w, r)
		return b, model.Project{}, false
	}
	p, err := s.Store.GetProject(b.ProjectID)
	if err != nil {
		http.NotFound(w, r)
		return b, p, false
	}
	if b.DeletedAt != nil {
		http.Error(w, "this build was deleted by retention", http.StatusGone)
		return b, p, false
	}
	return b, p, true
}

func (s *Server) buildPublish(w http.ResponseWriter, r *http.Request) {
	b, p, ok := s.loadBuild(w, r)
	if !ok {
		return
	}
	d, ok := p.Config.Destination(r.PathValue("dest"))
	if !ok || !d.Accepts(b.Target, b.Kind) {
		http.Error(w, "this destination does not take this build", 400)
		return
	}
	if d.Mode == model.ModeNotify {
		http.Error(w, "this destination is set to Notify only: upload the build yourself", 400)
		return
	}
	j, err := s.Store.CreateJob(p.ID, model.JobPublish, model.JobParams{BuildID: b.ID, Dest: d.ID}, actor(r))
	if err != nil {
		http.Error(w, err.Error(), 500)
		return
	}
	s.Store.Audit(actor(r), "publish", p.ID, fmt.Sprintf("build #%d %s to %s", b.JobNumber, b.Target, d.Name))
	s.Queue.Wake()
	redirect(w, r, fmt.Sprintf("/projects/%d/jobs/%d", p.ID, j.Number), "")
}

func (s *Server) buildOpenFolder(w http.ResponseWriter, r *http.Request) {
	b, p, ok := s.loadBuild(w, r)
	if !ok {
		return
	}
	if !isLoopback(r) {
		http.Error(w, "folders open only on the PC running BlondieBuilder", 403)
		return
	}
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("explorer", b.Path)
	case "darwin":
		cmd = exec.Command("open", b.Path)
	default:
		cmd = exec.Command("xdg-open", b.Path)
	}
	cmd.Start()
	go cmd.Wait()
	http.Redirect(w, r, localReferer(r, fmt.Sprintf("/projects/%d", p.ID)), http.StatusSeeOther)
}

// buildDownload streams a build folder as a zip, without writing the zip to disk.
func (s *Server) buildDownload(w http.ResponseWriter, r *http.Request) {
	b, p, ok := s.loadBuild(w, r)
	if !ok {
		return
	}
	name := fmt.Sprintf("%s-%d-%s-%s.zip", safeFile(p.Name), b.JobNumber, b.Target, b.Kind)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+name+`"`)
	zw := zip.NewWriter(w)
	defer zw.Close()
	filepath.WalkDir(b.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(b.Path, p)
		info, err := d.Info()
		if err != nil {
			return nil
		}
		hdr, _ := zip.FileInfoHeader(info)
		hdr.Name = filepath.ToSlash(rel)
		hdr.Method = zip.Deflate
		out, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return nil
		}
		defer f.Close()
		_, err = io.Copy(out, f)
		return err
	})
}

// play serves a WebGL build with the headers its compressed files need.
func (s *Server) play(w http.ResponseWriter, r *http.Request) {
	b, _, ok := s.loadBuild(w, r)
	if !ok {
		return
	}
	rel := path.Clean("/" + r.PathValue("path"))
	if rel == "/" {
		rel = "/index.html"
	}
	full := filepath.Join(b.Path, filepath.FromSlash(rel))
	if !strings.HasPrefix(full, filepath.Clean(b.Path)+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	st, err := os.Stat(full)
	if err != nil || st.IsDir() {
		http.NotFound(w, r)
		return
	}
	name := full
	switch {
	case strings.HasSuffix(name, ".br"):
		w.Header().Set("Content-Encoding", "br")
		name = strings.TrimSuffix(name, ".br")
	case strings.HasSuffix(name, ".gz"):
		w.Header().Set("Content-Encoding", "gzip")
		name = strings.TrimSuffix(name, ".gz")
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".wasm":
		w.Header().Set("Content-Type", "application/wasm")
	case ".js":
		w.Header().Set("Content-Type", "application/javascript")
	case ".data", ".unityweb", ".symbols.json":
		w.Header().Set("Content-Type", "application/octet-stream")
	default:
		if t := mime.TypeByExtension(filepath.Ext(name)); t != "" {
			w.Header().Set("Content-Type", t)
		}
	}
	w.Header().Set("Cache-Control", "no-cache")
	f, err := os.Open(full)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	http.ServeContent(w, r, "", st.ModTime(), f)
}
