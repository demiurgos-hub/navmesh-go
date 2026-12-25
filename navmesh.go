// Package navmesh provides checked queries over immutable, pure-Go navigation
// snapshots. Query objects are exclusively owned; snapshots may be shared.
package navmesh

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync/atomic"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/detour"
	"github.com/demiurgos-hub/navmesh-go/geom"
)

// Vec3 is a Y-up position in meters.
type Vec3 = geom.Vec3

// Code distinguishes semantic query outcomes and limiting conditions.
type Code uint8

const (
	Complete Code = iota
	Partial
	Unreachable
	NoSurface
	InvalidInput
	Unloaded
	Cancelled
	ResourceExhausted
	Stale
	Ambiguous
	Failed
	NotReady
)

// Status keeps the result separate from a limiting cause. Partial routes may
// carry ResourceExhausted or Unloaded as their Reason.
type Status struct {
	Code   Code
	Reason Code
	Err    error
}

func failure(c Code, msg string) Status { return Status{Code: c, Reason: c, Err: errors.New(msg)} }

// Surface is an immutable location qualified by its originating snapshot.
// Its zero value is invalid. It must never be persisted as a world identity.
type Surface struct {
	snapshot *Snapshot
	ref      detour.DtPolyRef
	position Vec3
}

// Position returns the projected world position.
func (s Surface) Position() Vec3 { return s.position }

// Revision returns the originating snapshot revision.
func (s Surface) Revision() uint64 {
	if s.snapshot == nil {
		return 0
	}
	return s.snapshot.Revision()
}

// Valid reports whether this is a nonzero surface handle.
func (s Surface) Valid() bool { return s.snapshot != nil && s.ref != 0 }

// SamePolygon reports exact support identity within one immutable snapshot.
// Both handles must be valid and have finite positions. It does not select a
// floor, compare world proximity, or equate references from different snapshots.
func (s Surface) SamePolygon(other Surface) bool {
	return s.Valid() && other.Valid() && s.position.Finite() && other.position.Finite() && s.snapshot == other.snapshot && s.ref == other.ref
}

// Filter is copied into query-owned Detour state. Zero IncludeFlags means all.
type Filter struct {
	IncludeFlags, ExcludeFlags uint16
	AreaCosts                  [64]float32
}

// Limits bounds a query's node pool and result arrays.
type Limits struct{ Nodes, PathPolygons, Corners, Candidates int }

// DefaultLimits returns bounded query defaults.
func DefaultLimits() Limits { return Limits{4096, 2048, 512, 4096} }

// ProjectionOptions specifies bounded snapping. Hint preserves floor identity
// if it is valid and inside all bounds. Without one, equally near surfaces are
// ambiguous only if their heights differ by more than the MaxClimb the mesh was
// baked with. Closer ones are pieces of one floor, as at a tile border, and the
// highest is selected; equal heights go to the lowest tile X, Z, layer and then
// polygon index. The choice does not depend on the order polygons are visited.
type ProjectionOptions struct {
	Horizontal, Up, Down float64
	Hint                 Surface
}

// ProjectionResult contains an optional projected surface.
type ProjectionResult struct {
	Status
	Surface Surface
}

// TileRevision is a route dependency.
type TileRevision struct {
	Key      artifact.TileKey
	Revision uint64
}

// Traversal describes the directed use of an authored link.
type Traversal struct {
	ID       string
	From, To Vec3
	Reverse  bool
}

// Corner is a straight-path target; Link requires host-controlled traversal.
// Ground endpoints retain their selected surface height. Intermediate corners
// follow polygon portals; authored traversal anchors retain their own positions.
type Corner struct {
	Position Vec3
	Link     *Traversal
}

// Path is an immutable polygon corridor with copied public views.
type Path struct {
	status     Status
	snapshot   *Snapshot
	refs       []detour.DtPolyRef
	corners    []Corner
	tiles      []TileRevision
	start, end Surface
}

// Corners returns a deep copy of steering targets.
func (p *Path) Corners() []Corner {
	return p.AppendCorners(nil)
}

// AppendCorners appends independently owned steering targets to dst. It reuses
// dst's capacity, but link pointers are copied so callers cannot mutate the path.
func (p *Path) AppendCorners(dst []Corner) []Corner {
	if p != nil {
		first := len(dst)
		dst = append(dst, p.corners...)
		for i := first; i < len(dst); i++ {
			if dst[i].Link != nil {
				link := *dst[i].Link
				dst[i].Link = &link
			}
		}
	}
	return dst
}

// CornerCount returns the number of steering targets, or zero for a nil path.
func (p *Path) CornerCount() int {
	if p == nil {
		return 0
	}
	return len(p.corners)
}

// CornerAt returns an independently owned target, or false for an invalid index.
// Use CornerValueAt to inspect links without allocating a copied link pointer.
func (p *Path) CornerAt(index int) (Corner, bool) {
	if p == nil || index < 0 || index >= len(p.corners) {
		return Corner{}, false
	}
	c := p.corners[index]
	if c.Link != nil {
		link := *c.Link
		c.Link = &link
	}
	return c, true
}

// CornerValueAt returns a target and its optional traversal entirely by value.
// The third return value reports a traversal; the fourth reports a valid index.
func (p *Path) CornerValueAt(index int) (Vec3, Traversal, bool, bool) {
	if p == nil || index < 0 || index >= len(p.corners) {
		return Vec3{}, Traversal{}, false, false
	}
	c := p.corners[index]
	if c.Link != nil {
		return c.Position, *c.Link, true, true
	}
	return c.Position, Traversal{}, false, true
}

