package query

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/acme/ontology/internal/objstore"
	"github.com/acme/ontology/internal/platform/apperr"
	"github.com/acme/ontology/internal/search"
	"github.com/acme/ontology/internal/spec"
	"github.com/acme/ontology/internal/tenant"
)

const (
	searchIndexWait    = 2 * time.Second // how long a search waits for its index
	fullPassEvery      = time.Hour       // also finds what the change log does not tell, such as changes of shared types in another tenant
	followChangesEvery = time.Second
	indexPageSize      = 500
	embedBatchSize     = 100
	indexPageTimeout   = 5 * time.Minute
	parallelFullPasses = 2
)

// searchIndexes keeps the built-in search indexes in step with the stored objects. Searches drive it: the first one
// on a type starts a pass over all its objects in the background, later ones add what the change log names. Only
// objects whose searchable text is not in the index yet are embedded, so a restart or a second replica costs reads only.
type searchIndexes struct {
	mu     sync.Mutex
	byKey  map[searchIndexKey]*searchIndex
	passes chan struct{}
}

type searchIndexKey struct {
	org string
	search.PgVectorIndex
}

type searchIndex struct {
	key    searchIndexKey
	store  *objstore.Store
	sink   *search.PgVectorSink
	passes chan struct{}

	mu       sync.Mutex
	ont      *spec.CompiledOntology // the newest definition of the type that a search has asked for
	emb      search.Embedder
	full     *indexRun
	changes  *indexRun
	complete bool // a full pass with ont has succeeded

	cursor int64 // changes up to here are indexed; negative before the first pass

	// work is held from reading objects to writing their entries, so that a full pass does not replace the entry of
	// a later change with what it read before.
	work sync.Mutex
}

// indexRun is one unit of background work. err may be read once done is closed.
type indexRun struct {
	started time.Time
	done    chan struct{}
	err     error
}

func (r *indexRun) finished() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

func startIndexRun(work func() error) *indexRun {
	r := &indexRun{started: time.Now(), done: make(chan struct{})}
	go func() {
		defer close(r.done)
		r.err = work()
	}()
	return r
}

// due reports whether the work has to start again: never done, failed or too long ago.
func (r *indexRun) due(every time.Duration) bool {
	return r == nil || r.finished() && (r.err != nil || time.Since(r.started) >= every)
}

func (x *searchIndexes) get(key searchIndexKey, store *objstore.Store, sink *search.PgVectorSink) *searchIndex {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.byKey == nil {
		x.byKey, x.passes = map[searchIndexKey]*searchIndex{}, make(chan struct{}, parallelFullPasses)
	}
	ix := x.byKey[key]
	if ix == nil {
		ix = &searchIndex{key: key, store: store, sink: sink, passes: x.passes, cursor: -1}
		x.byKey[key] = ix
	}
	return ix
}

// updateSearchIndex brings the index of one object type up to date, as far as that is possible in searchIndexWait;
// the rest happens in the background. It reports whether the index holds all objects. The index is shared, so it
// does not depend on what the caller may see.
func (s *Service) updateSearchIndex(ctx context.Context, ont *spec.CompiledOntology, name search.PgVectorIndex, emb search.Embedder) (complete bool, err error) {
	store, ok := s.Store.(*objstore.Store)
	if !ok {
		return false, apperr.New(http.StatusNotImplemented, "SEARCH_UNAVAILABLE", "the built-in search index needs the PostgreSQL object store")
	}
	ix := s.searchIndexes.get(searchIndexKey{tenant.OrgFrom(ctx), name}, store, s.PgVector)
	full, changes, complete, err := ix.start(ctx, ont, emb)
	if err != nil {
		return false, err
	}
	timeout := time.NewTimer(searchIndexWait)
	defer timeout.Stop()
	for _, run := range []*indexRun{full, changes} {
		if run == full && complete {
			continue // a repeated pass; the index is usable meanwhile
		}
		select {
		case <-run.done:
		case <-timeout.C:
			return false, nil
		case <-ctx.Done():
			return false, ctx.Err()
		}
		if run.err == nil {
			continue
		}
		slog.WarnContext(ctx, "search index update failed", "objectType", name.ObjectType, "mode", name.Mode, "err", run.err)
		if run == full {
			return false, apperr.New(http.StatusBadGateway, "SEARCH_INDEX_FAILED", "the search index of %s could not be filled", name.ObjectType).Wrap(run.err)
		}
		return false, nil
	}
	return true, nil
}

