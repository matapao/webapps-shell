package shell

// Making and changing apps, the person's alone: a new app, an app's revisions
// and what each changed, going back to one, a copy of an app, and its lock.
// Creator can change files directly or through a turn. Both publish through deploy.

import (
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

// Check the grant and installation at admission, with replacement excluded.
// Clients without an editor header ask for the current installation.
func (s *shell) checkEditor(r *http.Request, id string) (int, string) {
	if d, _ := r.Context().Value(deviceKey{}).(*Device); d != nil && (!d.Edit || s.remote == nil || !s.remote.attach(r, d, id)) {
		return 404, "404 page not found"
	}
	if v := r.Header.Values("X-WebApps-Installation"); len(v) > 0 && (len(v) != 1 || v[0] != metaOf(s.data, id).Installation) {
		return 409, "the app was replaced, reload it"
	}
	return 0, ""
}

// The body may have arrived slowly. Check after reading it.
func (s *shell) edit(w http.ResponseWriter, r *http.Request, id string, change func() (int, any)) {
	lockedReply(w, &s.turns.mu, func() (int, any) {
		if code, reason := s.checkEditor(r, id); code != 0 {
			return code, reason
		}
		if s.turns.makingLocked(id) {
			return 409, errBusy
		}
		return change()
	})
}

func (s *shell) appHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.installed(id); !ok {
		writeJSON(w, 404, map[string]any{"error": "no such app"})
		return
	}
	lockedReply(w, s.appAccess(id).RLocker(), func() (int, any) {
		if code, reason := s.checkEditor(r, id); code != 0 {
			return code, reason
		}
		if hash := r.PathValue("hash"); hash != "" {
			files, err := changes(s.data, id, hash)
			if err != nil {
				return 404, err
			}
			return 200, map[string]any{"files": files}
		}
		n, _ := strconv.Atoi(r.URL.Query().Get("n"))
		if n <= 0 || n > 500 {
			n = 100
		}
		list, err := revisions(s.data, id, n)
		if err != nil {
			return 500, err
		}
		return 200, map[string]any{"revisions": list}
	})
}

func (s *shell) editUnlockedApp(w http.ResponseWriter, r *http.Request, change func(AppInfo) (int, any)) {
	id := r.PathValue("id")
	s.edit(w, r, id, func() (int, any) {
		app, ok := s.installed(id)
		if !ok {
			return 404, errors.New("no such app")
		}
		if metaOf(s.data, id).Locked {
			return 409, errLocked
		}
		return change(app)
	})
}

func (s *shell) makingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("DELETE /shell/apps/{id}", s.personal(s.deleteInstalled))
	mux.HandleFunc("POST /shell/apps/new", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		// Serialize choosing a free id with offer checks and publication.
		lockedReply(w, &s.turns.mu, func() (int, any) {
			app, err := newApp(s.data, body.Name)
			if err != nil {
				return 400, err
			}
			s.note(activity{Kind: "app", App: app.ID, Text: "Made " + app.Name})
			return 200, app
		})
	})))
	source := s.personal(s.sourceFiles)
	mux.HandleFunc("GET /shell/apps/{id}/source", source)
	mux.HandleFunc("POST /shell/apps/{id}/source", source)
	history := s.guard(personOnly(s.appHistory))
	mux.HandleFunc("GET /shell/apps/{id}/revisions", history)
	mux.HandleFunc("GET /shell/apps/{id}/revisions/{hash}", history)
	mux.HandleFunc("POST /shell/apps/{id}/restore", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Hash string `json:"hash"`
		}
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		s.editUnlockedApp(w, r, func(app AppInfo) (int, any) {
			hash, err := restoreRevision(s.data, app.ID, body.Hash, s, s.validateAppGraph)
			if err != nil {
				return 400, err
			}
			s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("%s went back to an earlier version", app.Name)})
			s.storage.changed(app.ID)
			return 200, map[string]any{"revision": hash}
		})
	})))
	mux.HandleFunc("POST /shell/apps/{id}/copy", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Name string `json:"name"`
		}
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		s.editUnlockedApp(w, r, func(app AppInfo) (int, any) {
			device, _ := r.Context().Value(deviceKey{}).(*Device)
			got, err := s.copyApp(app.ID, body.Name, device)
			if errors.Is(err, errCopyGrant) {
				return 500, err
			}
			if err != nil {
				return 400, err
			}
			s.note(activity{Kind: "app", App: got.ID, Text: fmt.Sprintf("%s: a copy of %s", got.Name, app.Name)})
			return 200, got
		})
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
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		if body.Locked == nil {
			writeJSON(w, 400, map[string]any{"error": `the body is {"locked": true | false}`})
			return
		}
		s.edit(w, r, app.ID, func() (int, any) {
			revMu.Lock()
			defer revMu.Unlock()
			m := metaOf(s.data, app.ID)
			if m.Maker {
				return 409, errMakerLocked
			}
			if *body.Locked && !m.Locked {
				if err := seal(s.data, app.ID); err != nil {
					return 500, err
				}
			}
			if err := setMeta(s.data, app.ID, func(m *appMeta) { m.Locked = *body.Locked }); err != nil {
				return 500, err
			}
			if !*body.Locked {
				if err := unseal(s.data, app.ID); err != nil {
					return 500, err
				}
			}
			return 200, map[string]any{"locked": *body.Locked}
		})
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
	s.retirePageChannels(AppInfo{ID: id})
	err = errors.Join(err, s.g.Replace("app:"+id, nil, nil))
	s.note(activity{Kind: "turn", App: id, Text: "Its graph couldn't be added: " + err.Error()})
	return err
}