// Tiles returns a copy of dependency revisions.
func (p *Path) Tiles() []TileRevision {
	return p.AppendTiles(nil)
}

// AppendTiles appends dependency revisions to dst, reusing its capacity.
func (p *Path) AppendTiles(dst []TileRevision) []TileRevision {
	if p != nil {
		dst = append(dst, p.tiles...)
	}
	return dst
}

// TileCount returns the number of dependency revisions, or zero for a nil path.
func (p *Path) TileCount() int {
	if p == nil {
		return 0
	}
	return len(p.tiles)
}

// TileAt returns a dependency revision by value, or false for an invalid index.
func (p *Path) TileAt(index int) (TileRevision, bool) {
	if p == nil || index < 0 || index >= len(p.tiles) {
		return TileRevision{}, false
	}
	return p.tiles[index], true
}

// End returns the reachable endpoint, which may differ from the requested goal.
func (p *Path) End() Surface {
	if p == nil {
		return Surface{}
	}
	return p.end
}

// PathResult returns a complete or useful start-side partial path.
type PathResult struct {
	Status
	Path *Path
}

// MoveResult returns the constrained position and visited surface references.
type MoveResult struct {
	Status
	Surface Surface
	Visited []Surface
	Normal  Vec3
}

// HeightResult returns a surface-qualified world height.
type HeightResult struct {
	Status
	Height float64
}

// RaycastResult reports a walkability ray, not general three-dimensional collision.
type RaycastResult struct {
	Status
	Hit              bool
	Position, Normal Vec3
	Fraction         float64
}

// Snapshot is an immutable runtime mesh with its construction data. A snapshot
// made by RebuildColumns shares the arrays of unchanged tiles with its base; no
// snapshot's mesh changes after it is returned.
type Snapshot struct {
	identity *snapshotIdentity
	mesh     *detour.DtNavMesh
	// bundle holds the metadata and links; source holds the construction tiles
	// in key order. A tile is immutable and may be shared with other snapshots.
	bundle       artifact.Bundle
	source       []*artifact.Tile
	tiles        map[artifact.TileKey]uint64
	links        map[uint32]geom.Link
	dependencies []surfaceTileDependency
	incomplete   bool
	// local holds each runtime tile's region components by slot, regions the
	// label of every component, 0 for none, and open the regions that touch
	// unloaded columns. See labelRegions.
	local   []*tileRegions
	regions []uint32
	open    []bool
	// What a rebuild needs from the unchanged tiles without visiting them: their
	// share of the portable limits, the number of loaded columns, and the keys of
	// the tiles that own off-mesh connections, in tile order.
	usage   artifact.Usage
	columns int
	linked  []artifact.TileKey
}

// NewSnapshot validates and copies a bundle, assembling every tile privately.
// Failure cannot mutate another snapshot or caller-owned data.
func NewSnapshot(b artifact.Bundle) (*Snapshot, error) {
	b, err := b.Clone()
	if err != nil {
		return nil, err
	}
	return assembleSnapshot(b)
}

// assembleSnapshot takes canonical, validated construction data sorted by tile
// key. Nested arrays must be privately owned or immutable data shared from
// another snapshot. Every runtime tile is built and linked here.
func assembleSnapshot(b artifact.Bundle) (*Snapshot, error) {
	if b.Revision == 0 {
		b.Revision = 1
	}
	s := &Snapshot{identity: &snapshotIdentity{}, bundle: b, mesh: detour.DtAllocNavMesh(), tiles: make(map[artifact.TileKey]uint64, len(b.Tiles)), links: linkMap(b.Links)}
	maxPolys := uint32(1)
	for i := range b.Tiles {
		t := &b.Tiles[i]
		n := uint32(t.Parameters.PolyCount + t.Parameters.OffMeshConCount)
		if n > maxPolys {
			maxPolys = n
		}
		s.tiles[t.Key] = t.Revision
		s.usage = s.usage.Add(artifact.TileUsage(*t))
		if i == 0 || b.Tiles[i-1].Key.X != t.Key.X || b.Tiles[i-1].Key.Z != t.Key.Z {
			s.columns++
		}
		if !t.Empty && t.Parameters.OffMeshConCount > 0 {
			s.linked = append(s.linked, t.Key)
		}
	}
	n := len(b.Tiles)
	if n == 0 {
		n = 1
	}
	// References keep this layout in every snapshot derived from this one, so
	// polygon indices take every bit the tile slots leave: a tile rebuilt later
	// may hold more polygons than any does now.
	if bits := detour.DtIlog2(detour.DtNextPow2(uint32(n))); bits < 22 {
		room := uint32(1) << (22 - bits)
		if room > 65536 {
			room = 65536
		}
		if room > maxPolys {
			maxPolys = room
		}
	}
	width := float32(b.Settings.CellSize * float64(b.Settings.TileSize))
	status := s.mesh.Init(&detour.DtNavMeshParams{TileWidth: width, TileHeight: width, MaxTiles: uint32(n), MaxPolys: maxPolys})
	if detour.DtStatusFailed(status) {
		return nil, fmt.Errorf("navmesh: tile/reference capacity exceeded (%#x)", status)
	}
	s.dependencies = make([]surfaceTileDependency, n)
	s.local = make([]*tileRegions, n)
	for i := range b.Tiles {
		if err := s.addTile(&b.Tiles[i]); err != nil {
			return nil, err
		}
	}
	s.source = make([]*artifact.Tile, len(b.Tiles))
	for i := range b.Tiles {
		s.source[i] = &b.Tiles[i]
	}
	s.bundle.Tiles = nil
	s.incomplete = s.columns != gridColumns(b.Settings)
	s.index()
	return s, nil
}

