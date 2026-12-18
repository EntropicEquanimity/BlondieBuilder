package web

import (
	"log"
	"net/http"
	"time"
)

// Control is how the dashboard stops or restarts the service.
type Control struct {
	Stop    func()
	Restart func() error
}

func (s *Server) serverStop(w http.ResponseWriter, r *http.Request)    { s.serverAction(w, r, false) }
func (s *Server) serverRestart(w http.ResponseWriter, r *http.Request) { s.serverAction(w, r, true) }

// serverAction answers with a page that explains what happens next, then stops or restarts once the page is sent.
// Running jobs are cancelled and their engine processes killed.
func (s *Server) serverAction(w http.ResponseWriter, r *http.Request, restart bool) {
	if !isLoopback(r) {
		http.Error(w, "BlondieBuilder can only be stopped or restarted from the PC it runs on", http.StatusForbidden)
		return
	}
	if s.Control == nil {
		http.Error(w, "not available in this mode", http.StatusNotImplemented)
		return
	}
	what := "stop"
	if restart {
		what = "restart"
	}
	s.Store.Audit(actor(r), what+" BlondieBuilder", 0, "")
	s.render(w, r, "server", "BlondieBuilder", "", map[string]any{"Restart": restart})
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	go func() {
		time.Sleep(400 * time.Millisecond) // let the page reach the browser
		if restart {
			if err := s.Control.Restart(); err != nil {
				log.Printf("restart: %v", err)
			}
			return
		}
		s.Control.Stop()
	}()
}
