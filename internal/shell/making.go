package shell

// Making and changing apps, the person's alone: a new app, an app's revisions
// and what each changed, going back to one, a copy of an app, and its lock.
// The changes themselves are an agent's, in a turn of the app's maker (a
// turn's make), or an install.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
)

// personOnly is h for the person alone: an app's page is told there is no such thing.
func personOnly(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if callerOf(r) != "" {
			writeJSON(w, 404, map[string]any{"error": "no such thing"})
			return
		}
		h(w, r)
	}
}

// changeable is the installed app the path names when it may be changed: not locked.
func (s *shell) changeable(w http.ResponseWriter, r *http.Request) (AppInfo, bool) {
	app, ok := s.installed(r.PathValue("id"))
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "no such app"})
		return app, false
	}
	if metaOf(s.data, app.ID).Locked {
		writeJSON(w, 409, map[string]any{"error": errLocked.Error()})
		return app, false
	}
	return app, true
}

func (s *shell) makingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /shell/apps/new", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		app, err := newApp(s.data, body.Name)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.note(activity{Kind: "app", App: app.ID, Text: "Made " + app.Name})
		writeJSON(w, 200, app)
	})))
	mux.HandleFunc("GET /shell/apps/{id}/revisions", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n <= 0 || n > 500 {
			n = 100
		}
		list, err := revisions(s.data, app.ID, n)
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"revisions": list})
	})))
	mux.HandleFunc("GET /shell/apps/{id}/revisions/{hash}", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		files, err := changes(s.data, app.ID, r.PathValue("hash"))
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"files": files})
	})))
	mux.HandleFunc("POST /shell/apps/{id}/restore", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		if !s.editableNow(w, r.PathValue("id")) {
			return
		}
		defer s.turns.mu.Unlock()
		app, ok := s.changeable(w, r)
		if !ok {
			return
		}
		var body struct {
			Hash string `json:"hash"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		hash, err := restoreChecked(s.data, app.ID, body.Hash, s.validateAppGraph)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("%s went back to an earlier version", app.Name)})
		s.storage.changed(app.ID)
		if err := s.reloadApp(app.ID); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"revision": hash})
	})))
	mux.HandleFunc("POST /shell/apps/{id}/copy", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		if !s.editableNow(w, r.PathValue("id")) {
			return
		}
		defer s.turns.mu.Unlock()
		app, ok := s.changeable(w, r)
		if !ok {
			return
		}
		var body struct {
			Name string `json:"name"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		got, err := copyApp(s.data, app.ID, body.Name)
		if err == nil {
			err = setMeta(s.data, got.ID, func(m *appMeta) { m.CopyOf = app.ID })
		}
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.note(activity{Kind: "app", App: got.ID, Text: fmt.Sprintf("%s: a copy of %s", got.Name, app.Name)})
		if err := s.reloadApp(got.ID); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, got)
	})))
	mux.HandleFunc("PUT /shell/apps/{id}/lock", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		var body struct {
			Locked *bool `json:"locked"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil || body.Locked == nil {
			writeJSON(w, 400, map[string]any{"error": `the body is {"locked": true | false}`})
			return
		}
		if !s.editableNow(w, app.ID) {
			return
		}
		defer s.turns.mu.Unlock()
		revMu.Lock()
		defer revMu.Unlock()
		if metaOf(s.data, app.ID).Maker {
			writeJSON(w, 409, map[string]any{"error": errMakerLocked.Error()})
			return
		}
		if *body.Locked && !metaOf(s.data, app.ID).Locked {
			if err := seal(s.data, app.ID); err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
		}
		if err := setMeta(s.data, app.ID, func(m *appMeta) { m.Locked = *body.Locked }); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		if !*body.Locked {
			if err := unseal(s.data, app.ID); err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
		}
		writeJSON(w, 200, map[string]any{"locked": *body.Locked})
	})))
}

// reloadApp is only for changes already on disk. An invalid live manifest
// invalidates the old tools too. Preflight uses validateAppGraph instead.
func (s *shell) reloadApp(id string) error {
	app, ok := s.verifiedApp(id)
	err := errors.New("the app is missing, invalid or changed while locked")
	if ok {
		err = s.placeApp(app)
	}
	if err == nil {
		return nil
	}
	err = errors.Join(err, s.g.Replace("app:"+id, nil, nil))
	s.note(activity{Kind: "turn", App: id, Text: "Its graph couldn't be added: " + err.Error()})
	return err
}

// Other live reloads also report any failure in the activity list.
func (s *shell) reinstalled(id string) { _ = s.reloadApp(id) }

// The caller holds admission until the change is finished.
func (s *shell) editableNow(w http.ResponseWriter, id string) bool {
	s.turns.mu.Lock()
	if s.turns.busyLocked("shell", "make:"+id) {
		s.turns.mu.Unlock()
		writeJSON(w, 409, map[string]any{"error": errBusy.Error()})
		return false
	}
	return true
}