// addTile builds and links one runtime tile, which must not be empty space.
func (s *Snapshot) addTile(t *artifact.Tile) error {
	if t.Empty {
		return nil
	}
	p := t.Parameters
	var data []byte
	var size int
	if !detour.DtCreateNavMeshData(&p, &data, &size) {
		return fmt.Errorf("navmesh: invalid construction data for %v", t.Key)
	}
	var tileRef detour.DtTileRef
	if st := s.mesh.AddTile(data, size, detour.DT_TILE_FREE_DATA, 0, &tileRef); detour.DtStatusFailed(st) {
		// AddTile decodes and validates; this only names what it rejected.
		if err := detour.ValidateNavMeshData(data); err != nil {
			return err
		}
		return fmt.Errorf("navmesh: add tile %v: %#x", t.Key, st)
	}
	slot := s.mesh.DecodePolyIdTile(detour.DtPolyRef(tileRef))
	tile := s.mesh.GetTile(int(slot))
	s.dependencies[slot] = surfaceTileDependency{tile: TileRevision{Key: t.Key, Revision: t.Revision}, first: detour.DtPolyRef(tileRef), count: uint32(tile.Header.PolyCount)}
	return nil
}

func linkMap(links []geom.Link) map[uint32]geom.Link {
	m := make(map[uint32]geom.Link, len(links))
	for _, l := range links {
		m[geom.LinkKey(l.ID)] = l
	}
	return m
}

// gridColumns is the number of tile columns the configured bounds cover. Valid
// tiles lie inside them, so a snapshot with fewer loaded columns is incomplete.
func gridColumns(s artifact.Settings) int {
	tw := s.CellSize * float64(s.TileSize)
	x0, x1 := math.Floor((s.Bounds.Min.X-s.Origin.X)/tw), math.Ceil((s.Bounds.Max.X-s.Origin.X)/tw)
	z0, z1 := math.Floor((s.Bounds.Min.Z-s.Origin.Z)/tw), math.Ceil((s.Bounds.Max.Z-s.Origin.Z)/tw)
	if total := (x1 - x0) * (z1 - z0); total >= 0 && total <= 1<<20 {
		return int(total)
	}
	return -1
}

// Revision returns the committed revision of this snapshot.
func (s *Snapshot) Revision() uint64 {
	if s == nil {
		return 0
	}
	return s.bundle.Revision
}

// Profile returns the baked physical profile by value.
func (s *Snapshot) Profile() geom.Profile { return s.bundle.Profile }

// Bundle returns an independent copy suitable for persistence or a new build.
func (s *Snapshot) Bundle() (artifact.Bundle, error) { return s.construction().Clone() }

// construction returns the bundle with its tile list; the tiles' arrays remain
// the snapshot's.
func (s *Snapshot) construction() artifact.Bundle {
	b := s.bundle
	if s.source != nil {
		b.Tiles = make([]artifact.Tile, len(s.source))
		for i, tile := range s.source {
			b.Tiles[i] = *tile
		}
	}
	return b
}

// NewQuery creates an exclusive query for an immutable snapshot. Result arrays
// and search scratch are allocated lazily within l's bounds and reused by
// later calls. Search nodes grow in stable blocks and the open queue grows only
// as needed. Projection and local movement do not allocate the search pool.
// Detour's fixed local traversal and raycast bounds still apply.
func (s *Snapshot) NewQuery(l Limits) (*Query, error) {
	if s == nil {
		return nil, errors.New("navmesh: nil snapshot")
	}
	d := DefaultLimits()
	if l.Nodes == 0 {
		l.Nodes = d.Nodes
	}
	if l.PathPolygons == 0 {
		l.PathPolygons = d.PathPolygons
	}
	if l.Corners == 0 {
		l.Corners = d.Corners
	}
	if l.Candidates == 0 {
		l.Candidates = d.Candidates
	}
	if l.Nodes < 4 || l.Nodes > 65535 || l.PathPolygons < 1 || l.PathPolygons > 65535 || l.Corners < 2 || l.Corners > 65535 || l.Candidates < 1 || l.Candidates > 65535 {
		return nil, errors.New("navmesh: invalid query limits")
	}
	q := &Query{snapshot: s, limits: l, query: detour.DtAllocNavMeshQuery()}
	q.filter.Reset()
	q.defaultCosts = true
	if st := q.query.Init(s.mesh, l.Nodes); detour.DtStatusFailed(st) {
		return nil, fmt.Errorf("navmesh: query init %#x", st)
	}
	return q, nil
}

// Query owns nonconcurrent scratch. Concurrent/reentrant use returns an error.
type Query struct {
	snapshot     *Snapshot
	query        *detour.DtNavMeshQuery
	limits       Limits
	busy         uint32
	filter       detour.DtQueryFilter
	defaultCosts bool
	refs         []detour.DtPolyRef
	nearest      []projectionCandidate
	visited      []detour.DtPolyRef
	merged       []detour.DtPolyRef
	points       []float32
	flags        []detour.DtStraightPathFlags
	cornRefs     []detour.DtPolyRef
	seenTiles    map[artifact.TileKey]struct{}
	tiles        []TileRevision
}

// projectionCandidate is a surface point no farther than the nearest seen so far.
type projectionCandidate struct {
	ref      detour.DtPolyRef
	position Vec3
	distance float64
}

// Scratch never escapes a query call; paths and visited surfaces own their data.
func resizeScratch[T any](p *[]T, n int) []T {
	if cap(*p) < n {
		*p = make([]T, n)
	} else {
		*p = (*p)[:n]
	}
	return *p
}

