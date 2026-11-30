// Package dynamic retains generic source geometry and prepares transactional
// replacement snapshots. It owns no engine workers, ticks, entities, or disk IO.
package dynamic

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"

	navmesh "github.com/demiurgos-hub/navmesh-go"
	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/geom"
)

var (
	// ErrSuperseded means desired geometry or the base generation changed.
	ErrSuperseded = errors.New("dynamic: candidate superseded")
	// ErrBusy means an existing preparation or retained generation fills capacity.
	ErrBusy = errors.New("dynamic: build/snapshot capacity exhausted")
)

// State describes an update lifecycle independently of its committed mesh.
type State string

const (
	Pending    State = "pending"
	Building   State = "building"
	Prepared   State = "prepared"
	Committed  State = "committed"
	Failed     State = "failed"
	Superseded State = "superseded"
	Cancelled  State = "cancelled"
)

// Update identifies a desired-state revision and its current status.
type Update struct {
	Revision uint64
	State    State
	Dirty    []artifact.TileKey
	Err      error
}

// Changes updates independent source objects. Empty IDs and missing removals
// are rejected; removing an object never removes its shared asset or terrain.
// Revision zero requests automatic increment; explicit revisions must advance
// when behavior changes. Repeating an unchanged object is idempotent.
type Changes = geom.Changes

// World is a concurrency-safe desired-state registry and snapshot publisher.
// Call Prepare on a host-owned background worker, Commit on its publication
// thread, and Acquire for concurrent readers. No background work is implicit.
// Desired geometry retains its canonical assets, their lazily built spatial
// indexes and each placement's resolved summary, and shares all of them between
// successive desired states, so Apply and Prepare cost time in proportion to a
// change. This increases retained source memory; runtime snapshots and leases
// do not retain that source cache.
type World struct {
	mu          sync.Mutex
	config      bake.Config
	revision    uint64
	current     *navmesh.Snapshot
	dirty       map[artifact.TileKey]bool
	state       State
	lastError   error
	building    bool
	prepared    *Candidate
	leases      map[*navmesh.Snapshot]int
	retired     map[*navmesh.Snapshot]map[artifact.TileKey]bool
	unavailable map[artifact.TileKey]bool
	safety      atomic.Pointer[Safety]
	safetyToken uint64
	// geometry is the immutable desired source; Apply replaces it whole.
	geometry *bake.PreparedSource
}

// ownedScene copies the containers whose elements receive revisions; the
// prepared source then copies every retained array.
func ownedScene(scene geom.Scene) (geom.Scene, error) {
	scene.Instances = append([]geom.Instance(nil), scene.Instances...)
	scene.Volumes = append([]geom.Volume(nil), scene.Volumes...)
	scene.Links = append([]geom.Link(nil), scene.Links...)
	changes := Changes{Instances: scene.Instances, Volumes: scene.Volumes, Links: scene.Links}
	return scene, normalizeRevisions(nil, &changes)
}

// New bakes and validates initial source geometry synchronously, on
// config.Workers goroutines when that is above one. The count stays with the
// world for later builds; SetWorkers changes it.
func New(ctx context.Context, scene geom.Scene, config bake.Config) (*World, error) {
	scene, err := ownedScene(scene)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("dynamic: nil context")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	geometry, err := bake.PrepareSourceConcurrent(scene, config.Settings.Origin, config.Strict, config.Workers)
	if err != nil {
		return nil, err
	}
	r, err := geometry.BuildTiles(ctx, config, nil)
	if err != nil {
		return nil, err
	}
	snapshot, err := navmesh.NewSnapshot(r.Bundle)
	if err != nil {
		return nil, err
	}
	return &World{geometry: geometry, config: config, revision: snapshot.Revision(), current: snapshot, dirty: map[artifact.TileKey]bool{}, state: Committed, leases: map[*navmesh.Snapshot]int{}, unavailable: map[artifact.TileKey]bool{}}, nil
}

