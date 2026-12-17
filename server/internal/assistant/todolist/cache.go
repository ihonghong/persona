package todolist

import (
	"bytes"
	"context"
	"net/http"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Source checks both the process-local revisions and the committed store snapshot.
type Source struct {
	store  SourceStore
	scoped bool
	now    func() time.Time
	local  func() Version
}

func NewSource(store SourceStore, scoped bool, now func() time.Time, local func() Version) Source {
	return Source{store, scoped, now, local}
}

func (s Source) version(ctx context.Context) (Version, error) {
	v := s.local()
	var err error
	v.store, err = s.store.TodoListSourceVersion(ctx)
	return v, err
}

const MaxResponseBytes = 32 << 20

type validity struct {
	version Version
	inputs  *Inputs
}

type Reply struct {
	validity
	status int
	header http.Header
	body   []byte
}

type captureWriter struct {
	parent http.ResponseWriter
	header http.Header
	status int
	body   bytes.Buffer
}

func (capture *captureWriter) Header() http.Header         { return capture.header }
func (capture *captureWriter) Unwrap() http.ResponseWriter { return capture.parent }
func (capture *captureWriter) WriteHeader(status int)      { capture.status = status }
func (capture *captureWriter) Write(body []byte) (int, error) {
	return capture.body.Write(body)
}

// Capturing reports whether conditional headers will be handled on replay.
func Capturing(w http.ResponseWriter) bool { _, ok := w.(*captureWriter); return ok }

func (r *Reply) Size() int { return len(r.body) }

// current returns the first guard that prevents reuse. Its order is the
// original cache decision order: absence and the cheap in-process versions, the projection
// deadline and checks, then the source-version read and its final stability checks.
//
// The result is a fixed todolist label, never the version, query or error. In particular,
// cold means no entry at lookup: the cache keeps no evicted query tombstone, so evictions
// are counted separately instead of being attributed to a later request whose key is gone.
func (s Source) current(ctx context.Context, cached *validity) string {
	var cachedVersion Version
	if cached != nil {
		cachedVersion = cached.version
	}
	latest := s.local()
	if reason := CheapVersionReason(cached != nil, cachedVersion, latest); reason != "" {
		return reason
	}
	if !cached.inputs.CurrentAt(s.now()) {
		return LookupDeadline
	}
	if reason := cached.inputs.InvalidReason(ctx); reason != "" {
		return reason
	}
	current, err := s.version(ctx)
	latest = s.local()
	if reason := CurrentLookupReason(err != nil, cached.version, current, latest, ctx.Err() == nil,
		cached.inputs.CurrentAt(s.now())); reason != "" {
		return reason
	}
	return LookupHit
}

// Serve captures a complete page before applying the caller's conditional headers.
func (s Source) Serve(w http.ResponseWriter, r *http.Request, role string, tag bool, stats *CacheStats, logf func(string, ...any),
	begin func(context.Context) (*Reply, func(*Reply)), build func(http.ResponseWriter, context.Context)) {
	ctx := withRunDeadline(r.Context(), s.scoped || role == "extension")
	if skip := CacheSkipReason(role, s.scoped, s.store != nil); skip != "" {
		build(w, ctx)
		if line := stats.RecordSkip(time.Now(), skip); line != "" {
			logf("%s", line)
		}
		return
	}
	cached, finish := begin(ctx)
	if finish == nil {
		return
	}
	var lookupReason, storeReason string
	var keep, response *Reply
	defer func() {
		if finish != nil {
			finish(keep)
		}
		line := stats.Record(time.Now(), lookupReason, storeReason)
		if line != "" {
			logf("%s", line)
		}
		if response != nil {
			WriteResponse(w, r, response.header, response.status, response.body)
		}
	}()
	var guard *validity
	if cached != nil {
		guard = &cached.validity
	}
	lookupReason = s.current(ctx, guard)
	if lookupReason == LookupHit {
		storeReason = StoreReused
		keep, response = cached, cached
		return
	}
	version, err := s.version(ctx)
	if err != nil {
		storeReason = StoreError
		finish(nil)
		finish = nil
		build(w, ctx)
		return
	}
	inputs := NewInputs(false)
	capture := &captureWriter{parent: w, header: make(http.Header)}
	build(capture, WithInputs(ctx, inputs))
	reply := &Reply{validity: validity{version: version, inputs: inputs}, status: capture.status, header: capture.header, body: capture.body.Bytes()}
	storeReason = ReplyStoreReason(reply.status, len(reply.body), MaxResponseBytes, inputs.Incomplete(), ctx.Err() != nil)
	if storeReason == "" {
		after, afterErr := s.version(ctx)
		storeReason = BuildStoreReason(afterErr != nil, afterErr == nil && version == after, inputs.CurrentAt(s.now()))
	}
	if storeReason == StoreKept {
		if tag {
			reply.header.Set("ETag", ETag(reply.body))
		}
		keep = reply
	}
	response = reply
}

// Keep one immutable result per view, independent of the number of filters,
// searches and cursors. History never waits behind a live board read.
type Projection[T any] struct {
	mu       sync.Mutex
	language i18n.Lang
	query    string
	guard    *validity
	value    T
}

func (cache *Projection[T]) Read(ctx context.Context, s Source, query string, build func(context.Context) (T, error)) (T, error) {
	if s.scoped || s.store == nil {
		return build(ctx)
	}
	cache.mu.Lock()
	defer cache.mu.Unlock()
	var zero T
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	lang := i18n.From(ctx)
	if cache.query == query && cache.language == lang && s.current(ctx, cache.guard) == LookupHit {
		return cache.value, nil
	}
	cache.guard, cache.value = nil, zero
	version, err := s.version(ctx)
	if err != nil {
		return build(ctx)
	}
	inputs := NewInputs(false)
	value, err := build(WithInputs(ctx, inputs))
	if err == nil && !inputs.Incomplete() && ctx.Err() == nil {
		after, readErr := s.version(ctx)
		if readErr == nil && version == after && inputs.CurrentAt(s.now()) {
			cache.guard = &validity{version: version, inputs: inputs}
			cache.query, cache.language, cache.value = query, lang, value
		}
	}
	return value, err
}
