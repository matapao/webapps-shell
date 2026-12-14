package shell

// Apps from elsewhere. However an app comes, it comes as a package: a .webapp
// file, the zip of its folder. The person picks or drops a file, or gives an
// address: a package's; a catalogue's (webapps.json, the apps a site offers,
// each with its package and the package's SHA-256); a webapps: link to either;
// or any page of a site that offers its catalogue at /.well-known/webapps.json.
// The shell unpacks it aside, as an offer, says what it is, where it came from
// and what it may reach, and installs it only at the person's word. It keeps
// where the app came from, to offer what comes after it there. A shell's
// public names are a catalogue of its public apps (public.go), so any site
// that serves WebApps offers its apps as webapps.sh does.

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DefaultCatalogue is the catalogue the shell shows first: webapps.sh's.
const DefaultCatalogue = "https://webapps.sh" + wellKnown

const (
	wellKnown  = "/.well-known/webapps.json"
	packagesAt = "/.well-known/webapps/" // <id>.webapp: a public app's package
)

// listing is one app a catalogue offers.
type listing struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Version     string `json:"version,omitempty"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
	Package     string `json:"package"`          // its .webapp: an address, or one relative to the catalogue's
	SHA256      string `json:"sha256,omitempty"` // the package's, in hex
	// What this shell has of it, as it shows the catalogue to the person: the
	// version installed (with installed), and whether it came from here, so a
	// newer one here is its update.
	Installed bool   `json:"installed,omitempty"`
	Have      string `json:"have,omitempty"`
	Here      bool   `json:"here,omitempty"`
}

// catalogue is the apps a site offers (webapps.json).
type catalogue struct {
	Name string    `json:"name,omitempty"`
	From string    `json:"from,omitempty"` // the address it was read at
	Apps []listing `json:"apps"`
}

// source is where an installed app came from: a package's address, or a
// catalogue's and the app's id in it.
type source struct {
	From string `json:"from"`
	ID   string `json:"id,omitempty"`
}

// offer is a package unpacked aside, waiting for the person's word.
type offer struct {
	ID      string   `json:"id"`
	App     AppInfo  `json:"app"`
	Icon    string   `json:"icon,omitempty"` // its icon, as a data: address
	Site    string   `json:"site,omitempty"` // the site it came from; none for a file
	Reaches []string `json:"reaches"`        // the addresses and services it may reach
	// Installed: the app this shell has with its id, which installing it replaces.
	Installed *installedApp `json:"installed,omitempty"`
	dir       string
	src       *source
}

// installedApp is the app an offer would replace.
type installedApp struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Locked  bool   `json:"locked,omitempty"`
	// Same: it came from where the offer did, so the offer is what comes after it.
	Same bool `json:"same,omitempty"`
}

// offers are the offers waiting, by id, as long as the shell runs.
type offers struct {
	mu sync.Mutex
	m  map[string]*offer
}

func (o *offers) put(of *offer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]*offer{}
	}
	o.m[of.ID] = of
}

func (o *offers) take(id string) *offer {
	o.mu.Lock()
	defer o.mu.Unlock()
	of := o.m[id]
	delete(o.m, id)
	return of
}

func (o *offers) get(id string) *offer {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.m[id]
}

// ----------------------------------------------------------- addresses ---

// address is what the person gave as an address, made whole: a webapps: link's
// address (and the app it names), and https:// before a bare name.
func address(from, id string) (string, string, error) {
	from = strings.TrimSpace(from)
	if strings.HasPrefix(strings.ToLower(from), "webapps:") {
		u, err := url.Parse(from)
		if err != nil {
			return "", "", errors.New("that link isn't one WebApps reads")
		}
		q := u.Query()
		from = q.Get("from")
		if id == "" {
			id = q.Get("id")
		}
	}
	if from == "" {
		return "", "", errors.New("give an address")
	}
	if !strings.Contains(from, "://") {
		from = "https://" + from
	}
	u, err := url.Parse(from)
	if err != nil || u.Host == "" {
		return "", "", fmt.Errorf("%q isn't an address", from)
	}
	if !reachable(u) {
		return "", "", errors.New("only https addresses (and http on this computer)")
	}
	u.Fragment = ""
	return u.String(), id, nil
}

// reachable says whether the shell fetches from u: https, or http on this computer.
func reachable(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		ip := net.ParseIP(h)
		return h == "localhost" || ip != nil && ip.IsLoopback()
	}
	return false
}

var fetcher = &http.Client{
	Timeout: 5 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("redirected too many times")
		}
		if !reachable(req.URL) {
			return errors.New("redirected to an address that isn't https")
		}
		return nil
	},
}

// fetch is what an address answers, as anyone asking it gets it: nothing of
// the person or this computer goes with the request.
func fetch(ctx context.Context, addr string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, addr, nil) //nolint:gosec // G704: an address the person gave, https (http on this computer alone)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "WebApps")
	req.Header.Set("Accept", "application/json, application/zip;q=0.9, */*;q=0.8")
	res, err := fetcher.Do(req) //nolint:gosec // G704: as above
	if err != nil {
		return nil, err
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %s", addr, res.Status)
	}
	return io.ReadAll(res.Body)
}

func isPackage(b []byte) bool { return bytes.HasPrefix(b, []byte("PK\x03\x04")) }

func siteOf(addr string) string {
	if u, err := url.Parse(addr); err == nil {
		return u.Host
	}
	return ""
}

// look reads what an address offers: a package, or a catalogue. With site,
// any other page offers its site's catalogue, at /.well-known/webapps.json.
func look(ctx context.Context, addr string, site bool) ([]byte, *catalogue, error) {
	b, err := fetch(ctx, addr)
	if err != nil {
		return nil, nil, err
	}
	if isPackage(b) {
		return b, nil, nil
	}
	if c, ok := readCatalogue(b, addr); ok {
		return nil, c, nil
	}
	u, _ := url.Parse(addr)
	if !site || u == nil || u.Path == wellKnown {
		return nil, nil, fmt.Errorf("%s offers no app: it is neither a package nor a catalogue", addr)
	}
	known := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: wellKnown}).String()
	if b, err := fetch(ctx, known); err == nil {
		if c, ok := readCatalogue(b, known); ok {
			return nil, c, nil
		}
	}
	return nil, nil, fmt.Errorf("%s offers no app: no package, and no catalogue at %s", addr, known)
}

// readCatalogue is b as a catalogue read at addr, its packages' and icons'
// addresses made whole; listings without an id or a package are left out.
func readCatalogue(b []byte, addr string) (*catalogue, bool) {
	var c catalogue
	if json.Unmarshal(b, &c) != nil || c.Apps == nil {
		return nil, false
	}
	base, err := url.Parse(addr)
	if err != nil {
		return nil, false
	}
	whole := func(ref string) string {
		u, err := url.Parse(ref)
		if err != nil {
			return ""
		}
		return base.ResolveReference(u).String()
	}
	apps := []listing{}
	for _, l := range c.Apps {
		l.Package = whole(l.Package)
		if !appID.MatchString(l.ID) || l.Package == "" {
			continue
		}
		if l.Icon != "" {
			l.Icon = whole(l.Icon)
		}
		if l.Name == "" {
			l.Name = l.ID
		}
		l.Installed, l.Have, l.Here = false, "", false
		apps = append(apps, l)
	}
	c.Apps, c.From = apps, addr
	return &c, true
}

// found is what an address led to: a package, from where, or a catalogue of
// several apps to choose from.
type found struct {
	pkg  []byte
	src  *source
	site string
	list *catalogue
}

// find follows what the person gave (an address, a webapps: link) to a
// package; or, when it is a catalogue of several apps and names none, to the
// catalogue.
func find(ctx context.Context, from, id string) (found, error) {
	addr, id, err := address(from, id)
	if err != nil {
		return found{}, err
	}
	pkg, c, err := look(ctx, addr, true)
	if err != nil {
		return found{}, err
	}
	if pkg != nil {
		return found{pkg: pkg, src: &source{From: addr}, site: siteOf(addr)}, nil
	}
	var pick *listing
	for i := range c.Apps {
		if c.Apps[i].ID == id || id == "" && len(c.Apps) == 1 {
			pick = &c.Apps[i]
		}
	}
	if pick == nil {
		if id != "" {
			return found{}, fmt.Errorf("the catalogue at %s has no app %q", c.From, id)
		}
		return found{list: c, site: siteOf(c.From)}, nil
	}
	pkg, _, err = look(ctx, pick.Package, false)
	if err == nil && pkg == nil {
		err = fmt.Errorf("%s isn't a package", pick.Package)
	}
	if err != nil {
		return found{}, err
	}
	if pick.SHA256 != "" {
		sum := sha256.Sum256(pkg)
		if !strings.EqualFold(hex.EncodeToString(sum[:]), pick.SHA256) {
			return found{}, fmt.Errorf("the package at %s isn't the one its catalogue lists (its SHA-256 differs)", pick.Package)
		}
	}
	return found{pkg: pkg, src: &source{From: c.From, ID: pick.ID}, site: siteOf(c.From)}, nil
}

// ------------------------------------------------------------ packages ---

// packDate is every file's date in a package, so the same folder is always the
// same package and its SHA-256 in a catalogue holds.
var packDate = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// pack writes an app's folder as a package: its files in name order, without
// those whose name begins with a dot.
func pack(w io.Writer, dir string) error {
	zw := zip.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == dir {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil // folders come with their files; links stay behind
		}
		rel, _ := filepath.Rel(dir, p)
		hdr := &zip.FileHeader{Name: filepath.ToSlash(rel), Method: zip.Deflate, Modified: packDate}
		hdr.SetMode(0o644)
		fw, err := zw.CreateHeader(hdr)
		if err != nil {
			return err
		}
		f, err := os.Open(p) //nolint:gosec // a file of an app's folder, which the walk found there
		if err != nil {
			return err
		}
		_, err = io.Copy(fw, f)
		_ = f.Close()
		return err
	})
	if err != nil {
		return err
	}
	return zw.Close()
}

// packageSum is the SHA-256 of an app's package, in hex.
func packageSum(dir string) (string, error) {
	h := sha256.New()
	if err := pack(h, dir); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// zipRoot is where a package's app.json is: at its root, or in the one folder
// at its root (a folder zipped as it is).
func zipRoot(zr *zip.Reader) (string, error) {
	top, one := "", true
	for _, f := range zr.File {
		if f.Name == "app.json" {
			return "", nil
		}
		first, _, _ := strings.Cut(f.Name, "/")
		if first == "__MACOSX" {
			continue
		}
		if top == "" {
			top = first
		} else if first != top {
			one = false
		}
	}
	if one && top != "" {
		for _, f := range zr.File {
			if f.Name == top+"/app.json" {
				return top + "/", nil
			}
		}
	}
	return "", errors.New("a package has its app.json at its root")
}

func openPackage(pkg []byte) (*zip.Reader, string, error) {
	zr, err := zip.NewReader(bytes.NewReader(pkg), int64(len(pkg)))
	if err != nil {
		return nil, "", fmt.Errorf("not a package (the zip of an app's folder): %w", err)
	}
	root, err := zipRoot(zr)
	return zr, root, err
}

// unpackApp puts a package's files in dir, which is empty, and reads its app.json.
// A file outside its folder fails it; links and files whose name begins with a
// dot stay behind.
func unpackApp(pkg []byte, dir string) (AppInfo, error) {
	zr, prefix, err := openPackage(pkg)
	if err != nil {
		return AppInfo{}, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = root.Close() }()
	for _, f := range zr.File {
		name, ok := strings.CutPrefix(f.Name, prefix)
		if !ok || name == "" || strings.HasPrefix(f.Name, "__MACOSX/") {
			continue
		}
		clean := strings.TrimSuffix(name, "/")
		if strings.Contains(name, `\`) || !fs.ValidPath(clean) {
			return AppInfo{}, fmt.Errorf("the package's %q is outside its folder", f.Name)
		}
		if dotted(clean) {
			continue
		}
		if f.FileInfo().IsDir() {
			if err := root.MkdirAll(clean, 0o755); err != nil {
				return AppInfo{}, err
			}
			continue
		}
		if !f.Mode().IsRegular() {
			continue
		}
		if d := path.Dir(clean); d != "." {
			if err := root.MkdirAll(d, 0o755); err != nil {
				return AppInfo{}, err
			}
		}
		if err := unzipFile(root, clean, f); err != nil {
			return AppInfo{}, err
		}
	}
	return readApp(dir)
}

func dotted(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if strings.HasPrefix(part, ".") {
			return true
		}
	}
	return false
}

func unzipFile(root *os.Root, name string, f *zip.File) error {
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, rc) //nolint:gosec // G110: a package is as large as it is; WebApps caps nothing
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	return err
}

// versionIn is the version a package's app.json says.
func versionIn(pkg []byte) (string, error) {
	zr, prefix, err := openPackage(pkg)
	if err != nil {
		return "", err
	}
	f, err := zr.Open(prefix + "app.json")
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	var m struct {
		Version string `json:"version"`
	}
	err = json.NewDecoder(f).Decode(&m)
	return m.Version, err
}

// ------------------------------------------------------------- offers ---

// stage unpacks what was found aside, as an offer.
func (s *shell) stage(f found) (*offer, error) {
	base := filepath.Join(s.data, "offers")
	if err := os.MkdirAll(base, 0o700); err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp(base, "offer-")
	if err != nil {
		return nil, err
	}
	app, err := unpackApp(f.pkg, dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	of := &offer{ID: rand.Text(), App: app, Site: f.site, Reaches: reaches(dir), dir: dir, src: f.src}
	of.Icon = iconData(dir, app)
	if have, ok := s.installed(app.ID); ok {
		m := metaOf(s.data, app.ID)
		of.Installed = &installedApp{Name: have.Name, Version: have.Version, Locked: replaceable(s.data, app.ID, f.src) != nil,
			Same: f.src != nil && m.Source != nil && *m.Source == *f.src}
	}
	s.offers.put(of)
	return of, nil
}

// reaches is what an app in dir may reach, as its app.json says: the
// addresses its page may, and the services its graph adds.
func reaches(dir string) []string {
	var m struct {
		HTTPS []Grant `json:"https"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "app.json")) //nolint:gosec // the app.json of a package the shell unpacked
	if err != nil || json.Unmarshal(b, &m) != nil {
		return []string{}
	}
	out := servicesIn(dir)
	for _, g := range m.HTTPS {
		out = append(out, g.URL)
	}
	sort.Strings(out)
	return out
}