func (q *Query) begin(ctx context.Context) Status {
	if q == nil || q.snapshot == nil || q.query == nil || ctx == nil {
		return failure(InvalidInput, "navmesh: nil query/context")
	}
	if err := ctx.Err(); err != nil {
		return Status{Code: Cancelled, Reason: Cancelled, Err: err}
	}
	if !atomic.CompareAndSwapUint32(&q.busy, 0, 1) {
		return failure(InvalidInput, "navmesh: query already in use")
	}
	return Status{}
}
func (q *Query) end() { atomic.StoreUint32(&q.busy, 0) }
func (q *Query) valid(s Surface) bool {
	return s.snapshot == q.snapshot && s.ref != 0 && q.snapshot.mesh.IsValidPolyRef(s.ref) && s.position.Finite()
}
func (q *Query) local(v Vec3) [3]float32 {
	o := q.snapshot.bundle.Settings.Origin
	return [3]float32{float32(v.X - o.X), float32(v.Y - o.Y), float32(v.Z - o.Z)}
}

// representable rejects float64 values that overflow the local runtime space.
func (q *Query) representable(v Vec3) bool {
	for _, f := range q.local(v) {
		if math.IsNaN(float64(f)) || math.IsInf(float64(f), 0) {
			return false
		}
	}
	return true
}

func (q *Query) passes(ref detour.DtPolyRef, filter *detour.DtQueryFilter) bool {
	var tile *detour.DtMeshTile
	var poly *detour.DtPoly
	return !detour.DtStatusFailed(q.snapshot.mesh.GetTileAndPolyByRef(ref, &tile, &poly)) && filter.PassFilter(ref, tile, poly)
}
func (q *Query) world(v [3]float32) Vec3 {
	o := q.snapshot.bundle.Settings.Origin
	return Vec3{X: float64(v[0]) + o.X, Y: float64(v[1]) + o.Y, Z: float64(v[2]) + o.Z}
}
func (q *Query) detourFilter(f Filter) (*detour.DtQueryFilter, error) {
	d := &q.filter
	if f.AreaCosts == [64]float32{} {
		if !q.defaultCosts {
			d.Reset()
			q.defaultCosts = true
		}
		include := f.IncludeFlags
		if include == 0 {
			include = 65535
		}
		d.SetIncludeFlags(include)
		d.SetExcludeFlags(f.ExcludeFlags)
		return d, nil
	}
	// An invalid custom filter can return after partially replacing costs.
	// The next default filter must reset that state too.
	q.defaultCosts = false
	include := f.IncludeFlags
	if include == 0 {
		include = 65535
	}
	d.SetIncludeFlags(include)
	d.SetExcludeFlags(f.ExcludeFlags)
	for i, c := range f.AreaCosts {
		if c == 0 {
			c = 1
		}
		if c < 1 || math.IsInf(float64(c), 0) || math.IsNaN(float64(c)) {
			return nil, errors.New("navmesh: costs must be finite and >=1")
		}
		d.SetAreaCost(i, c)
	}
	return d, nil
}
func (q *Query) loaded(p Vec3) bool {
	s := q.snapshot.bundle.Settings
	tw := s.CellSize * float64(s.TileSize)
	x, z := math.Floor((p.X-s.Origin.X)/tw), math.Floor((p.Z-s.Origin.Z)/tw)
	if x < math.MinInt32 || x > math.MaxInt32 || z < math.MinInt32 || z > math.MaxInt32 {
		return false
	}
	_, ok := q.snapshot.tiles[artifact.TileKey{X: int32(x), Z: int32(z)}]
	return ok
}

