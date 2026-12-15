package shell

// Apps from elsewhere. However an app comes, it comes as a package: a .webapp
// file, the zip of its folder. The person picks or drops a file, or gives an
// address: a package's; a catalogue's (webapps.json, the apps a site offers,
// each with its package and the package's SHA-256); a webapps: link to either;
// or any page of a site that offers its catalogue at /.well-known/webapps.json.
// The shell unpacks it aside, as an offer, says what it is, where it came from
// and what it may reach, and installs it only at the person's word. It keeps
// where the app came from, to offer what comes after it there.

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

// DefaultCatalogue is the catalogue the shell shows first: none, until one is given (serve -catalogue).
const DefaultCatalogue = ""

const (
	maxAppEntries = 10000
	maxPackage    = 128 << 20
	maxIcon       = 1 << 20 // a listed app's icon
	maxExpanded   = 512 << 20
	wellKnown     = "/.well-known/webapps.json"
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
	Update    bool   `json:"update,omitempty"`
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
	Installed   *installedApp `json:"installed,omitempty"`
	fingerprint string
	installedAt string
	dir         string
	src         *source
}

// installedApp is the app an offer would replace.
type installedApp struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
	Locked  bool   `json:"locked,omitempty"`
	// Same: it came from where the offer did, so the offer is what comes after it.
	Update bool `json:"update,omitempty"`
	Same   bool `json:"same,omitempty"`
}

// offers are the offers waiting, by id, for up to fifteen minutes.
type offers struct {
	mu     sync.Mutex
	m      map[string]*offer
	active int
}

func (o *offers) begin() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.active >= 2 || len(o.m)+o.active >= 8 {
		return false
	}
	o.active++
	return true
}
func (o *offers) end() { o.mu.Lock(); o.active--; o.mu.Unlock() }

func (o *offers) put(of *offer) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.m == nil {
		o.m = map[string]*offer{}
	}
	o.m[of.ID] = of
	id := of.ID
	time.AfterFunc(15*time.Minute, func() {
		if expired := o.take(id); expired != nil {
			_ = os.RemoveAll(expired.dir)
		}
	})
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
	if u.User != nil || u.Hostname() == "" {
		return false
	}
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

// Dial the address that was checked. A name in a catalogue or redirect
// must not resolve to a private interface. Local development uses literal
// loopback addresses or localhost on the same origin.
func dialCatalogue(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	d := net.Dialer{}
	if strings.EqualFold(host, "localhost") {
		host = "127.0.0.1"
	}
	if ip := net.ParseIP(host); ip != nil {
		return d.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
	}
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	for _, a := range ips {
		if !a.IP.IsGlobalUnicast() || a.IP.IsPrivate() {
			continue
		}
		conn, err := d.DialContext(ctx, network, net.JoinHostPort(a.IP.String(), port))
		if err == nil {
			return conn, nil
		}
	}
	return nil, errors.New("no reachable public catalogue address")
}

var fetcher = &http.Client{
	Transport: &http.Transport{DialContext: dialCatalogue, IdleConnTimeout: 30 * time.Second, MaxIdleConns: 8},
	Timeout:   5 * time.Minute,
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("redirected too many times")
		}
		if !safeReference(via[0].URL, req.URL) {
			return errors.New("redirected to an address that isn't https")
		}
		return nil
	},
}

// fetch is what an address answers, as anyone asking it gets it: nothing of
// the person or this computer goes with the request.
func readLimit(r io.Reader, limit int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("file is too large")
	}
	return b, err
}

func safeReference(base, target *url.URL) bool {
	if base == nil || target == nil || !reachable(target) || target.Fragment != "" {
		return false
	}
	host := target.Hostname()
	ip := net.ParseIP(host)
	if target.Scheme == "http" || strings.EqualFold(host, "localhost") || ip != nil && (!ip.IsGlobalUnicast() || ip.IsPrivate()) {
		return base.Scheme == target.Scheme && strings.EqualFold(base.Host, target.Host)
	}
	return true
}