// servicesIn is what the graph of the app in dir brings: each service, by its
// name and address.
func servicesIn(dir string) []string {
	var m struct {
		Graph struct {
			Clients map[string]struct {
				Title   string `json:"title"`
				BaseURL string `json:"base_url"`
				URL     string `json:"url"`
			} `json:"clients"`
		} `json:"graph"`
	}
	b, err := os.ReadFile(filepath.Join(dir, "app.json")) //nolint:gosec // the app.json of an app the shell keeps or unpacked
	if err != nil || json.Unmarshal(b, &m) != nil {
		return []string{}
	}
	out := []string{}
	for name, c := range m.Graph.Clients {
		where := c.BaseURL
		if where == "" {
			where = c.URL
		}
		if where == "" {
			where = name
		}
		if c.Title != "" {
			where = c.Title + " (" + where + ")"
		}
		out = append(out, where)
	}
	sort.Strings(out)
	return out
}

// iconData is an app's icon as a data: address, for the person to see before
// it is installed: an image file of its folder.
func iconData(dir string, app AppInfo) string {
	rel := strings.TrimPrefix(app.Icon, app.URL)
	if rel == "" || app.Icon == "" {
		return ""
	}
	ct := mime.TypeByExtension(path.Ext(rel))
	if !strings.HasPrefix(ct, "image/") {
		return ""
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile(rel)
	if err != nil {
		return ""
	}
	ct, _, _ = strings.Cut(ct, ";")
	return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(b)
}

// mark says of each app of a catalogue what this shell has of it.
func (s *shell) mark(c *catalogue) {
	meta := readMeta(s.data)
	for i := range c.Apps {
		l := &c.Apps[i]
		a, ok := s.installed(l.ID)
		if !ok {
			continue
		}
		l.Installed, l.Have = true, a.Version
		if m := meta[l.ID]; m.Source != nil && *m.Source == (source{From: c.From, ID: l.ID}) {
			l.Here = true
		}
	}
}

// update is a newer version where an installed app came from.
type update struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Have    string `json:"have,omitempty"`
	Version string `json:"version"`
	From    string `json:"from"`
	App     string `json:"app,omitempty"` // its id in the catalogue it came from
}