// Adopt publishes a previously baked bundle for source geometry without baking
// or resolving it. Source and settings fingerprints, world identity, revision,
// profile and settings must match, and the bundle must cover every configured
// column once. The bundle's resolved fingerprint is trusted: resolution can
// differ across module revisions, Go toolchains and architectures, so key
// persisted bundles by all three, or call VerifySource. Later changes resolve
// only the placements they touch.
func Adopt(ctx context.Context, scene geom.Scene, config bake.Config, bundle artifact.Bundle) (*World, error) {
	scene, err := ownedScene(scene)
	if err != nil {
		return nil, err
	}
	if ctx == nil {
		return nil, errors.New("dynamic: nil context")
	}
	if err := config.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	geometry, err := bake.PrepareAdoptedSource(scene, config.Settings.Origin, config.Strict, bundle.ResolvedFingerprint)
	if err != nil {
		return nil, err
	}
	settings, err := config.Fingerprint()
	if err != nil {
		return nil, err
	}
	if bundle.SourceFingerprint != geometry.SourceFingerprint() || bundle.SettingsFingerprint != settings {
		return nil, errors.New("dynamic: adopted bundle was baked from different source geometry or settings")
	}
	if bundle.WorldID != config.WorldID || bundle.Revision != config.Revision || bundle.Profile != config.Profile || bundle.Settings != config.Settings {
		return nil, errors.New("dynamic: adopted bundle identity differs from the configuration")
	}
	keys, err := bake.TileKeys(config)
	if err != nil {
		return nil, err
	}
	columns := make(map[artifact.TileKey]bool, len(keys))
	for _, key := range keys {
		columns[key] = true
	}
	for _, tile := range bundle.Tiles {
		if !columns[tile.Key] || tile.Revision != config.Revision {
			return nil, fmt.Errorf("dynamic: adopted bundle has a duplicate, foreign or stale column %v", tile.Key)
		}
		delete(columns, tile.Key)
	}
	if len(columns) != 0 {
		return nil, errors.New("dynamic: adopted bundle does not cover every configured column")
	}
	snapshot, err := navmesh.NewSnapshot(bundle)
	if err != nil {
		return nil, err
	}
	return &World{geometry: geometry, config: config, revision: snapshot.Revision(), current: snapshot, dirty: map[artifact.TileKey]bool{}, state: Committed, leases: map[*navmesh.Snapshot]int{}, unavailable: map[artifact.TileKey]bool{}}, nil
}

// VerifySource resolves every placement of the desired source and recomputes
// its resolved fingerprint, which Adopt took from the bundle on trust. If they
// differ, the published tiles were baked from other geometry: every column
// becomes dirty and the next Prepare rebakes the region from source. It
// resolves the whole scene, so run it on a background worker; a concurrent
// desired-state edit returns ErrSuperseded.
func (w *World) VerifySource(ctx context.Context) error {
	if ctx == nil {
		return errors.New("dynamic: nil context")
	}
	w.mu.Lock()
	geometry := w.geometry
	w.mu.Unlock()
	verified, err := geometry.Verified(ctx)
	if err != nil || verified == geometry {
		return err
	}
	keys, err := bake.TileKeys(w.config)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.geometry != geometry {
		return ErrSuperseded
	}
	if w.revision == ^uint64(0) {
		return errors.New("dynamic: revision exhausted")
	}
	for _, key := range keys {
		w.dirty[key] = true
	}
	w.geometry = verified
	w.revision++
	w.prepared = nil
	w.invalidateSafetyLocked()
	w.state = Pending
	return nil
}

// SetWorkers sets how many goroutines later Prepare calls bake on, as
// bake.Config.Workers does for New; zero or one bakes on the calling goroutine.
// A build in progress keeps the count it started with. A host can bake a world
// on every processor before its tick starts and rebuild on fewer afterwards.
func (w *World) SetWorkers(n int) error {
	if n < 0 {
		return errors.New("dynamic: negative worker count")
	}
	w.mu.Lock()
	w.config.Workers = n
	w.mu.Unlock()
	return nil
}

// Snapshot returns the immutable current snapshot. Managed hosts should Acquire
// a lease instead so retention limits account for their long-running readers.
func (w *World) Snapshot() *navmesh.Snapshot { w.mu.Lock(); defer w.mu.Unlock(); return w.current }

// Pending is a coherent constant-time readiness check. It does not copy/sort
// dirty tiles or source geometry, and is suitable for a host's tick hot path.
func (w *World) Pending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.revision != w.current.Revision()
}

// Status returns a copied update status, including quarantined dirty columns.
func (w *World) Status() Update {
	w.mu.Lock()
	u := Update{w.revision, w.state, keySlice(w.dirty), w.lastError}
	w.mu.Unlock()
	sortKeys(u.Dirty)
	return u
}

// Desired returns a deep copy for checkpointing; runtime references are omitted.
func (w *World) Desired() (geom.Scene, bake.Config, uint64) {
	w.mu.Lock()
	c := w.config
	c.Revision = w.revision
	geometry, revision := w.geometry, w.revision
	w.mu.Unlock()
	return geometry.Scene().Source().Clone(), c, revision
}

