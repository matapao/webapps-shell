package shell

import (
	"encoding/json"
	"errors"
	"html"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
)

const taskViewJSON = `{"title":"Packing","items":[{"name":"Book","detail":"Take two"}]}`

func TestWebViewPreviewReplay(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ts, tr := &turns{}, progressTurn(t)
		tr.ID, tr.spec.Folder, tr.calls = "turn", "chat", make(map[string]chan funcAnswer)
		for _, detail := range []string{"Bearer PRIVATE", `{"cookie":"PRIVATE"}`, "cookie=PRIVATE", "//PRIVATE@host", "\u202efake", strings.Repeat("x", 601)} {
			args := map[string]any{"title": "Trip", "items": []webViewItem{{Name: "Bag", Detail: detail}}}
			res := ts.function(t.Context(), tr, "show_webview", args, "")
			if !res.IsError || strings.Contains(textOf(res), "PRIVATE") || len(tr.events) != 0 || tr.nCalls != 0 {
				t.Fatal("invalid preview entered the page or turn replay")
			}
		}
		var args map[string]any
		if err := json.Unmarshal([]byte(taskViewJSON), &args); err != nil {
			t.Fatal(err)
		}
		done := make(chan bool, 1)
		go func() { done <- ts.function(t.Context(), tr, "show_webview", args, "").IsError }()
		synctest.Wait()
		if len(tr.events) != 1 || tr.events[0].Name != "call" || tr.calls["turn-c1"] == nil {
			t.Fatal("valid preview never reached the page")
		}
		tr.calls["turn-c1"] <- funcAnswer{Result: "Displayed"}
		if <-done {
			t.Fatal("page could not answer the preview")
		}
	})
}

func TestWebViews(t *testing.T) {
	e := newShell(t)
	views := func() []webView {
		t.Helper()
		r, b := e.do("GET", "/shell/webviews", "", nil)
		var list struct{ Views []webView }
		if r.StatusCode != 200 || r.Header.Get("Cache-Control") != "no-store" || json.Unmarshal([]byte(b), &list) != nil || list.Views == nil {
			t.Fatal("cannot read private task views")
		}
		return list.Views
	}
	if len(views()) != 0 {
		t.Fatal("unexpected saved task")
	}
	if r, _ := e.do("POST", "/shell/webviews", taskViewJSON, map[string]string{"Authorization": ""}); r.StatusCode != 401 {
		t.Fatal("saved a task without an owner token")
	}
	var saved webView
	r, body := e.do("POST", "/shell/webviews", taskViewJSON, nil)
	if r.StatusCode != 200 || json.Unmarshal([]byte(body), &saved) != nil || !webViewID.MatchString(saved.ID) {
		t.Fatal("missing saved view")
	}
	again := strings.Replace(taskViewJSON, "two", "three", 1)
	if r, _ := e.do("POST", "/shell/webviews", again, nil); r.StatusCode != 200 {
		t.Fatal(r.StatusCode)
	}
	list := views()
	if len(list) != 2 || list[0].ID != saved.ID || list[1].ID == saved.ID || list[1].Items[0].Detail != "Take three" {
		t.Fatal("same title overwrote a view")
	}
	restarted := &shell{data: e.data}
	got, err := restarted.webViewByID(saved.ID)
	if err != nil || got.Title != "Packing" || got.Items[0].Detail != "Take two" {
		t.Fatal("original did not survive restart")
	}
	path := "/shell/webviews/" + saved.ID
	for method, route := range map[string]string{"GET": "/shell/webviews", "POST": "/shell/webviews", "DELETE": path} {
		if r, _ := e.do(method, route, taskViewJSON, e.as("demo", nil)); r.StatusCode != 404 {
			t.Fatalf("app reached %s: %d", route, r.StatusCode)
		}
	}
	if r, _ := e.do("POST", "/shell/webviews/convert", taskViewJSON, e.as("demo", nil)); r.StatusCode != 404 {
		t.Fatal("app created another app")
	}
	if r, _ := e.do("DELETE", path, "", nil); r.StatusCode != 204 {
		t.Fatal(r.StatusCode)
	}
	if _, err = e.s.webViewByID(saved.ID); !errors.Is(err, errNotFound) || len(views()) != 1 {
		t.Fatal("deleted view still accessible or wrong view deleted")
	}
	if r, _ := e.do("DELETE", path, "", nil); r.StatusCode != 404 {
		t.Fatal("removed the same view twice")
	}
}

