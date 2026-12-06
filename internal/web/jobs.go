package web

import (
	"errors"
	"net/http"
	"strconv"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

// MaintenanceJob is the job kind that cleans up the panel database.
const MaintenanceJob = "panel-maintenance"

type jobView struct {
	jobs.Job
	State, Class, Started string
	Ahead                 int
}

// Live reports whether the page has to poll for changes.
func (v jobView) Live() bool { return v.Status == jobs.Queued || v.Status == jobs.Running }

func view(j jobs.Job) jobView {
	v := jobView{Job: j, Started: j.Created.Format("02.01.2006, 15:04")}
	switch j.Status {
	case jobs.Queued:
		v.State, v.Class = "Wartet", "queued"
	case jobs.Running:
		v.State, v.Class = "Läuft", "running"
	case jobs.Done:
		v.State, v.Class = "Fertig", "done"
	default:
		v.State, v.Class = "Fehlgeschlagen", "bad"
	}
	return v
}

func (s *Server) recent(w http.ResponseWriter, r *http.Request, limit int, name, title string) {
	list, err := s.jobs.List(r.Context(), limit)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	p := page{Title: title}
	for _, j := range list {
		p.Jobs = append(p.Jobs, view(j))
	}
	if name == "dashboard" {
		if p.Sites, err = s.sites.List(r.Context()); err != nil {
			s.fail(w, r, err)
			return
		}
		if p.Overview, err = s.sites.Overview(r.Context(), p.Sites); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, name, p)
}

func (s *Server) dashboard(w http.ResponseWriter, r *http.Request) {
	s.recent(w, r, 5, "dashboard", "Übersicht")
}

func (s *Server) jobList(w http.ResponseWriter, r *http.Request) {
	s.recent(w, r, 100, "jobs", "Aufgaben")
}

// job loads the job named in the path and writes the error response itself.
func (s *Server) job(w http.ResponseWriter, r *http.Request) (jobs.Job, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var j jobs.Job
	if err == nil {
		j, err = s.jobs.Get(r.Context(), id)
	} else {
		err = jobs.ErrNotFound
	}
	switch {
	case errors.Is(err, jobs.ErrNotFound):
		s.render(w, r, http.StatusNotFound, "error", page{Title: "Seite nicht gefunden"})
	case err != nil:
		s.fail(w, r, err)
	default:
		return j, true
	}
	return jobs.Job{}, false
}

func (s *Server) jobDetail(w http.ResponseWriter, r *http.Request) {
	j, ok := s.job(w, r)
	if !ok {
		return
	}
	v := view(j)
	if j.Status == jobs.Queued {
		var err error
		if v.Ahead, err = s.jobs.Ahead(r.Context(), j.ID); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	s.render(w, r, http.StatusOK, "job", page{Title: "Aufgabe #" + strconv.FormatInt(j.ID, 10), Job: &v,
		HasPassword: s.sites.HasPassword(j.ID)})
}

func (s *Server) jobLog(w http.ResponseWriter, r *http.Request) {
	j, ok := s.job(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Job-Status", j.Status)
	_, _ = w.Write([]byte(j.Log))
}

func (s *Server) startMaintenance(w http.ResponseWriter, r *http.Request) {
	pending, err := s.jobs.Pending(r.Context(), MaintenanceJob)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if pending {
		http.Redirect(w, r, "/jobs", http.StatusSeeOther)
		return
	}
	id, err := s.jobs.Enqueue(r.Context(), MaintenanceJob, nil)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, "/jobs/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}
