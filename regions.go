package navmesh

import (
	"errors"
	"math"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/detour"
)

// Shared errors keep PathPossible free of allocation.
var (
	errReachabilityStale   = errors.New("navmesh: invalid or stale reachability endpoint")
	errRegionsDisconnected = errors.New("navmesh: surfaces lie in disconnected regions")
	errRegionsUnloaded     = errors.New("navmesh: regions meet only through unloaded columns")
)

// PathPossible ports A* PathUtilities.IsPathPossible by comparing connected
// regions labelled when the snapshot was assembled. It returns Complete when
// both surfaces lie in one region, Unreachable when no route can join them,
// Unloaded when their regions differ but both touch unloaded columns, and Stale
// for invalid handles or surfaces of different snapshots. It runs in constant
// time without allocating and is safe for concurrent use.
//
// Regions treat every link as two-way and ignore filters, so Complete does not
// guarantee that FindPath completes; Unreachable guarantees that it cannot.
// Polygons without flags pass no filter and belong to no region.
func (s Surface) PathPossible(end Surface) Status {
	if s.snapshot != end.snapshot {
		return Status{Code: Stale, Reason: Stale, Err: errReachabilityStale}
	}
	a, ok := s.region()
	b, ok2 := end.region()
	if !ok || !ok2 {
		return Status{Code: Stale, Reason: Stale, Err: errReachabilityStale}
	}
	if a != 0 && a == b {
		return Status{}
	}
	if a != 0 && b != 0 && s.snapshot.open[a] && s.snapshot.open[b] {
		return Status{Code: Unloaded, Reason: Unloaded, Err: errRegionsUnloaded}
	}
	return Status{Code: Unreachable, Reason: Unreachable, Err: errRegionsDisconnected}
}

// region returns the surface polygon's label through the same checked
// salt-qualified range as Tile.
func (s Surface) region() (uint32, bool) {
	if !s.Valid() || !s.position.Finite() || s.snapshot.mesh == nil {
		return 0, false
	}
	slot := s.snapshot.mesh.DecodePolyIdTile(s.ref)
	if slot >= uint32(len(s.snapshot.dependencies)) {
		return 0, false
	}
	d := &s.snapshot.dependencies[slot]
	i := uint32(s.ref - d.first)
	if d.count == 0 || i >= d.count {
		return 0, false
	}
	return s.snapshot.regions[d.labels+i], true
}

// labelRegions joins every flagged polygon with its linked neighbours, across
// tile borders and authored links alike, and numbers the resulting components
// densely from 1. It runs once per assembly, so rebuilt snapshots relabel off the
// caller's tick; a union-find pass is small next to building and linking tiles.
func (s *Snapshot) labelRegions() {
	total := uint32(0)
	for slot := range s.dependencies {
		s.dependencies[slot].labels = total
		total += s.dependencies[slot].count
	}
	parent := make([]uint32, total)
	size := make([]uint32, total)
	for i := range parent {
		parent[i], size[i] = uint32(i), 1
	}
	find := func(x uint32) uint32 {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	// flagged resolves a linked reference to its flat index when its polygon
	// carries flags; links never point outside assembled tiles.
	flagged := func(ref detour.DtPolyRef) (uint32, bool) {
		slot := s.mesh.DecodePolyIdTile(ref)
		if slot >= uint32(len(s.dependencies)) {
			return 0, false
		}
		d := &s.dependencies[slot]
		i := uint32(ref - d.first)
		if d.count == 0 || i >= d.count || s.mesh.GetTile(int(slot)).Polys[i].Flags == 0 {
			return 0, false
		}
		return d.labels + i, true
	}
	for slot := range s.dependencies {
		d := &s.dependencies[slot]
		if d.count == 0 {
			continue
		}
		tile := s.mesh.GetTile(slot)
		for i := uint32(0); i < d.count; i++ {
			poly := &tile.Polys[i]
			if poly.Flags == 0 {
				continue
			}
			for j := poly.FirstLink; j != detour.DT_NULL_LINK; j = tile.Links[j].Next {
				other, ok := flagged(tile.Links[j].Ref)
				if !ok {
					continue
				}
				a, b := find(d.labels+i), find(other)
				if a == b {
					continue
				}
				if size[a] < size[b] {
					a, b = b, a
				}
				parent[b] = a
				size[a] += size[b]
			}
		}
	}
	// Reuse size as the root-to-label table.
	for i := range size {
		size[i] = 0
	}
	s.regions = make([]uint32, total)
	next := uint32(0)
	for slot := range s.dependencies {
		d := &s.dependencies[slot]
		if d.count == 0 {
			continue
		}
		tile := s.mesh.GetTile(slot)
		for i := uint32(0); i < d.count; i++ {
			if tile.Polys[i].Flags == 0 {
				continue
			}
			root := find(d.labels + i)
			if size[root] == 0 {
				next++
				size[root] = next
			}
			s.regions[d.labels+i] = size[root]
		}
	}
	s.open = make([]bool, next+1)
	if s.incomplete {
		s.markOpenRegions()
	}
}

// markOpenRegions marks regions with a tile portal facing a configured column
// that is not loaded: a route may continue there. Loaded empty columns and
// portals facing outside the configured bounds are walls.
func (s *Snapshot) markOpenRegions() {
	settings := s.bundle.Settings
	width := settings.CellSize * float64(settings.TileSize)
	x0 := math.Floor((settings.Bounds.Min.X - settings.Origin.X) / width)
	x1 := math.Ceil((settings.Bounds.Max.X - settings.Origin.X) / width)
	z0 := math.Floor((settings.Bounds.Min.Z - settings.Origin.Z) / width)
	z1 := math.Ceil((settings.Bounds.Max.Z - settings.Origin.Z) / width)
	// Portal sides follow Detour's neighbour order; X/Y are tile grid axes.
	steps := [8][2]int32{{1, 0}, {1, 1}, {0, 1}, {-1, 1}, {-1, 0}, {-1, -1}, {0, -1}, {1, -1}}
	for slot := range s.dependencies {
		d := &s.dependencies[slot]
		if d.count == 0 {
			continue
		}
		tile := s.mesh.GetTile(slot)
		for i := uint32(0); i < d.count; i++ {
			region := s.regions[d.labels+i]
			if region == 0 || s.open[region] {
				continue
			}
			poly := &tile.Polys[i]
			for j := 0; j < int(poly.VertCount); j++ {
				if poly.Neis[j]&detour.DT_EXT_LINK == 0 {
					continue
				}
				step := steps[poly.Neis[j]&7]
				x, z := float64(tile.Header.X+step[0]), float64(tile.Header.Y+step[1])
				if x < x0 || x >= x1 || z < z0 || z >= z1 {
					continue
				}
				if _, loaded := s.tiles[artifact.TileKey{X: tile.Header.X + step[0], Z: tile.Header.Y + step[1]}]; !loaded {
					s.open[region] = true
					break
				}
			}
		}
	}
}