func TestWebViewInput(t *testing.T) {
	e := newShell(t)
	for _, bad := range []string{
		`{"id":"","title":"x","items":[{"name":"x","detail":"x"}]}`,
		`{"title":"x","items":[{"name":"a","detail":"b","url":"other"}]}`,
		`{"title":"x","items":[{"name":"a","name":"x","detail":"b"}]}`,
		`{"title":"x","items":[]}`, `{"title":"x","items":[null]}`,
		`{"title":"x","items":[{"name":"x"}]}`, `{"title":"x","items":[{"Name":"x","detail":"y"}]}`,
		taskViewJSON + `{}`, taskViewJSON + strings.Repeat(" ", 1<<20),
		strings.Replace(taskViewJSON, "Packing", strings.Repeat("a", 81), 1),
		strings.Replace(taskViewJSON, "Book", strings.Repeat("b", 101), 1),
		strings.Replace(taskViewJSON, "Take two", strings.Repeat("c", 601), 1),
		strings.Replace(taskViewJSON, "Packing", `\u202efake`, 1),
		strings.Replace(taskViewJSON, "Book", `first\nsecond`, 1),
		strings.Replace(taskViewJSON, "Take two", `\u2066reverse`, 1),
		strings.Replace(taskViewJSON, "Take two", "Bearer dummy", 1),
		strings.Replace(taskViewJSON, "Take two", `{\"cookie\":\"dummy\"}`, 1),
		strings.Replace(taskViewJSON, "Packing", " ", 1),
	} {
		for _, route := range []string{"/shell/webviews", "/shell/webviews/convert"} {
			if r, _ := e.do("POST", route, bad, nil); r.StatusCode != 400 {
				t.Errorf("%s accepted malformed input of length %d", route, len(bad))
			}
		}
	}
	if len(e.s.Apps()) != 1 || e.exists("webviews.json") {
		t.Fatal("malformed requests changed the profile")
	}
	item := webViewItem{Name: strings.Repeat("ø", 100), Detail: strings.Repeat("🐳", 600)}
	items := make([]webViewItem, 65)
	for i := range items {
		items[i] = item
	}
	for count, want := range map[int]int{65: 400, 64: 200} {
		raw, _ := json.Marshal(map[string]any{"title": strings.Repeat("æ", 80), "items": items[:count]})
		if r, _ := e.do("POST", "/shell/webviews", string(raw), nil); r.StatusCode != want {
			t.Fatalf("%d items returned %d", count, r.StatusCode)
		}
	}
}

func TestWebViewConversion(t *testing.T) {
	e := newShell(t)
	title := `</title><script>alert(1)</script>` + strings.Repeat("æ", 40)
	item := webViewItem{Name: `</summary><img onerror="run()">`, Detail: `<a href="data:text/html,test">test & 'more'</a>`}
	raw, _ := json.Marshal(map[string]any{"title": title, "items": []webViewItem{item}})
	before := head(e.data, "demo")
	seen := map[string]bool{}
	for range 2 {
		r, b := e.do("POST", "/shell/webviews/convert", string(raw), nil)
		var reply struct{ ID string }
		if r.StatusCode != 200 || json.Unmarshal([]byte(b), &reply) != nil || seen[reply.ID] {
			t.Fatalf("expected a fresh app, status %d", r.StatusCode)
		}
		seen[reply.ID] = true
		app, ok := e.s.installed(reply.ID)
		if !ok || app.Name != oneLine(title, 60) || hasReach(app) || app.LocalTools || app.Editable != nil ||
			metaOf(e.data, app.ID).Locked || head(e.data, app.ID) == "" {
			t.Fatal("expected an editable offline app with its own history")
		}
		headers := e.as(app.ID, nil)
		res, page := e.do("GET", app.URL, "", headers)
		if res.StatusCode != 200 || strings.Contains(page, "<script") || strings.Contains(page, "<img") || strings.Contains(page, "<a ") {
			t.Fatal("unsafe app page")
		}
		for _, value := range []string{title, item.Name, item.Detail} {
			if !strings.Contains(page, html.EscapeString(value)) {
				t.Fatal("lost or unescaped text")
			}
		}
		if r, css := e.do("GET", app.URL+"style.css", "", headers); r.StatusCode != 200 || css != webViewStyle {
			t.Fatal("missing static stylesheet")
		}
	}
	if head(e.data, "demo") != before || e.exists("webviews.json") {
		t.Fatal("converting temporary content edited an app or saved a view")
	}
}

func TestConcurrentWebViews(t *testing.T) {
	e := newShell(t)
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			path := "/shell/webviews"
			if i < 3 {
				path += "/convert"
			}
			req := httptest.NewRequestWithContext(t.Context(), "POST", e.base+path, strings.NewReader(taskViewJSON))
			req.RemoteAddr = "127.0.0.1:12345"
			req.Header.Set("Authorization", "Bearer "+e.token)
			w := httptest.NewRecorder()
			e.h.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Errorf("concurrent POST %s: %d", path, w.Code)
			}
		})
	}
	wg.Wait()
	list, err := e.s.savedWebViews()
	if err != nil || len(list) != 9 || len(e.s.Apps()) != 4 {
		t.Fatal("concurrent saves lost a view or an app")
	}
	broken := []byte(`[{"id":"invalid"}]`)
	if err := writeStored(e.s.webViewsFile(), broken); err != nil {
		t.Fatal(err)
	}
	if r, _ := e.do("POST", "/shell/webviews", taskViewJSON, nil); r.StatusCode != 500 {
		t.Fatal("overwrote invalid saved data")
	}
	if b, err := os.ReadFile(e.s.webViewsFile()); err != nil || string(b) != string(broken) {
		t.Fatal("damaged the original file")
	}
}