// Project selects a detail surface within explicit horizontal/up/down bounds.
// Candidate scratch grows lazily up to Limits.Candidates. Exceeding that limit
// fails without selecting a surface from an incomplete candidate set.
func (q *Query) Project(ctx context.Context, p Vec3, o ProjectionOptions, f Filter) ProjectionResult {
	if st := q.begin(ctx); st.Code != Complete {
		return ProjectionResult{Status: st}
	}
	defer q.end()
	if !p.Finite() || !q.representable(p) || !finiteNonnegative(o.Horizontal) || !finiteNonnegative(o.Up) || !finiteNonnegative(o.Down) {
		return ProjectionResult{Status: failure(InvalidInput, "navmesh: invalid projection")}
	}
	filter, err := q.detourFilter(f)
	if err != nil {
		return ProjectionResult{Status: failure(InvalidInput, err.Error())}
	}
	pos := q.local(p)
	within := func(v [3]float32) bool {
		w := q.world(v)
		dx, dz := w.X-p.X, w.Z-p.Z
		return dx*dx+dz*dz <= o.Horizontal*o.Horizontal+1e-12 && w.Y >= p.Y-o.Down-1e-6 && w.Y <= p.Y+o.Up+1e-6
	}
	if o.Hint.Valid() {
		if !q.valid(o.Hint) {
			return ProjectionResult{Status: failure(Stale, "navmesh: stale floor hint")}
		}
		var v [3]float32
		var tile *detour.DtMeshTile
		var poly *detour.DtPoly
		q.snapshot.mesh.GetTileAndPolyByRef(o.Hint.ref, &tile, &poly)
		if filter.PassFilter(o.Hint.ref, tile, poly) && !detour.DtStatusFailed(q.query.ClosestPointOnPoly(o.Hint.ref, pos[:], v[:], nil)) && within(v) {
			return ProjectionResult{Surface: Surface{q.snapshot, o.Hint.ref, q.world(v)}}
		}
	}
	// Clip the search to the fixed dataset bounds before converting to float32.
	// This also bounds Detour's tile enumeration for hostile/accidental radii.
	bounds := q.snapshot.bundle.Settings.Bounds
	lo := Vec3{X: math.Max(bounds.Min.X, p.X-o.Horizontal), Y: math.Max(bounds.Min.Y, p.Y-o.Down), Z: math.Max(bounds.Min.Z, p.Z-o.Horizontal)}
	hi := Vec3{X: math.Min(bounds.Max.X, p.X+o.Horizontal), Y: math.Min(bounds.Max.Y, p.Y+o.Up), Z: math.Min(bounds.Max.Z, p.Z+o.Horizontal)}
	if lo.X > hi.X || lo.Y > hi.Y || lo.Z > hi.Z {
		code := NoSurface
		if !q.loaded(p) {
			code = Unloaded
		}
		return ProjectionResult{Status: failure(code, "navmesh: projection outside dataset")}
	}
	lower, upper := q.local(lo), q.local(hi)
	var center, ext [3]float32
	for i := range center {
		center[i] = lower[i] + (upper[i]-lower[i])*.5
		ext[i] = (upper[i] - lower[i]) * .5
	}
	candidateCapacity := cap(q.refs)
	if candidateCapacity < detour.DT_POLY_QUERY_BATCH_SIZE {
		candidateCapacity = detour.DT_POLY_QUERY_BATCH_SIZE
	}
	if candidateCapacity > q.limits.Candidates {
		candidateCapacity = q.limits.Candidates
	}
	var refs []detour.DtPolyRef
	var n int
	for {
		refs = resizeScratch(&q.refs, candidateCapacity)
		st := q.query.QueryPolygons(center[:], ext[:], filter, refs, &n, len(refs))
		if detour.DtStatusFailed(st) {
			return ProjectionResult{Status: failure(InvalidInput, "navmesh: invalid projection bounds")}
		}
		if !detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL) {
			break
		}
		if candidateCapacity == q.limits.Candidates {
			return ProjectionResult{Status: failure(ResourceExhausted, "navmesh: projection candidate limit")}
		}
		if err := ctx.Err(); err != nil {
			return ProjectionResult{Status: Status{Code: Cancelled, Reason: Cancelled, Err: err}}
		}
		candidateCapacity *= 2
		if candidateCapacity > q.limits.Candidates {
			candidateCapacity = q.limits.Candidates
		}
	}
	best := math.Inf(1)
	// Compare distances in meters: a coordinate ULP is a length, not a squared
	// distance. Applying it to squared distances makes millimeter-away adjacent
	// slope polygons tie with exact support, producing false floor ambiguity.
	tieTolerance := 1e-6
	for _, v := range pos {
		ulp := math.Abs(float64(math.Nextafter32(v, float32(math.Inf(1)))) - float64(v))
		tieTolerance = math.Max(tieTolerance, 8*ulp)
	}
	nearest := q.nearest[:0]
	for _, ref := range refs[:n] {
		if err := ctx.Err(); err != nil {
			return ProjectionResult{Status: Status{Code: Cancelled, Reason: Cancelled, Err: err}}
		}
		var v [3]float32
		if detour.DtStatusFailed(q.query.ClosestPointOnPoly(ref, pos[:], v[:], nil)) || !within(v) {
			continue
		}
		w := q.world(v)
		dist := math.Sqrt(distance2(w, p))
		if dist < best-tieTolerance {
			nearest = nearest[:0]
		}
		best = math.Min(best, dist)
		if dist <= best+tieTolerance {
			nearest = append(nearest, projectionCandidate{ref, w, dist})
		}
	}
	q.nearest = nearest
	// Resolve ties only against the final best distance. Doing so while scanning
	// would make the result depend on candidate order.
	var chosen Surface
	lowest := math.Inf(1)
	for _, c := range nearest {
		if c.distance > best+tieTolerance {
			continue
		}
		lowest = math.Min(lowest, c.position.Y)
		if !chosen.Valid() || c.position.Y > chosen.position.Y || c.position.Y == chosen.position.Y && q.polygonBefore(c.ref, chosen.ref) {
			chosen = Surface{q.snapshot, c.ref, c.position}
		}
	}
	if chosen.Valid() && chosen.position.Y-lowest > q.snapshot.bundle.Profile.MaxClimb+tieTolerance {
		return ProjectionResult{Status: failure(Ambiguous, "navmesh: equally near stacked surfaces; supply a floor hint")}
	}
	if !chosen.Valid() {
		code := NoSurface
		if !q.loaded(p) {
			code = Unloaded
		}
		return ProjectionResult{Status: failure(code, "navmesh: no surface within projection bounds")}
	}
	return ProjectionResult{Surface: chosen}
}

// polygonBefore orders valid polygons by tile key and index. Reference values
// also encode tile slots, which depend on how the snapshot was assembled.
func (q *Query) polygonBefore(a, b detour.DtPolyRef) bool {
	var ta, tb *detour.DtMeshTile
	var pa, pb *detour.DtPoly
	q.snapshot.mesh.GetTileAndPolyByRef(a, &ta, &pa)
	q.snapshot.mesh.GetTileAndPolyByRef(b, &tb, &pb)
	if ta.Header.X != tb.Header.X {
		return ta.Header.X < tb.Header.X
	}
	if ta.Header.Y != tb.Header.Y {
		return ta.Header.Y < tb.Header.Y
	}
	if ta.Header.Layer != tb.Header.Layer {
		return ta.Header.Layer < tb.Header.Layer
	}
	return q.snapshot.mesh.DecodePolyIdPoly(a) < q.snapshot.mesh.DecodePolyIdPoly(b)
}