// Apply validates a desired-state mutation before accepting it. Failed builds
// retain these sources and dirty columns for an explicit retry. Only the
// changed elements are validated and resolved, against the retained source:
// the cost follows the geometry of the changed objects, so run changes to large
// assets off the tick. It never holds the publication lock during geometry
// resolution. Concurrent desired-state edits may return ErrSuperseded and
// should be recaptured/retried.
func (w *World) Apply(ch Changes) (Update, error) {
	w.mu.Lock()
	previous, config, revision := w.geometry, w.config, w.revision
	w.mu.Unlock()
	// Revisions are assigned on private copies of the incoming elements; the
	// prepared source then copies every array it retains.
	ch.Instances = append([]geom.Instance(nil), ch.Instances...)
	ch.Volumes = append([]geom.Volume(nil), ch.Volumes...)
	ch.Links = append([]geom.Link(nil), ch.Links...)
	if err := normalizeRevisions(previous.Scene(), &ch); err != nil {
		return Update{}, err
	}
	geometry, summary, err := previous.Update(ch)
	if err != nil {
		return Update{}, err
	}
	if previous.SourceFingerprint() == geometry.SourceFingerprint() {
		w.mu.Lock()
		if w.revision != revision {
			w.mu.Unlock()
			return Update{}, ErrSuperseded
		}
		u := Update{w.revision, w.state, keySlice(w.dirty), w.lastError}
		w.mu.Unlock()
		sortKeys(u.Dirty)
		return u, nil
	}
	if revision == ^uint64(0) {
		return Update{}, errors.New("dynamic: revision exhausted")
	}
	boxes := changedSourceBounds(summary, config.Settings.Origin, config.Settings.Bounds, config.Profile.Height)
	dirty := make([]artifact.TileKey, 0)
	if len(boxes) > 0 {
		keys, err := bake.TileKeys(config)
		if err != nil {
			return Update{}, err
		}
		for _, key := range keys {
			tile := bake.TileBounds(config, key)
			for _, box := range boxes {
				if tile.Intersects(box) {
					dirty = append(dirty, key)
					break
				}
			}
		}
	}
	w.mu.Lock()
	if w.revision != revision {
		w.mu.Unlock()
		return Update{}, ErrSuperseded
	}
	for _, key := range dirty {
		w.dirty[key] = true
	}
	w.geometry = geometry
	w.revision++
	w.invalidateSafetyLocked()
	w.state = Pending
	w.lastError = nil
	if w.prepared != nil {
		w.prepared = nil
	}
	u := Update{w.revision, w.state, keySlice(w.dirty), nil}
	w.mu.Unlock()
	sortKeys(u.Dirty)
	return u, nil
}
func sortedKeys(m map[artifact.TileKey]bool) []artifact.TileKey {
	out := keySlice(m)
	sortKeys(out)
	return out
}
func keySlice(m map[artifact.TileKey]bool) []artifact.TileKey {
	out := make([]artifact.TileKey, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
func sortKeys(out []artifact.TileKey) {
	sort.Slice(out, func(i, j int) bool {
		if out[i].X != out[j].X {
			return out[i].X < out[j].X
		}
		if out[i].Z != out[j].Z {
			return out[i].Z < out[j].Z
		}
		return out[i].Layer < out[j].Layer
	})
}

// Candidate is a fully assembled replacement tied to its desired/base versions.
// Its fields are private so callers cannot mutate a prepared transaction.
type Candidate struct {
	world          *World
	revision, base uint64
	snapshot       *navmesh.Snapshot
	dirty          []artifact.TileKey
}

// Revision identifies the candidate's captured desired state.
func (c *Candidate) Revision() uint64 {
	if c == nil {
		return 0
	}
	return c.revision
}

// Prepare rebuilds affected tiles and derives the next snapshot from the current
// one, which it never changes: the candidate shares the unchanged tiles and
// holds its own copy of everything it relinks. It does not publish. At most
// three managed generations including staging are permitted; old leased
// snapshots are never modified or freed by publication.
func (w *World) Prepare(ctx context.Context) (*Candidate, error) {
	w.mu.Lock()
	if w.building || w.prepared != nil {
		w.mu.Unlock()
		return nil, ErrBusy
	}
	retained := 1
	for s, n := range w.leases {
		if s != w.current && n > 0 {
			retained++
		}
	}
	if retained >= 3 {
		w.mu.Unlock()
		return nil, ErrBusy
	}
	// Source captures are immutable: Apply replaces the whole prepared source.
	cfg, revision, base, geometry := w.config, w.revision, w.current, w.geometry
	keys := keySlice(w.dirty)
	unavailable := keySlice(w.unavailable)
	cfg.Revision = revision
	w.building = true
	w.state = Building
	w.mu.Unlock()
	sortKeys(keys)
	fail := func(err error) (*Candidate, error) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.building = false
		if w.revision == revision {
			w.state = Failed
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				w.state = Cancelled
			}
			w.lastError = err
		}
		return nil, err
	}
	if ctx == nil {
		return fail(errors.New("dynamic: nil context"))
	}
	if err := ctx.Err(); err != nil {
		return fail(err)
	}
	var b artifact.Bundle
	if len(keys) > 0 {
		result, e := geometry.BuildTiles(ctx, cfg, keys)
		if e != nil {
			return fail(e)
		}
		b = result.Bundle
	} else {
		fingerprint, err := cfg.Fingerprint()
		if err != nil {
			return fail(err)
		}
		b = artifact.Bundle{WorldID: cfg.WorldID, Profile: cfg.Profile, Settings: cfg.Settings,
			SourceFingerprint: geometry.SourceFingerprint(), ResolvedFingerprint: geometry.ResolvedFingerprint(),
			SettingsFingerprint: fingerprint, Links: geometry.Links()}
	}
	b.Revision = revision
	snapshot, err := base.RebuildColumns(b, keys, unavailable)
	if err != nil {
		return fail(err)
	}
	if err = ctx.Err(); err != nil {
		return fail(err)
	}
	c := &Candidate{w, revision, base.Revision(), snapshot, keys}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.building = false
	if w.revision != revision || w.current != base {
		return nil, ErrSuperseded
	}
	w.prepared = c
	w.state = Prepared
	return c, nil
}