// latest is the version where src is now.
func latest(ctx context.Context, src source) (string, error) {
	pkg, c, err := look(ctx, src.From, false)
	if err != nil {
		return "", err
	}
	if pkg != nil {
		return versionIn(pkg)
	}
	for _, l := range c.Apps {
		if l.ID == src.ID {
			return l.Version, nil
		}
	}
	return "", fmt.Errorf("the catalogue at %s no longer offers %q", src.From, src.ID)
}

// addApp installs the app in folder, which came from where (said as it is
// installed), and adds what its graph declares, as the shell does for its apps
// as it starts.
func (s *shell) addApp(folder, where string) (AppInfo, error) {
	app, err := Install(s.data, filepath.Clean(folder))
	if err != nil {
		return app, err
	}
	s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("Installed %s %s from %s", app.Name, app.Version, where)})
	s.storage.changed(app.ID)
	if err := s.placeApp(app); err != nil {
		s.note(activity{Kind: "turn", App: app.ID, Text: "Its graph couldn't be added: " + err.Error()})
	}
	return app, nil
}

// InstallFrom installs, for the command line, what an address or a package
// file holds (the person typed it, so nothing waits for their word): an app's
// folder is Install's. In a catalogue of several apps, id names one.
func InstallFrom(ctx context.Context, data, what, id string) (AppInfo, error) {
	if st, err := os.Stat(what); err == nil && st.IsDir() {
		if app, err := readApp(what); err == nil {
			if err := fromHere(data, app.ID, nil); err != nil {
				return app, err
			}
		}
		return Install(data, what)
	}
	var f found
	if b, err := os.ReadFile(what); err == nil { //nolint:gosec // the file the person named
		f = found{pkg: b}
	} else if f, err = find(ctx, what, id); err != nil {
		return AppInfo{}, err
	}
	if f.list != nil {
		ids := []string{}
		for _, l := range f.list.Apps {
			ids = append(ids, l.ID)
		}
		return AppInfo{}, fmt.Errorf("the catalogue offers %s: name one with -id", strings.Join(ids, ", "))
	}
	if err := os.MkdirAll(data, 0o700); err != nil {
		return AppInfo{}, err
	}
	dir, err := os.MkdirTemp(data, "offer-")
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	app, err := unpackApp(f.pkg, dir)
	if err != nil {
		return app, err
	}
	if err := replaceable(data, app.ID, f.src); err != nil {
		return app, err
	}
	if err := fromHere(data, app.ID, f.src); err != nil {
		return app, err
	}
	if app, err = Install(data, dir); err != nil {
		return app, err
	}
	return app, setMeta(data, app.ID, func(m *appMeta) { m.Source = f.src })
}

