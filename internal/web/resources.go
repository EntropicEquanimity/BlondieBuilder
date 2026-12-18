package web

import (
	"net/http"
	"time"

	"github.com/EntropicEquanimity/BlondieBuilder/internal/pipeline"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/store"
	"github.com/EntropicEquanimity/BlondieBuilder/internal/usage"
)

// The Resources page answers "what is using my PC?": the PC's memory and CPU, BlondieBuilder's own share, every
// process each running job holds, and the stages of the past week that needed the most.

// liveJob is a running job for the Resources page.
type liveJob struct {
	pipeline.LiveJob
	ProjectName string
}

type resourcesView struct {
	System usage.SystemInfo
	Used   int64 // memory in use on the PC
	Jobs   []liveJob
	Heavy  []store.HeavyStage
	Names  map[int64]string
}

func (s *Server) resourcesData(withHistory bool) resourcesView {
	names := s.projectNames()
	v := resourcesView{System: usage.Latest(), Names: names}
	v.Used = v.System.TotalMemory - v.System.FreeMemory
	for _, j := range s.Exec.Live() {
		v.Jobs = append(v.Jobs, liveJob{LiveJob: j, ProjectName: names[j.ProjectID]})
	}
	if withHistory {
		v.Heavy, _ = s.Store.HeavyStages(time.Now().AddDate(0, 0, -7), 15)
	}
	return v
}

func (s *Server) resourcesPage(w http.ResponseWriter, r *http.Request) {
	s.render(w, r, "resources", "Resources", "resources", s.resourcesData(true))
}

func (s *Server) resourcesPartial(w http.ResponseWriter, r *http.Request) {
	s.partial(w, r, "resources", "live", map[string]any{"D": s.resourcesData(false)})
}