// Commit atomically publishes a prepared candidate if all captured revisions
// remain current. Changed columns stay quarantined until every managed lease
// on a generation predating those changes is released. This performs no baking,
// mesh assembly, or disk IO.
func (w *World) Commit(c *Candidate) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if c == nil || c.world != w || w.prepared != c || c.revision != w.revision || c.base != w.current.Revision() {
		return ErrSuperseded
	}
	old := w.current
	w.protectRetiredLocked(c.dirty)
	w.current = c.snapshot
	w.prepared = nil
	w.dirty = map[artifact.TileKey]bool{}
	w.invalidateSafetyLocked()
	w.state = Committed
	w.lastError = nil
	if w.leases[old] == 0 {
		delete(w.leases, old)
	}
	return nil
}

// Discard releases a prepared candidate without dropping pending geometry.
func (w *World) Discard(c *Candidate) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.prepared == c {
		w.prepared = nil
		w.state = Pending
	}
}

// SetLoaded changes streaming intent. Reload rebuilds from retained sources;
// unload is published through the same transaction as geometry changes.
func (w *World) SetLoaded(keys []artifact.TileKey, loaded bool) (Update, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	valid, err := bake.TileKeys(w.config)
	if err != nil {
		return Update{}, err
	}
	set := map[artifact.TileKey]bool{}
	for _, k := range valid {
		set[k] = true
	}
	for _, k := range keys {
		if !set[k] {
			return Update{}, fmt.Errorf("dynamic: unknown tile %v", k)
		}
	}
	if w.revision == ^uint64(0) {
		return Update{}, errors.New("dynamic: revision exhausted")
	}
	for _, k := range keys {
		if loaded {
			delete(w.unavailable, k)
		} else {
			w.unavailable[k] = true
		}
		w.dirty[k] = true
	}
	w.revision++
	w.prepared = nil
	w.invalidateSafetyLocked()
	w.state = Pending
	return Update{w.revision, w.state, sortedKeys(w.dirty), nil}, nil
}

// Lease retains a managed snapshot until Release. Do not retain its query or
// surfaces after release. Release is concurrency-safe and idempotent.
type Lease struct {
	Snapshot *navmesh.Snapshot
	world    *World
	once     sync.Once
}

// Acquire retains the current committed snapshot.
func (w *World) Acquire() *Lease {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.leases[w.current]++
	return &Lease{Snapshot: w.current, world: w}
}

// Release ends the reader's retention period.
func (l *Lease) Release() {
	if l == nil {
		return
	}
	l.once.Do(func() {
		w := l.world
		w.mu.Lock()
		defer w.mu.Unlock()
		w.leases[l.Snapshot]--
		if w.leases[l.Snapshot] == 0 {
			delete(w.leases, l.Snapshot)
			if l.Snapshot != w.current || len(w.retired[l.Snapshot]) != 0 {
				delete(w.retired, l.Snapshot)
				// Scope membership changes even when an identical publication
				// retired this identity without adding quarantine columns.
				w.invalidateSafetyLocked()
			}
		}
	})
}