func fetch(ctx context.Context, addr string) ([]byte, string, error) {
	return fetchUpTo(ctx, addr, maxPackage)
}

func fetchUpTo(ctx context.Context, addr string, limit int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", addr, nil) //nolint:gosec // the requested catalogue is checked below, including redirects and DNS at dial time
	if err != nil || !reachable(req.URL) {
		return nil, "", errors.New("unsafe catalogue address")
	}
	req.Header.Set("User-Agent", "WebApps")
	req.Header.Set("Accept", "application/json, application/zip;q=0.9, */*;q=0.8")
	res, err := fetcher.Do(req) //nolint:gosec // validated public or explicitly local address, with restricted redirects and dialing
	if err != nil {
		return nil, "", errors.New("the catalogue could not be reached")
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("%s answered %s", req.URL.Host, res.Status)
	}
	b, err := readLimit(res.Body, limit)
	return b, res.Request.URL.String(), err
}

// withIcons puts each listed app's icon in c as a data: address, fetched by
// the shell as the catalogue was, so the person's browser asks the site
// nothing. One that can't be read, or isn't a picture, is left out: the app
// shows by its letter.
func withIcons(ctx context.Context, c *catalogue) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Bound both network work and the expanded JSON response. Fetch each
	// distinct icon once, with at most four outstanding requests.
	const maxImages = 32
	indexes := map[string][]int{}
	var addresses []string
	for i := range c.Apps {
		at := c.Apps[i].Icon
		c.Apps[i].Icon = ""
		if at == "" {
			continue
		}
		if _, seen := indexes[at]; !seen {
			if len(addresses) >= maxImages {
				continue
			}
			addresses = append(addresses, at)
		}
		indexes[at] = append(indexes[at], i)
	}
	jobs := make(chan string, len(addresses))
	for _, at := range addresses {
		jobs <- at
	}
	close(jobs)
	var wg sync.WaitGroup
	var mu sync.Mutex
	budget := 8 << 20
	for range min(4, len(addresses)) {
		wg.Go(func() {
			for at := range jobs {
				if ctx.Err() != nil {
					return
				}
				icon := iconAt(ctx, at)
				mu.Lock()
				for _, i := range indexes[at] {
					if len(icon) > budget {
						break
					}
					budget -= len(icon)
					c.Apps[i].Icon = icon
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

// iconAt is the picture at addr as a data: address, or "".
func iconAt(ctx context.Context, addr string) string {
	b, final, err := fetchUpTo(ctx, addr, maxIcon)
	if err != nil || len(b) == 0 {
		return ""
	}
	ct := ""
	if u, err := url.Parse(final); err == nil {
		ct = mime.TypeByExtension(path.Ext(u.Path))
	}
	if ct == "" {
		ct = http.DetectContentType(b)
	}
	ct, _, _ = strings.Cut(ct, ";")
	switch ct {
	case "image/svg+xml", "image/png", "image/jpeg", "image/gif", "image/webp", "image/avif":
		return "data:" + ct + ";base64," + base64.StdEncoding.EncodeToString(b)
	}
	return ""
}

func (s *shell) installedFingerprint(id string) string {
	if _, ok := s.installed(id); !ok {
		if _, err := os.Lstat(appDir(s.data, id)); !errors.Is(err, fs.ErrNotExist) {
			return "unavailable"
		}
		return ""
	}
	b, _ := json.Marshal(metaOf(s.data, id))
	sum, err := packageSum(appDir(s.data, id))
	if err != nil {
		return "unavailable"
	}
	hash := sha256.Sum256(append(b, []byte(sum)...))
	return hex.EncodeToString(hash[:])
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
func look(ctx context.Context, addr string, site bool) ([]byte, *catalogue, string, error) {
	b, addr, err := fetch(ctx, addr)
	if err != nil {
		return nil, nil, "", err
	}
	if isPackage(b) {
		return b, nil, addr, nil
	}
	if c, ok := readCatalogue(b, addr); ok {
		return nil, c, c.From, nil
	}
	u, _ := url.Parse(addr)
	if !site || u == nil || u.Path == wellKnown {
		return nil, nil, "", fmt.Errorf("%s offers no app: it is neither a package nor a catalogue", addr)
	}
	known := (&url.URL{Scheme: u.Scheme, Host: u.Host, Path: wellKnown}).String()
	if b, known, err := fetch(ctx, known); err == nil {
		if c, ok := readCatalogue(b, known); ok {
			return nil, c, c.From, nil
		}
	}
	return nil, nil, "", fmt.Errorf("%s offers no app: no package, and no catalogue at %s", addr, known)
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
		target := base.ResolveReference(u)
		if !safeReference(base, target) {
			return ""
		}
		return target.String()
	}
	apps := []listing{}
	seen := map[string]bool{}
	for _, l := range c.Apps {
		if strings.TrimSpace(l.Package) == "" {
			continue
		}
		l.Package = whole(l.Package)
		if !appID.MatchString(l.ID) || l.Package == "" {
			continue
		}
		if seen[l.ID] {
			return nil, false
		}
		seen[l.ID] = true
		l.Update = false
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
	pkg, c, final, err := look(ctx, addr, true)
	if err != nil {
		return found{}, err
	}
	if pkg != nil {
		return found{pkg: pkg, src: &source{From: final, ID: id}, site: siteOf(final)}, nil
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
	base, _ := url.Parse(c.From)
	target, err := url.Parse(pick.Package)
	if err != nil || !safeReference(base, target) {
		return found{}, errors.New("unsafe package address")
	}
	pkg, _, final, err = look(ctx, pick.Package, false)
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
	site := siteOf(c.From)
	if end := siteOf(final); end != site {
		site += " → " + end
	}
	return found{pkg: pkg, src: &source{From: c.From, ID: pick.ID}, site: site}, nil
}

// ------------------------------------------------------------ packages ---

// packDate is every file's date in a package, so the same folder is always the
// same package and its SHA-256 in a catalogue holds.
var packDate = time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)

// pack writes an app's folder as a package: its files in name order, without
// those whose name begins with a dot.
func pack(w io.Writer, dir string) error {
	root, err := confinedRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	_, err = scanPackage(root, w)
	return err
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
	if len(zr.File) > maxAppEntries {
		return AppInfo{}, errors.New("too many package files")
	}
	remaining := uint64(maxExpanded)
	for _, f := range zr.File {
		if f.UncompressedSize64 > remaining {
			return AppInfo{}, errors.New("package is too large")
		}
		remaining -= f.UncompressedSize64
		name, ok := strings.CutPrefix(f.Name, prefix)
		if !ok || name == "" || strings.HasPrefix(f.Name, "__MACOSX/") {
			continue
		}
		clean := strings.TrimSuffix(name, "/")
		if strings.ContainsAny(name, "\\:") || !fs.ValidPath(clean) {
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
	if f.UncompressedSize64 > maxExpanded {
		return errors.New("package file is too large")
	}
	size := int64(f.UncompressedSize64)
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer func() { _ = rc.Close() }()
	out, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(rc, size+1))
	if err == nil && n != size {
		err = errors.New("package size differs from its directory")
	}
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
	err = json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&m)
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
	if f.src != nil && f.src.ID != "" && f.src.ID != app.ID {
		_ = os.RemoveAll(dir)
		return nil, errors.New("the package is for a different app")
	}
	fingerprint, err := packageSum(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	of := &offer{fingerprint: fingerprint, ID: rand.Text(), App: app, Site: f.site, Reaches: reaches(dir), dir: dir, src: f.src}
	of.Icon = iconData(dir, app)
	of.App.Graph, of.App.HTTPS = nil, nil
	// The replacement decision must describe the exact installation reviewed.
	revMu.Lock()
	of.installedAt = s.installedFingerprint(app.ID)
	if have, ok := s.installed(app.ID); ok {
		m := metaOf(s.data, app.ID)
		same := sameSource(m.Source, f.src)
		locked := replaceable(s.data, app.ID, f.src) != nil || m.Maker && !makerUpdate(s.data, app, m)
		of.Installed = &installedApp{Name: have.Name, Version: have.Version, Locked: locked, Same: same, Update: same && !locked && (newer(app.Version, have.Version) || m.Maker)}
	}
	revMu.Unlock()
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
		out = append(out, displayAddress(g.URL))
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
				Kind    string `json:"kind"`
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
		if c.Kind == "mcp" || where == "" {
			where = c.URL
		}
		if where == "" {
			where = name
		} else {
			where = displayAddress(where)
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
	file, err := appFile(root, rel)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	b, err := readLimit(file, 2<<20)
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
			l.Update = (!m.Locked || m.Maker) && (newer(l.Version, a.Version) || m.Maker && !numericVersion(a.Version) && numericVersion(l.Version))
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
	pkg, c, _, err := look(ctx, src.From, false)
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
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	have, err := readApp(folder)
	if err != nil {
		return AppInfo{}, err
	}
	if s.turns.busyLocked("shell", "make:"+have.ID) && !same(folder, appDir(s.data, have.ID)) {
		return AppInfo{}, errBusy
	}
	return s.applyInstall(folder, where, installation{kind: "folder", id: have.ID})
}
func (s *shell) installWithSource(folder, where string, src *source) (AppInfo, error) {
	kind := "file"
	if src != nil {
		kind = "catalogue"
	}
	return s.applyInstall(folder, where, installation{kind: kind, origin: src})
}
func (s *shell) applyInstall(folder, where string, plan installation) (AppInfo, error) {
	plan.live = s
	plan.check = s.validateAppGraph
	app, err := plan.install(s.data, filepath.Clean(folder))
	if err != nil {
		return app, err
	}
	s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("Installed %s %s from %s", app.Name, app.Version, where)})
	s.storage.changed(app.ID)
	return app, nil
}

// InstallFrom installs, for the command line, what an address or a package
// file holds (the person typed it, so nothing waits for their word): an app's
// folder is Install's. In a catalogue of several apps, id names one.
func InstallFrom(ctx context.Context, data, what, id string) (AppInfo, error) {
	return Options{Data: data}.InstallFrom(ctx, what, id)
}

// InstallFrom checks the app against the same optional graph as Serve.
func (o Options) InstallFrom(ctx context.Context, what, id string) (AppInfo, error) {
	data := o.Data
	base, err := baseGraph(o.Graph)
	if err != nil {
		return AppInfo{}, err
	}
	check := func(a AppInfo) error { return validateOffline(data, a, base) }
	if st, err := os.Stat(what); err == nil && st.IsDir() {
		return installFolder(data, what, check)
	}
	var f found
	if file, err := os.Open(what); err == nil { //nolint:gosec // the package selected on the command line
		defer func() { _ = file.Close() }()
		b, err := readLimit(file, maxPackage)
		if err != nil {
			return AppInfo{}, err
		}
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
	lock, err := lockProfile(data)
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = lock.Close() }()
	dir, err := os.MkdirTemp(data, "offer-")
	if err != nil {
		return AppInfo{}, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	app, err := unpackApp(f.pkg, dir)
	if err != nil {
		return app, err
	}
	kind := "file"
	if f.src != nil {
		kind = "catalogue"
	}
	return (installation{kind: kind, id: app.ID, origin: f.src, check: check}).install(data, dir)
}

// ------------------------------------------------------------- routes ---

func (s *shell) catalogueRoutes(mux *http.ServeMux) {
	// A catalogue, as the person sees it: the shell's own, if it was given one, or the one at ?from=.
	mux.HandleFunc("GET /shell/catalogue", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		from := r.URL.Query().Get("from")
		if from == "" {
			from = s.catalogue
		}
		if from == "" {
			writeJSON(w, 200, nil)
			return
		}
		addr, _, err := address(from, "")
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		_, c, _, err := look(r.Context(), addr, true)
		if err == nil && c == nil {
			err = fmt.Errorf("%s is a package, not a catalogue", addr)
		}
		if err != nil {
			writeJSON(w, 502, map[string]any{"error": err.Error(), "from": addr})
			return
		}
		s.mark(c)
		withIcons(r.Context(), c)
		writeJSON(w, 200, c)
	})))
	// An offer: a package as the body, or {"from": an address or a webapps:
	// link, "id": the app in a catalogue}. Answers {"offer"}, or {"catalogue"}
	// for a catalogue of several apps that names none.
	mux.HandleFunc("POST /shell/offers", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		if !s.offers.begin() {
			http.Error(w, "too many open offers", http.StatusTooManyRequests)
			return
		}
		defer s.offers.end()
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
			b, err := readLimit(r.Body, maxPackage)
			if err != nil {
				writeJSON(w, 400, map[string]any{"error": err.Error()})
				return
			}
			f = found{pkg: b}
		}
		if f.list != nil {
			s.mark(f.list)
			withIcons(r.Context(), f.list)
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
	// {"keep": true} beside it, under an id of its own. In place of one from
	// elsewhere, confirmReplace says they know that one goes (reset.go).
	mux.HandleFunc("POST /shell/offers/{id}", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Keep           *bool `json:"keep"`
			ConfirmReplace bool  `json:"confirmReplace"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if dec.Decode(&body) != nil || body.Keep == nil || dec.Decode(&struct{}{}) != io.EOF {
			http.Error(w, "invalid installation choice", 400)
			return
		}
		// Taken first, so it installs once; what is installed under its id
		// is looked at now, not as it was when the offer came.
		of := s.offers.take(r.PathValue("id"))
		if of == nil {
			writeJSON(w, 404, map[string]any{"error": "no such offer"})
			return
		}
		defer func() { _ = os.RemoveAll(of.dir) }()
		if !s.editableNow(w, r, of.App.ID) {
			return
		}
		defer s.turns.mu.Unlock()
		fingerprint, err := packageSum(of.dir)
		if err != nil || fingerprint != of.fingerprint || of.installedAt == "unavailable" || of.installedAt != s.installedFingerprint(of.App.ID) {
			http.Error(w, "the app changed, review it again", http.StatusConflict)
			return
		}
		if of.Installed != nil && !*body.Keep && !of.Installed.Same && !body.ConfirmReplace {
			http.Error(w, "confirm that the app it replaces is removed, with its data and permissions", http.StatusConflict)
			return
		}
		src := of.src
		_, installed := s.installed(of.App.ID)
		if installed && *body.Keep {
			id, err := freeID(s.data, of.App.ID)
			if err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			if err := rewriteManifest(of.dir, id, of.App.Name); err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			src = nil // what comes after it there is the other's
		} else if err := replaceable(s.data, of.App.ID, of.src); err != nil {
			writeJSON(w, 409, map[string]any{"error": err.Error()})
			return
		}
		where := "a file"
		if of.Site != "" {
			where = of.Site
		}
		app, err := s.installWithSource(of.dir, where, src)
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		app.Graph, app.HTTPS = nil, nil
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
			if err != nil || !newer(v, app.Version) {
				continue
			}
			out = append(out, update{ID: id, Name: app.Name, Have: app.Version, Version: v, From: m.Source.From, App: m.Source.ID})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		writeJSON(w, 200, map[string]any{"updates": out})
	})))
	// An app as a package, to share: its folder as it is now.
	mux.HandleFunc("GET /shell/apps/{id}/package", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.verifiedApp(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		s.servePackage(w, r, app)
	})))
}

// servePackage sends an app's folder as its package, a file to keep.
func (s *shell) servePackage(w http.ResponseWriter, r *http.Request, app AppInfo) {
	name := app.ID
	if app.Version != "" {
		name += "-" + app.Version
	}
	filename := name + ".webapp"
	err := s.exportPackage(app, func(reader io.ReadSeeker, sum string) {
		h := w.Header()
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
		h.Set("Cache-Control", "no-cache")
		w.Header().Set("ETag", `"`+sum+`"`)
		http.ServeContent(w, r, filename, time.Time{}, reader)
	})
	if err != nil {
		exportError(w, err)
	}
}