func finiteNonnegative(v float64) bool { return v >= 0 && !math.IsInf(v, 0) && !math.IsNaN(v) }

// FindPath runs a sliced search with cancellation between at most 512 expansions.
// Extraction scratch is bounded by visited nodes and Limits.PathPolygons;
// returned paths own their corridor and remain independent of later queries.
func (q *Query) FindPath(ctx context.Context, start, end Surface, f Filter) PathResult {
	if st := q.begin(ctx); st.Code != Complete {
		return PathResult{Status: st}
	}
	defer q.end()
	if !q.valid(start) || !q.valid(end) {
		return PathResult{Status: failure(Stale, "navmesh: invalid or stale path endpoint")}
	}
	filter, err := q.detourFilter(f)
	if err != nil {
		return PathResult{Status: failure(InvalidInput, err.Error())}
	}
	a, b := q.local(start.position), q.local(end.position)
	if !q.passes(start.ref, filter) || !q.passes(end.ref, filter) {
		return PathResult{Status: failure(Unreachable, "navmesh: endpoint excluded by filter")}
	}
	st := q.query.InitSlicedFindPath(start.ref, end.ref, a[:], b[:], filter, 0)
	for detour.DtStatusInProgress(st) {
		if err := ctx.Err(); err != nil {
			return PathResult{Status: Status{Code: Cancelled, Reason: Cancelled, Err: err}}
		}
		st = q.query.UpdateSlicedFindPath(512, nil)
	}
	if detour.DtStatusFailed(st) {
		return PathResult{Status: failure(Failed, "navmesh: path search failed")}
	}
	// With ordinary (non-any-angle) search, each output polygon belongs to a
	// visited node. Bound extraction by actual search work without rerunning it.
	pathCapacity := 1
	if start.ref != end.ref {
		pathCapacity = int(q.query.GetNodePool().GetNodeCount())
		if pathCapacity > q.limits.PathPolygons {
			pathCapacity = q.limits.PathPolygons
		}
	}
	refs := resizeScratch(&q.refs, pathCapacity)
	var n int
	st = q.query.FinalizeSlicedFindPath(refs, &n, len(refs))
	if detour.DtStatusFailed(st) || n == 0 {
		return PathResult{Status: failure(Unreachable, "navmesh: destination unreachable")}
	}
	refs = refs[:n]
	status := Status{}
	limited := detour.DtStatusDetail(st, detour.DT_OUT_OF_NODES|detour.DT_BUFFER_TOO_SMALL)
	if refs[n-1] != end.ref || detour.DtStatusDetail(st, detour.DT_PARTIAL_RESULT) || limited {
		status.Code = Partial
		if limited {
			status.Reason = ResourceExhausted
		} else if q.snapshot.incomplete {
			status.Reason = Unloaded
		} else {
			status.Reason = Unreachable
		}
		if detour.DtStatusFailed(q.query.ClosestPointOnPoly(refs[n-1], b[:], b[:], nil)) {
			return PathResult{Status: failure(Failed, "navmesh: partial endpoint clamp failed")}
		}
	}
	return q.pathFromRefs(start, refs, b, status)
}

func (q *Query) pathFromRefs(start Surface, refs []detour.DtPolyRef, b [3]float32, status Status) PathResult {
	a := q.local(start.position)
	n := len(refs)
	// Each polygon contributes at most its portal endpoints; reserve extra
	// endpoints for split ground funnels around explicit off-mesh traversal.
	cornerLimit := 2*n + 2
	if cornerLimit > q.limits.Corners {
		cornerLimit = q.limits.Corners
	}
	points := resizeScratch(&q.points, cornerLimit*3)
	flags := resizeScratch(&q.flags, cornerLimit)
	cornRefs := resizeScratch(&q.cornRefs, cornerLimit)
	st, count := q.straightPath(a, b, refs, points, flags, cornRefs)
	if detour.DtStatusFailed(st) {
		return PathResult{Status: failure(Failed, "navmesh: straight path failed")}
	}
	if detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL) {
		status.Code = Partial
		status.Reason = ResourceExhausted
	}
	p := &Path{status: status, snapshot: q.snapshot, refs: append([]detour.DtPolyRef(nil), refs...), corners: make([]Corner, count), start: start, end: Surface{q.snapshot, refs[n-1], q.world(b)}}
	if q.seenTiles == nil {
		q.seenTiles = make(map[artifact.TileKey]struct{})
	}
	for key := range q.seenTiles {
		delete(q.seenTiles, key)
	}
	tiles := resizeScratch(&q.tiles, n)[:0]
	startGround, endGround := false, false
	for i, ref := range refs {
		var tile *detour.DtMeshTile
		var poly *detour.DtPoly
		q.snapshot.mesh.GetTileAndPolyByRef(ref, &tile, &poly)
		if i == 0 {
			startGround = ref == start.ref && poly.GetType() == detour.DT_POLYTYPE_GROUND
		}
		if i == n-1 {
			endGround = poly.GetType() == detour.DT_POLYTYPE_GROUND
		}
		k := artifact.TileKey{X: tile.Header.X, Z: tile.Header.Y, Layer: tile.Header.Layer}
		if _, seen := q.seenTiles[k]; !seen {
			tiles = append(tiles, TileRevision{k, q.snapshot.tiles[k]})
			q.seenTiles[k] = struct{}{}
		}
	}
	p.tiles = append([]TileRevision(nil), tiles...)
	for i := 0; i < count; i++ {
		c := Corner{Position: q.world([3]float32{points[i*3], points[i*3+1], points[i*3+2]})}
		// Detour clamps boundary points to coarse polygon-edge heights, which
		// can differ from the selected detail surface at identical XZ. Restore
		// only global ground endpoints, never split traversal anchors or a
		// truncated funnel endpoint; the kernel's boundary behavior stays intact.
		if flags[i]&detour.DT_STRAIGHTPATH_OFFMESH_CONNECTION == 0 {
			if i == 0 && startGround && flags[i]&detour.DT_STRAIGHTPATH_START != 0 && points[i*3] == a[0] && points[i*3+2] == a[2] {
				c.Position.Y = start.position.Y
			}
			if i == count-1 && endGround && flags[i]&detour.DT_STRAIGHTPATH_END != 0 && !detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL|detour.DT_PARTIAL_RESULT) && points[i*3] == b[0] && points[i*3+2] == b[2] {
				c.Position.Y = p.end.position.Y
			}
		}
		if flags[i]&detour.DT_STRAIGHTPATH_OFFMESH_CONNECTION != 0 {
			ref := cornRefs[i]
			con := q.snapshot.mesh.GetOffMeshConnectionByRef(ref)
			if con != nil {
				l := q.snapshot.links[con.UserId]
				var prev detour.DtPolyRef
				for j, r := range refs {
					if r == ref && j > 0 {
						prev = refs[j-1]
						break
					}
				}
				var from, to [3]float32
				if !detour.DtStatusFailed(q.snapshot.mesh.GetOffMeshConnectionPolyEndPoints(prev, ref, from[:], to[:])) {
					fw, tw := q.world(from), q.world(to)
					c.Link = &Traversal{ID: l.ID, From: fw, To: tw, Reverse: distance2(fw, l.End) < distance2(fw, l.Start)}
				}
			}
		}
		p.corners[i] = c
	}
	if detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL) && count > 0 {
		ref := cornRefs[count-1]
		if ref != 0 {
			p.end = Surface{q.snapshot, ref, p.corners[count-1].Position}
		}
	}
	return PathResult{status, p}
}
func distance2(a, b Vec3) float64 {
	return (a.X-b.X)*(a.X-b.X) + (a.Y-b.Y)*(a.Y-b.Y) + (a.Z-b.Z)*(a.Z-b.Z)
}