// ------------------------------------------------------------- routes ---

func (s *shell) catalogueRoutes(mux *http.ServeMux) {
	_ = os.RemoveAll(filepath.Join(s.data, "offers")) // offers last as long as the shell runs
	// A catalogue, as the person sees it: webapps.sh's, or the one at ?from=.
	mux.HandleFunc("GET /shell/catalogue", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		from := r.URL.Query().Get("from")
		if from == "" {
			from = s.catalogue
		}
		addr, _, err := address(from, "")
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		_, c, err := look(r.Context(), addr, true)
		if err == nil && c == nil {
			err = fmt.Errorf("%s is a package, not a catalogue", addr)
		}
		if err != nil {
			writeJSON(w, 502, map[string]any{"error": err.Error(), "from": addr})
			return
		}
		s.mark(c)
		writeJSON(w, 200, c)
	})))
	// An offer: a package as the body, or {"from": an address or a webapps:
	// link, "id": the app in a catalogue}. Answers {"offer"}, or {"catalogue"}
	// for a catalogue of several apps that names none.
	mux.HandleFunc("POST /shell/offers", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var f found
		if ct, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); ct == "application/json" {
			var body struct {
				From string `json:"from"`
				ID   string `json:"id"`
			}
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
				writeJSON(w, 400, map[string]any{"error": `the body is a package, or {"from": an address}`})
				return
			}
			var err error
			if f, err = find(r.Context(), body.From, body.ID); err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
		} else {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
			f = found{pkg: b}
		}
		if f.list != nil {
			s.mark(f.list)
			writeJSON(w, 200, map[string]any{"catalogue": f.list})
			return
		}
		of, err := s.stage(f)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"offer": of})
	})))
	mux.HandleFunc("GET /shell/offers/{id}", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		of := s.offers.get(r.PathValue("id"))
		if of == nil {
			writeJSON(w, 404, map[string]any{"error": "no such offer"})
			return
		}
		writeJSON(w, 200, map[string]any{"offer": of})
	})))
	// The person's word: install it, in place of the app with its id, or with
	// {"keep": true} beside it, under an id of its own.
	mux.HandleFunc("POST /shell/offers/{id}", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Keep bool `json:"keep"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body)
		// Taken first, so it installs once; what is installed under its id
		// is looked at now, not as it was when the offer came.
		of := s.offers.take(r.PathValue("id"))
		if of == nil {
			writeJSON(w, 404, map[string]any{"error": "no such offer"})
			return
		}
		defer func() { _ = os.RemoveAll(of.dir) }()
		src := of.src
		_, installed := s.installed(of.App.ID)
		if installed && body.Keep {
			id := freeID(s.data, of.App.ID)
			if err := rewriteManifest(of.dir, id, of.App.Name); err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			src = nil // what comes after it there is the other's
		} else if err := replaceable(s.data, of.App.ID, of.src); err != nil {
			writeJSON(w, 409, map[string]any{"error": err.Error()})
			return
		} else if installed && !sameSource(metaOf(s.data, of.App.ID).Source, of.src) {
			// From elsewhere: the app it replaces starts over (reset.go).
			if err := s.resetApp(of.App.ID); err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
		}
		where := "a file"
		if of.Site != "" {
			where = of.Site
		}
		app, err := s.addApp(of.dir, where) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		if err == nil {
			err = setMeta(s.data, app.ID, func(m *appMeta) { m.Source = src })
		}
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, app)
	})))
	mux.HandleFunc("DELETE /shell/offers/{id}", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		if of := s.offers.take(r.PathValue("id")); of != nil {
			_ = os.RemoveAll(of.dir)
		}
		w.WriteHeader(http.StatusNoContent)
	})))
	// What came after the installed apps where each came from.
	mux.HandleFunc("GET /shell/updates", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		out := []update{}
		for id, m := range readMeta(s.data) {
			app, ok := s.installed(id)
			if !ok || m.Source == nil || (m.Locked && !m.Maker) {
				continue
			}
			v, err := latest(r.Context(), *m.Source)
			if err != nil || v == "" || v == app.Version {
				continue
			}
			out = append(out, update{ID: id, Name: app.Name, Have: app.Version, Version: v, From: m.Source.From, App: m.Source.ID})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		writeJSON(w, 200, map[string]any{"updates": out})
	})))
	// An app as a package, to share: its folder as it is now.
	mux.HandleFunc("GET /shell/apps/{id}/package", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		servePackage(w, app, appDir(s.data, app.ID))
	})))
}

// servePackage sends an app's folder as its package, a file to keep.
func servePackage(w http.ResponseWriter, app AppInfo, dir string) {
	var b bytes.Buffer
	if err := pack(&b, dir); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	name := app.ID
	if app.Version != "" {
		name += "-" + app.Version
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name + ".webapp"}))
	_, _ = w.Write(b.Bytes())
}
