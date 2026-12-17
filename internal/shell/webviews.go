package shell

import (
	"encoding/json/v2"
	"errors"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A task view is immutable plain text. Only the owner can save it or turn
// it into an editable app. A second save always has a separate identity.
type webView struct {
	ID    string        `json:"id"`
	Title string        `json:"title"`
	Items []webViewItem `json:"items"`
}

type webViewItem struct {
	Name   string `json:"name"`
	Detail string `json:"detail"`
}

// The preview, save and conversion paths accept content alone, never an ID.
func (v *webView) readContent(b []byte) bool {
	var input struct {
		Title string        `json:"title"`
		Items []webViewItem `json:"items"`
	}
	if json.Unmarshal(b, &input, json.RejectUnknownMembers(true)) != nil {
		return false
	}
	*v = webView{Title: input.Title, Items: input.Items}
	return v.valid()
}

// Match the page's private assignments and protocol-relative user info
// even when they occur in prose rather than a JSON object or URL.
var webViewPrivate = regexp.MustCompile(`(?i)(?:authorization|password|passwd|secret|token|api[_-]?key|private[_-]?key|cookie|credential)['"]?\s*[:=]\s*\S|//[^\s/@?#]+@`)

func (v webView) valid() bool {
	text := func(s string, maxRunes int) bool {
		if strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > maxRunes {
			return false
		}
		for _, r := range s {
			if unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u200b' || r == '\u2028' || r == '\u2029' {
				return false
			}
		}
		return !webViewPrivate.MatchString(s) && reviewableAction(s)
	}
	if !text(v.Title, 80) || len(v.Items) == 0 || len(v.Items) > 64 {
		return false
	}
	for _, item := range v.Items {
		if !text(item.Name, 100) || !text(item.Detail, 600) {
			return false
		}
	}
	return true
}

const maxWebViewStore = 4 << 20

var webViewID = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *shell) webViewsFile() string { return filepath.Join(s.data, "webviews.json") }

// vmu serializes saves and deletion with fresh reads for paired guests.
func (s *shell) webViewsLocked() ([]webView, error) {
	b, err := readStored(s.webViewsFile(), maxWebViewStore)
	if errors.Is(err, os.ErrNotExist) {
		return []webView{}, nil
	}
	var views []webView
	if err != nil || json.Unmarshal(b, &views, json.RejectUnknownMembers(true)) != nil || views == nil {
		return nil, errors.New("cannot read saved task views")
	}
	seen := make(map[string]bool)
	for _, v := range views {
		if !webViewID.MatchString(v.ID) || seen[v.ID] || !v.valid() {
			return nil, errors.New("invalid saved task view")
		}
		seen[v.ID] = true
	}
	return views, nil
}

func (s *shell) savedWebViews() ([]webView, error) {
	s.vmu.Lock()
	defer s.vmu.Unlock()
	return s.webViewsLocked()
}

func (s *shell) webViewByID(id string) (webView, error) {
	if !webViewID.MatchString(id) {
		return webView{}, errNotFound
	}
	views, err := s.savedWebViews()
	if err != nil {
		return webView{}, err
	}
	for _, v := range views {
		if v.ID == id {
			return v, nil
		}
	}
	return webView{}, errNotFound
}

func (s *shell) webViews(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Context().Value(deviceKey{}) != nil {
		http.NotFound(w, r)
		return
	}
	if r.Method == "GET" || r.Method == "HEAD" {
		views, err := s.savedWebViews()
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"views": views})
		return
	}
	var v webView
	if r.Method == "POST" {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil || !v.readContent(b) {
			writeJSON(w, 400, map[string]string{"error": "expected a title and 1 to 64 plain text items"})
			return
		}
		if r.URL.Path == "/shell/webviews/convert" {
			app, err := s.convertWebView(v)
			if err != nil {
				writeJSON(w, 500, map[string]string{"error": "cannot create the app"})
				return
			}
			writeJSON(w, 200, map[string]string{"id": app.ID})
			return
		}
	}
	lockedReply(w, &s.vmu, func() (int, any) {
		views, err := s.webViewsLocked()
		if err != nil {
			return 500, err
		}
		if r.Method == "POST" {
			v.ID = randID()
			views = append(views, v)
		} else {
			i := slices.IndexFunc(views, func(v webView) bool { return v.ID == r.PathValue("id") })
			if i < 0 {
				return 404, nil
			}
			views = slices.Delete(views, i, i+1)
		}
		b, err := json.Marshal(views)
		if len(b) > maxWebViewStore {
			return 413, errors.New("saved task views are full")
		}
		if err != nil || writeStored(s.webViewsFile(), b) != nil {
			return 500, errors.New("cannot save task views")
		}
		if r.Method == "DELETE" {
			return 204, nil
		}
		return 200, v
	})
}

const webViewStyle = `:root{color-scheme:light dark;font:16px/1.5 system-ui,sans-serif;color:light-dark(#202538,#f5f7fa);background:light-dark(#fff,#191c25)}
body{margin:clamp(16px,6vw,56px) auto;padding:0 clamp(16px,5vw,48px);max-width:46rem;overflow-wrap:anywhere}
h1{font-size:clamp(22px,4vw,34px);line-height:1.15;letter-spacing:-.035em;margin:0 0 1em}
details{border-top:1px solid light-dark(#d9dce5,#4a5060)}summary{font-weight:600;cursor:pointer;padding:15px 4px}
summary:focus-visible{outline:3px solid light-dark(#3a4fbb,#b8caff)}p{margin:0 4px 20px}`

func (s *shell) convertWebView(v webView) (AppInfo, error) {
	dir, err := os.MkdirTemp(s.data, ".webview-")
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	id := "task-" + randID()
	manifest, _ := json.Marshal(map[string]string{"id": id, "name": oneLine(v.Title, maxAppNameRunes), "version": "1.0.0"})
	var page strings.Builder
	title := html.EscapeString(v.Title)
	page.WriteString(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><link rel="stylesheet" href="style.css"><title>` + title + `</title><main><h1 dir="auto">` + title + `</h1>`)
	for _, item := range v.Items {
		page.WriteString(`<details open><summary dir="auto">` + html.EscapeString(item.Name) + `</summary><p dir="auto">` + html.EscapeString(item.Detail) + `</p></details>`)
	}
	page.WriteString("</main>")
	if err := editAppFiles(dir, []deployFile{
		{Path: "app.json", Text: string(manifest)}, {Path: "index.html", Text: page.String()}, {Path: "style.css", Text: webViewStyle},
	}, nil); err != nil {
		return AppInfo{}, err
	}
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	return s.applyInstall(dir, "a task view", installation{id: id, kind: "folder", newOnly: true, fromChat: true})
}