// Move constrains one local displacement; large movements should be subdivided
// by the host. It never teleports to another floor by nearest-surface search.
func (q *Query) Move(ctx context.Context, start Surface, target Vec3, f Filter) MoveResult {
	return q.move(ctx, start, target, f, true)
}

// MoveWithoutVisited constrains a local displacement with the same surface,
// normal, and status as Move, but omits the independently allocated Visited list.
// Strictly interior movement within one ground polygon needs no traversal
// scratch; other movement reuses bounded scratch. Visited is always nil.
func (q *Query) MoveWithoutVisited(ctx context.Context, start Surface, target Vec3, f Filter) MoveResult {
	return q.move(ctx, start, target, f, false)
}

func (q *Query) move(ctx context.Context, start Surface, target Vec3, f Filter, includeVisited bool) MoveResult {
	if st := q.begin(ctx); st.Code != Complete {
		return MoveResult{Status: st}
	}
	defer q.end()
	if !q.valid(start) {
		return MoveResult{Status: failure(Stale, "navmesh: stale movement surface")}
	}
	if !target.Finite() || !q.representable(target) {
		return MoveResult{Status: failure(InvalidInput, "navmesh: invalid movement target")}
	}
	filter, err := q.detourFilter(f)
	if err != nil {
		return MoveResult{Status: failure(InvalidInput, err.Error())}
	}
	a, b := q.local(start.position), q.local(target)
	var tile *detour.DtMeshTile
	var poly *detour.DtPoly
	if detour.DtStatusFailed(q.snapshot.mesh.GetTileAndPolyByRef(start.ref, &tile, &poly)) || !filter.PassFilter(start.ref, tile, poly) {
		return MoveResult{Status: failure(NoSurface, "navmesh: starting surface excluded by filter")}
	}
	var pos [3]float32
	var refs []detour.DtPolyRef
	lastRef, n, st := start.ref, 1, detour.DT_SUCCESS
	if q.limits.PathPolygons > 1 && strictlyInsideGroundPolygon(tile, poly, b) {
		// The existing traversal stops immediately in this convex polygon.
		// One-slot visited buffers still take its truncation path below.
		pos = b
	} else {
		refs = resizeScratch(&q.refs, q.localMovementLimit())
		var hit bool
		st = q.query.MoveAlongSurface(start.ref, a[:], b[:], filter, pos[:], refs, &n, len(refs), &hit)
		if detour.DtStatusFailed(st) || n == 0 {
			return MoveResult{Status: failure(Failed, "navmesh: surface movement failed")}
		}
		lastRef = refs[n-1]
		if detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL) {
			// Detour's visited list is a start-side prefix, while its result position
			// may be farther ahead. Keep the returned position on the retained prefix.
			if detour.DtStatusFailed(q.query.ClosestPointOnPoly(lastRef, pos[:], pos[:], nil)) {
				return MoveResult{Status: failure(Failed, "navmesh: truncated movement clamp failed")}
			}
		}
	}
	if lastRef != start.ref && detour.DtStatusFailed(q.snapshot.mesh.GetTileAndPolyByRef(lastRef, &tile, &poly)) {
		return MoveResult{Status: failure(NoSurface, "navmesh: movement height unavailable")}
	}
	y, normal, heightStatus := q.sampleMovementSurface(lastRef, tile, poly, pos)
	if detour.DtStatusFailed(heightStatus) {
		return MoveResult{Status: failure(NoSurface, "navmesh: movement height unavailable")}
	}
	pos[1] = y
	out := MoveResult{Surface: Surface{q.snapshot, lastRef, q.world(pos)}, Normal: normal}
	if detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL|detour.DT_OUT_OF_NODES) {
		out.Status = Status{Code: Partial, Reason: ResourceExhausted}
	}
	if !includeVisited {
		return out
	}
	out.Visited = make([]Surface, 0, n)
	for i := 0; i < n; i++ {
		r := lastRef
		if refs != nil {
			r = refs[i]
		}
		var nearest [3]float32
		if !detour.DtStatusFailed(q.query.ClosestPointOnPoly(r, pos[:], nearest[:], nil)) {
			out.Visited = append(out.Visited, Surface{q.snapshot, r, q.world(nearest)})
		}
	}
	return out
}

