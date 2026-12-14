package shell

// Saved views: arrangements of apps the person keeps on their home by a name
// (one app, or several side by side), each as the page's address says it. The
// person saves one from the home, or asks the assistant to. Each device keeps
// its own (seat.go), of the apps it reaches, as its screen suits: none of
// this computer's, and this computer none of a device's. views.json.

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// savedView is one arrangement, kept by its name.
type savedView struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	View string `json:"view"` // the page's address fragment for it, without its #
	// Device: the device whose it is; "" for this computer's.
	Device string `json:"device,omitempty"`
}

// viewHash is the fragment of one app, or of apps side by side: the page
// reads the rest of it (layout.ts).
var viewHash = regexp.MustCompile(`^(app|split)=[A-Za-z0-9=&,.:%_-]{1,1000}$`)

func (s *shell) viewsFile() string { return filepath.Join(s.data, "views.json") }

// views are the saved views, in the order saved. vmu is held.
func (s *shell) viewsLocked() ([]savedView, error) {
	b, err := os.ReadFile(s.viewsFile())
	if errors.Is(err, os.ErrNotExist) {
		return []savedView{}, nil
	}
	if err != nil {
		return nil, err
	}
	var vs []savedView
	if err := json.Unmarshal(b, &vs); err != nil {
		return nil, err
	}
	if vs == nil {
		vs = []savedView{}
	}
	return vs, nil
}

// viewApps are the apps a saved view shows, as its fragment names them, and
// whether it shows one being made (a maker's pane).
func viewApps(view string) (apps []string, making bool) {
	q, err := url.ParseQuery(view)
	if err != nil {
		return nil, false
	}
	keys := []string{q.Get("app")}
	if q.Has("split") {
		keys = strings.Split(q.Get("p"), ",")
	}
	for _, k := range keys {
		if id, ok := strings.CutPrefix(k, makePane); ok {
			k, making = id, true
		}
		if k != "" {
			apps = append(apps, k)
		}
	}
	return apps, making
}

// makePane is how a view names an app being made (layout.ts makeKey).
const makePane = ":make="

func (s *shell) viewRoutes(mux *http.ServeMux) {
	all := func(string) bool { return true }
	mux.HandleFunc("GET /shell/views", s.personal(func(w http.ResponseWriter, r *http.Request) { s.listViews(w, "", all) }))
	mux.HandleFunc("POST /shell/views", s.personal(func(w http.ResponseWriter, r *http.Request) { s.saveView(w, r, "", all) }))
	mux.HandleFunc("DELETE /shell/views/{id}", s.personal(func(w http.ResponseWriter, r *http.Request) {
		s.removeView(w, r.PathValue("id"), "")
	}))
}

// listViews answers device's saved views ("" this computer's) that it may
// still show (may).
func (s *shell) listViews(w http.ResponseWriter, device string, may func(view string) bool) {
	s.vmu.Lock()
	vs, err := s.viewsLocked()
	s.vmu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	shown := []savedView{}
	for _, v := range vs {
		if v.Device == device && may(v.View) {
			shown = append(shown, v)
		}
	}
	writeJSON(w, 200, map[string]any{"views": shown})
}

// saveView keeps the view the request gives as device's ("" this
// computer's), when it may (may): in place of one of its own by the same
// name, else after the others.
func (s *shell) saveView(w http.ResponseWriter, r *http.Request, device string, may func(view string) bool) {
	var body struct {
		Name string `json:"name"`
		View string `json:"view"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<12)).Decode(&body); err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	name := oneLine(body.Name, 60)
	if name == "" || !viewHash.MatchString(body.View) {
		writeJSON(w, 400, map[string]any{"error": "a view needs a name, and one app or apps side by side"})
		return
	}
	if !may(body.View) {
		writeJSON(w, 404, map[string]any{"error": "no such app"})
		return
	}
	v := savedView{ID: randID(), Name: name, View: body.View, Device: device}
	if err := s.keepView(&v); err != nil {
		if errors.Is(err, errNotFound) {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, v)
}

// Acquire vmu while the device still exists. Forgetting it will then
// remove this last save too. No connection writes run under either lock.
func (s *shell) keepView(v *savedView) error {
	if v.Device != "" {
		rm := s.remote
		rm.mu.Lock()
		d := rm.devices[v.Device]
		if d == nil || !d.Approved || gone(d) || !seesView(d, v.View) {
			rm.mu.Unlock()
			return errNotFound
		}
		s.vmu.Lock()
		rm.mu.Unlock()
	} else {
		s.vmu.Lock()
	}
	defer s.vmu.Unlock()
	vs, err := s.viewsLocked()
	if err != nil {
		return err
	}
	found := false
	for i := range vs {
		if vs[i].Device == v.Device && strings.EqualFold(vs[i].Name, v.Name) {
			v.ID = vs[i].ID
			vs[i], found = *v, true
		}
	}
	if !found {
		vs = append(vs, *v)
	}
	b, _ := json.Marshal(vs)
	return writeAtomic(s.viewsFile(), b)
}

// removeView removes device's view id ("" this computer's).
func (s *shell) removeView(w http.ResponseWriter, id, device string) {
	if id == "" {
		writeJSON(w, 404, map[string]any{"error": "no such view"})
		return
	}
	err := s.deleteViews(device, id)
	switch {
	case errors.Is(err, errNotFound):
		writeJSON(w, 404, map[string]any{"error": "no such view"})
	case err != nil:
		writeJSON(w, 500, map[string]any{"error": err.Error()})
	default:
		w.WriteHeader(204)
	}
}

// A forgotten device leaves no views. Repeated cleanup is harmless.
func (s *shell) dropViews(device string) error {
	if device == "" {
		return errNotFound
	}
	return s.deleteViews(device, "")
}

func (s *shell) deleteViews(device, id string) error {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	vs, err := s.viewsLocked()
	if err != nil {
		return err
	}
	kept := slices.DeleteFunc(vs, func(v savedView) bool { return v.Device == device && (id == "" || v.ID == id) })
	if len(kept) == len(vs) {
		if id == "" {
			return nil
		}
		return errNotFound
	}
	b, _ := json.Marshal(kept)
	return writeAtomic(s.viewsFile(), b)
}
