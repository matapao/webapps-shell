package graph

// Search over node names (as sets of terms), titles and descriptions, using an
// inverted index built once and rebuilt only after nodes change. A query costs
// time in proportion to the postings it touches, not to the size of the graph.

import (
	"math"
	"slices"
	"sort"
	"strings"
)

// Hit is one node a search found.
type Hit struct {
	Name  string
	Exact bool // the name contains every query term
	Score float64
}

type searchIndex struct {
	terms   []string                      // every indexed term, sorted, for prefix lookups
	post    map[string]map[string]float64 // term -> node -> weighted frequency
	inName  map[string]map[string]bool    // name term (plural folded) -> nodes
	docLen  map[string]float64
	avgLen  float64
	n       int
	byTerms []string // all node names, fewest terms first, for empty queries
}

func fold(t string) string { return strings.TrimSuffix(t, "s") }

// index returns the current index, rebuilding it if nodes changed.
// Callers hold g.mu for reading.
func (g *Graph) index() *searchIndex {
	g.imu.Lock()
	defer g.imu.Unlock()
	if g.idx != nil && !g.stale.Load() {
		return g.idx
	}
	g.stale.Store(false)
	ix := &searchIndex{post: map[string]map[string]float64{}, inName: map[string]map[string]bool{}, docLen: map[string]float64{}, n: len(g.nodes)}
	add := func(term, node string, w float64) {
		p := ix.post[term]
		if p == nil {
			p = map[string]float64{}
			ix.post[term] = p
		}
		p[node] += w
	}
	var total float64
	for name, n := range g.nodes {
		var l float64
		for _, t := range n.terms {
			add(t, name, 3)
			ft := fold(t)
			if ix.inName[ft] == nil {
				ix.inName[ft] = map[string]bool{}
			}
			ix.inName[ft][name] = true
			l += 3
		}
		for _, t := range Terms(n.Title) {
			add(t, name, 1.5)
			l += 1.5
		}
		for _, t := range Terms(n.Description) {
			add(t, name, 1)
			l++
		}
		ix.docLen[name] = l
		total += l
		ix.byTerms = append(ix.byTerms, name)
	}
	if ix.n > 0 {
		ix.avgLen = total / float64(ix.n)
	}
	for t := range ix.post {
		ix.terms = append(ix.terms, t)
	}
	sort.Strings(ix.terms)
	sort.Slice(ix.byTerms, func(i, j int) bool {
		a, b := g.nodes[ix.byTerms[i]], g.nodes[ix.byTerms[j]]
		if len(a.terms) != len(b.terms) {
			return len(a.terms) < len(b.terms)
		}
		return a.Name < b.Name
	})
	g.idx = ix
	return ix
}

// expand returns the indexed terms a query term matches, with a weight:
// itself and its plural fold fully, longer terms it is a prefix of partly.
func (ix *searchIndex) expand(t string) map[string]float64 {
	out := map[string]float64{}
	for _, c := range []string{t, fold(t), t + "s"} {
		if _, ok := ix.post[c]; ok {
			out[c] = 1
		}
	}
	if len(t) >= 3 {
		i := sort.SearchStrings(ix.terms, t)
		for ; i < len(ix.terms) && strings.HasPrefix(ix.terms[i], t); i++ {
			if _, ok := out[ix.terms[i]]; !ok {
				out[ix.terms[i]] = 0.6
			}
		}
	}
	return out
}

// Find treats the query as a set of terms. Nodes whose name contains every
// term come first, shortest names first. Then nodes ranked by how well the
// terms match their names, titles and descriptions (BM25 weighting).
func (g *Graph) Find(query string, limit int) ([]Hit, int) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	ix := g.index()
	q := Terms(query)
	if len(q) == 0 {
		hits := make([]Hit, 0, len(ix.byTerms))
		for _, n := range ix.byTerms {
			hits = append(hits, Hit{Name: n, Exact: true})
		}
		total := len(hits)
		if limit > 0 && len(hits) > limit {
			hits = hits[:limit]
		}
		return hits, total
	}

	// Exact: intersect the nodes whose name holds each term.
	var exactSet map[string]bool
	for _, t := range q {
		names := ix.inName[fold(t)]
		next := map[string]bool{}
		for name := range names {
			if exactSet == nil || exactSet[name] {
				next[name] = true
			}
		}
		exactSet = next
		if len(exactSet) == 0 {
			break
		}
	}
	var exact []Hit
	for name := range exactSet {
		exact = append(exact, Hit{Name: name, Exact: true})
	}
	sort.Slice(exact, func(i, j int) bool {
		a, b := g.nodes[exact[i].Name], g.nodes[exact[j].Name]
		if len(a.terms) != len(b.terms) {
			return len(a.terms) < len(b.terms)
		}
		return a.Name < b.Name
	})

	// Ranked: BM25 over the postings of each query term's expansions.
	scores := map[string]float64{}
	for _, t := range q {
		freq := map[string]float64{}
		for term, w := range ix.expand(t) {
			for name, f := range ix.post[term] {
				freq[name] += f * w
			}
		}
		df := len(freq) // count each document once across overlapping expansions
		if len(freq) == 0 {
			continue
		}
		idf := math.Log(1 + (float64(ix.n)-float64(df)+0.5)/(float64(df)+0.5))
		if idf < 0.05 {
			idf = 0.05
		}
		for name, f := range freq {
			scores[name] += idf * f * 2.2 / (f + 1.2*(0.25+0.75*ix.docLen[name]/ix.avgLen))
		}
	}
	var ranked []Hit
	for name, s := range scores {
		if !exactSet[name] {
			ranked = append(ranked, Hit{Name: name, Score: s})
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].Name < ranked[j].Name
	})
	hits := slices.Concat(exact, ranked)
	total := len(hits)
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, total
}