func (ix *searchIndex) start(ctx context.Context, ont *spec.CompiledOntology, emb search.Embedder) (full, changes *indexRun, complete bool, err error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.cursor < 0 { // before the first full pass, which then need not see what comes later
		if ix.cursor, err = ix.sink.SettledChange(ctx, ix.key.Ontology); err != nil {
			ix.cursor = -1
			return nil, nil, false, err
		}
	}
	ix.emb = emb
	newer := ix.ont == nil || ont.Version > ix.ont.Version
	if newer {
		ix.ont, ix.complete = ont, false // the searchable properties may differ
	}
	// Background work outlives the request and has only the tenant of it: no caller markings, Restricted Views or
	// scenario overlay.
	background := tenant.WithOrg(context.Background(), ix.key.org)
	if newer || ix.full.due(fullPassEvery) {
		ix.full = startIndexRun(func() error {
			err := ix.indexAll(background, ont)
			ix.mu.Lock()
			defer ix.mu.Unlock()
			if err == nil && ix.ont == ont {
				ix.complete = true
			}
			return err
		})
	}
	if ix.changes.due(followChangesEvery) {
		ix.changes = startIndexRun(func() error { return ix.followChanges(background) })
	}
	return ix.full, ix.changes, ix.complete, nil
}

func (ix *searchIndex) definition() (*spec.CompiledOntology, search.Embedder) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.ont, ix.emb
}

// indexAll compares every object with the index, until a newer definition of the type makes that pointless.
func (ix *searchIndex) indexAll(ctx context.Context, ont *spec.CompiledOntology) error {
	ix.passes <- struct{}{}
	defer func() { <-ix.passes }()
	unlock, err := ix.sink.Lock(ctx, ix.key.PgVectorIndex) // two replicas would pay for the same embeddings
	if err != nil {
		return err
	}
	defer unlock()
	for after, more := "", true; more; {
		if now, _ := ix.definition(); now != ont {
			return nil
		}
		if after, err = ix.indexPage(ctx, ont, after); err != nil {
			return err
		}
		more = after != ""
	}
	return ix.removeDeleted(ctx, ont)
}

func (ix *searchIndex) indexPage(ctx context.Context, ont *spec.CompiledOntology, after string) (next string, err error) {
	ix.work.Lock()
	defer ix.work.Unlock()
	ctx, cancel := context.WithTimeout(ctx, indexPageTimeout)
	defer cancel()
	objs, next, err := ix.store.Find(ctx, ont, ix.key.ObjectType, objstore.Filter{}, objstore.Page{Size: indexPageSize, Token: after})
	if err != nil {
		return "", err
	}
	pks := make([]string, len(objs))
	for i, o := range objs {
		pks[i] = o.Ref.PK
	}
	indexed, err := ix.sink.Indexed(ctx, ix.key.PgVectorIndex, pks)
	if err != nil {
		return "", err
	}
	return next, ix.embed(ctx, objs, indexed)
}

// removeDeleted removes the entries of objects that are gone.
func (ix *searchIndex) removeDeleted(ctx context.Context, ont *spec.CompiledOntology) error {
	var existing search.KeyFilter
	var err error
	if existing.SQL, existing.Args, err = objstore.CompileKeysSQL(ctx, ont, ix.key.ObjectType, objstore.SearchQuery{}); err != nil {
		return err
	}
	for more := true; more; {
		if more, err = ix.removeDeletedPage(ctx, ont, existing); err != nil {
			return err
		}
	}
	return nil
}

func (ix *searchIndex) removeDeletedPage(ctx context.Context, ont *spec.CompiledOntology, existing search.KeyFilter) (more bool, err error) {
	ix.work.Lock()
	defer ix.work.Unlock()
	ctx, cancel := context.WithTimeout(ctx, indexPageTimeout)
	defer cancel()
	pks, err := ix.sink.IndexedExcept(ctx, ix.key.PgVectorIndex, existing, indexPageSize)
	if err != nil {
		return false, err
	}
	return len(pks) == indexPageSize, ix.refresh(ctx, ont, pks)
}

