package shell

// Making and changing apps, the person's alone: a new app, an app's revisions
// and what each changed, going back to one, a copy of an app, and its lock.
// The changes themselves are an agent's, in a turn of the app's maker (a
// turn's make), or an install.

import (
	"encoding/json"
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
		app, ok := s.changeable(w, r)
		if !ok {
			return
		}
		var body struct {
			Hash string `json:"hash"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		hash, err := restore(s.data, app.ID, body.Hash)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("%s went back to an earlier version", app.Name)})
		s.storage.changed(app.ID)
		s.reinstalled(app.ID) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		writeJSON(w, 200, map[string]any{"revision": hash})
	})))
	mux.HandleFunc("POST /shell/apps/{id}/copy", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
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
		s.reinstalled(got.ID) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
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
		if metaOf(s.data, app.ID).Maker {
			writeJSON(w, 409, map[string]any{"error": errMakerLocked.Error()})
			return
		}
		if err := setMeta(s.data, app.ID, func(m *appMeta) { m.Locked = *body.Locked }); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		keep := unseal
		if *body.Locked {
			keep = seal
		}
		if err := keep(s.data, app.ID); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"locked": *body.Locked})
	})))
}

// reinstalled adds what an app's graph declares now, as installing it does.
func (s *shell) reinstalled(id string) {
	app, ok := s.installed(id)
	if !ok {
		return
	}
	if err := s.placeApp(app); err != nil {
		s.note(activity{Kind: "turn", App: app.ID, Text: "Its graph couldn't be added: " + err.Error()})
	}
}