func strictlyInsideGroundPolygon(tile *detour.DtMeshTile, poly *detour.DtPoly, p [3]float32) bool {
	if poly.GetType() != detour.DT_POLYTYPE_GROUND || poly.VertCount < 3 {
		return false
	}
	var verts [detour.DT_VERTS_PER_POLYGON * 3]float32
	n := int(poly.VertCount)
	var sign float64
	for i, j := 0, n-1; i < n; j, i = i, i+1 {
		a, b := tile.Verts[int(poly.Verts[j])*3:], tile.Verts[int(poly.Verts[i])*3:]
		copy(verts[i*3:i*3+3], b[:3])
		cross := (float64(b[0])-float64(a[0]))*(float64(p[2])-float64(a[2])) - (float64(b[2])-float64(a[2]))*(float64(p[0])-float64(a[0]))
		if cross == 0 || (sign != 0 && (cross < 0) != (sign < 0)) {
			return false
		}
		sign = cross
	}
	// Match the traversal's float32 test as well as excluding exact edges.
	// Height sampling's numeric edge margin is not a containment criterion.
	return detour.DtPointInPolygon(p[:], verts[:], n)
}

func (q *Query) localMovementLimit() int {
	// Detour reports a full visited buffer as truncated even when its last
	// node is the endpoint. Keep one spare slot to preserve that status contract.
	if q.limits.PathPolygons < detour.DT_MAX_LOCAL_NODES+1 {
		return q.limits.PathPolygons
	}
	return detour.DT_MAX_LOCAL_NODES + 1
}

// Height samples only the selected surface, preserving stacked-floor identity.
func (q *Query) Height(ctx context.Context, s Surface) HeightResult {
	if st := q.begin(ctx); st.Code != Complete {
		return HeightResult{Status: st}
	}
	defer q.end()
	if !q.valid(s) {
		return HeightResult{Status: failure(Stale, "navmesh: stale surface")}
	}
	p := q.local(s.position)
	var h float32
	if detour.DtStatusFailed(q.query.GetPolyHeight(s.ref, p[:], &h)) {
		return HeightResult{Status: failure(NoSurface, "navmesh: height unavailable")}
	}
	return HeightResult{Height: float64(h) + q.snapshot.bundle.Settings.Origin.Y}
}

// Raycast traces walkability on the starting floor; the target Y is not a
// three-dimensional visibility test.
func (q *Query) Raycast(ctx context.Context, s Surface, target Vec3, f Filter) RaycastResult {
	if st := q.begin(ctx); st.Code != Complete {
		return RaycastResult{Status: st}
	}
	defer q.end()
	if !q.valid(s) {
		return RaycastResult{Status: failure(Stale, "navmesh: stale surface")}
	}
	if !target.Finite() || !q.representable(target) {
		return RaycastResult{Status: failure(InvalidInput, "navmesh: invalid ray")}
	}
	filter, err := q.detourFilter(f)
	if err != nil {
		return RaycastResult{Status: failure(InvalidInput, err.Error())}
	}
	a, b := q.local(s.position), q.local(target)
	if !q.passes(s.ref, filter) {
		return RaycastResult{Status: failure(NoSurface, "navmesh: starting surface excluded by filter")}
	}
	refs := resizeScratch(&q.refs, q.limits.PathPolygons)
	hit := detour.DtRaycastHit{Path: refs, MaxPath: int32(len(refs))}
	st := q.query.Raycast2(s.ref, a[:], b[:], filter, 0, &hit, 0)
	if detour.DtStatusFailed(st) {
		return RaycastResult{Status: failure(Failed, "navmesh: raycast failed")}
	}
	t := math.Min(1, float64(hit.T))
	out := RaycastResult{Hit: t < 1, Fraction: t, Position: Vec3{X: s.position.X + (target.X-s.position.X)*t, Y: s.position.Y, Z: s.position.Z + (target.Z-s.position.Z)*t}, Normal: Vec3{X: float64(hit.HitNormal[0]), Y: float64(hit.HitNormal[1]), Z: float64(hit.HitNormal[2])}}
	if hit.LastRef != 0 {
		p := q.local(out.Position)
		var h float32
		if !detour.DtStatusFailed(q.query.GetPolyHeight(hit.LastRef, p[:], &h)) {
			out.Position.Y = float64(h) + q.snapshot.bundle.Settings.Origin.Y
		} else {
			out.Status = failure(NoSurface, "navmesh: raycast endpoint height unavailable")
			return out
		}
	}
	if detour.DtStatusDetail(st, detour.DT_BUFFER_TOO_SMALL|detour.DT_OUT_OF_NODES) {
		out.Status = Status{Code: Partial, Reason: ResourceExhausted}
	}
	return out
}