// followChanges indexes the objects that changes name which were logged since the last run.
func (ix *searchIndex) followChanges(ctx context.Context) error {
	ont, _ := ix.definition()
	ix.mu.Lock()
	after := ix.cursor
	ix.mu.Unlock()
	settled, err := ix.sink.SettledChange(ctx, ix.key.Ontology)
	if err != nil {
		return err
	}
	for more := true; more; {
		if after, more, err = ix.followPage(ctx, ont, after); err != nil {
			return err
		}
		if more {
			ix.indexedUpTo(min(after, settled))
		}
	}
	ix.indexedUpTo(settled)
	return nil
}

func (ix *searchIndex) followPage(ctx context.Context, ont *spec.CompiledOntology, after int64) (last int64, more bool, err error) {
	ix.work.Lock()
	defer ix.work.Unlock()
	ctx, cancel := context.WithTimeout(ctx, indexPageTimeout)
	defer cancel()
	pks, last, more, err := ix.sink.ChangedObjects(ctx, ix.key.Ontology, ix.key.ObjectType, after, indexPageSize)
	if err != nil {
		return after, false, err
	}
	return last, more, ix.refresh(ctx, ont, pks)
}

func (ix *searchIndex) indexedUpTo(change int64) {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	ix.cursor = max(ix.cursor, change)
}

// refresh brings the entries of the given objects in line with the objects, or their absence.
func (ix *searchIndex) refresh(ctx context.Context, ont *spec.CompiledOntology, pks []string) error {
	if len(pks) == 0 {
		return nil
	}
	refs := make([]objstore.ObjectRef, len(pks))
	for i, pk := range pks {
		refs[i] = objstore.ObjectRef{Type: ix.key.ObjectType, PK: pk}
	}
	found, err := ix.store.GetMany(ctx, ont, refs)
	if err != nil {
		return err
	}
	indexed, err := ix.sink.Indexed(ctx, ix.key.PgVectorIndex, pks)
	if err != nil {
		return err
	}
	var objs []*objstore.Object
	var gone []string
	for _, ref := range refs {
		if o := found[ref]; o != nil {
			objs = append(objs, o)
		} else if _, ok := indexed[ref.PK]; ok {
			gone = append(gone, ref.PK)
		}
	}
	if err := ix.sink.Delete(ctx, ix.key.PgVectorIndex, gone); err != nil {
		return err
	}
	return ix.embed(ctx, objs, indexed)
}

// embed writes the entries of those objects whose text is not indexed yet.
func (ix *searchIndex) embed(ctx context.Context, objs []*objstore.Object, indexed map[string]search.IndexedDoc) error {
	ont, emb := ix.definition()
	ot := ont.ObjectTypes[ix.key.ObjectType]
	if ot == nil {
		return nil // removed from the ontology
	}
	withVector := ix.key.Mode != search.IndexModeText
	var docs []search.PgVectorDoc
	for _, o := range objs {
		text := objectSearchableText(ot, o)
		if have, ok := indexed[o.Ref.PK]; !ok || have.TextHash != search.TextHash(text) || withVector && !have.HasVector {
			docs = append(docs, search.PgVectorDoc{PK: o.Ref.PK, SourceText: text})
		}
	}
	for len(docs) > 0 {
		batch := docs[:min(len(docs), embedBatchSize)]
		docs = docs[len(batch):]
		if withVector {
			if err := embedDocs(ctx, emb, batch); err != nil {
				return err
			}
		}
		if err := ix.sink.Upsert(ctx, ix.key.PgVectorIndex, batch); err != nil {
			return err
		}
	}
	return nil
}

// embedDocs fills in the vectors. A text the provider refuses, for example because it is too long, must not keep the
// others out of the index: its object stays without a vector until the next full pass.
func embedDocs(ctx context.Context, emb search.Embedder, docs []search.PgVectorDoc) error {
	texts := make([]string, len(docs))
	for i, d := range docs {
		texts[i] = d.SourceText
	}
	vecs, err := emb.Embed(ctx, texts)
	if err == nil {
		for i := range docs {
			docs[i].Vector = vecs[i]
		}
		return nil
	}
	if _, perr := emb.Embed(ctx, []string{"search"}); perr != nil {
		return err // the provider, not the texts
	}
	for i := range docs {
		vecs, err := emb.Embed(ctx, texts[i:i+1])
		if err != nil {
			slog.WarnContext(ctx, "object text could not be embedded", "pk", docs[i].PK, "err", err)
			continue
		}
		docs[i].Vector = vecs[0]
	}
	return nil
}
