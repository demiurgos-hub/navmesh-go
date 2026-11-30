package navmesh

import (
	"errors"
	"math"
	"sort"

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
	if d.count == 0 || i >= d.count || i >= uint32(len(d.components)) {
		return 0, false
	}
	component := d.components[i]
	if component == noComponent {
		return 0, true
	}
	return s.snapshot.regions[d.labels+uint32(component)], true
}

// noComponent marks a polygon without flags: it belongs to no region.
const noComponent = ^uint16(0)

// tileRegions is one runtime tile's part of the region labels. Polygons joined
// by links inside the tile form a component; that never changes for a tile, so
// snapshots share it. The edges to other tiles follow the tile's links, and are
// rebuilt for the tiles a rebuild relinks.
type tileRegions struct {
	// component maps each polygon to its component, numbered by first polygon.
	component []uint16
	// sides has, per component, a bit for every Detour side it has a portal on.
	sides []uint8
	// edges lists each linked component of another tile once per component.
	edges []regionEdge
}

type regionEdge struct {
	component, other uint16
	slot             uint32
}

// regionScratch is reused across the tiles of one indexing pass.
type regionScratch struct {
	parent, label []uint16
	keys          []uint64
}

// localRegions groups the flagged polygons of the tile in slot by the links that
// stay inside it.
func (s *Snapshot) localRegions(slot int, scratch *regionScratch) *tileRegions {
	tile := s.mesh.GetTile(slot)
	n := len(tile.Polys)
	parent, label := resizeScratch(&scratch.parent, n), resizeScratch(&scratch.label, n)
	for i := range parent {
		parent[i], label[i] = uint16(i), noComponent
	}
	find := func(x uint16) uint16 {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for i := range tile.Polys {
		poly := &tile.Polys[i]
		if poly.Flags == 0 {
			continue
		}
		for j := poly.FirstLink; j != detour.DT_NULL_LINK; j = tile.Links[j].Next {
			ref := tile.Links[j].Ref
			if s.mesh.DecodePolyIdTile(ref) != uint32(slot) {
				continue
			}
			other := s.mesh.DecodePolyIdPoly(ref)
			if other >= uint32(n) || tile.Polys[other].Flags == 0 {
				continue
			}
			if a, b := find(uint16(i)), find(uint16(other)); a < b {
				parent[b] = a
			} else {
				parent[a] = b
			}
		}
	}
	r := &tileRegions{component: make([]uint16, n)}
	for i := range tile.Polys {
		poly := &tile.Polys[i]
		if poly.Flags == 0 {
			r.component[i] = noComponent
			continue
		}
		root := find(uint16(i))
		if label[root] == noComponent {
			label[root] = uint16(len(r.sides))
			r.sides = append(r.sides, 0)
		}
		r.component[i] = label[root]
		for j := 0; j < int(poly.VertCount); j++ {
			if poly.Neis[j]&detour.DT_EXT_LINK != 0 {
				r.sides[label[root]] |= 1 << (poly.Neis[j] & 7)
			}
		}
	}
	return r
}

// regionEdges lists the components of other tiles that the tile in slot links
// to. Every linked tile already has its components.
func (s *Snapshot) regionEdges(slot int, scratch *regionScratch) []regionEdge {
	tile, local := s.mesh.GetTile(slot), s.local[slot]
	keys := scratch.keys[:0]
	for i := range tile.Polys {
		component := local.component[i]
		if component == noComponent {
			continue
		}
		for j := tile.Polys[i].FirstLink; j != detour.DT_NULL_LINK; j = tile.Links[j].Next {
			ref := tile.Links[j].Ref
			other := s.mesh.DecodePolyIdTile(ref)
			if other == uint32(slot) || other >= uint32(len(s.local)) || s.local[other] == nil {
				continue
			}
			polygon := s.mesh.DecodePolyIdPoly(ref)
			if polygon >= uint32(len(s.local[other].component)) || s.local[other].component[polygon] == noComponent {
				continue
			}
			keys = append(keys, uint64(component)<<48|uint64(other)<<16|uint64(s.local[other].component[polygon]))
		}
	}
	scratch.keys = keys
	if len(keys) == 0 {
		return nil
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	unique := 1
	for i := 1; i < len(keys); i++ {
		if keys[i] != keys[i-1] {
			keys[unique] = keys[i]
			unique++
		}
	}
	edges := make([]regionEdge, unique)
	for i, key := range keys[:unique] {
		edges[i] = regionEdge{component: uint16(key >> 48), slot: uint32(key >> 16), other: uint16(key)}
	}
	return edges
}

// index completes a snapshot whose runtime tiles are in place: it gives every
// tile the mesh added or relinked its region tables, labels the regions and
// ends every change to the mesh.
func (s *Snapshot) index() {
	var scratch regionScratch
	// Components first: an edge names the component of the tile it reaches.
	for slot := range s.dependencies {
		if s.dependencies[slot].count == 0 {
			s.local[slot] = nil
		} else if s.local[slot] == nil {
			s.local[slot] = s.localRegions(slot, &scratch)
			s.dependencies[slot].components = s.local[slot].component
		}
	}
	for slot := range s.dependencies {
		if local := s.local[slot]; local != nil && s.mesh.OwnsTile(slot) {
			// The components may be shared with the base snapshot; the edges are not.
			s.local[slot] = &tileRegions{component: local.component, sides: local.sides, edges: s.regionEdges(slot, &scratch)}
		}
	}
	s.labelRegions()
	s.mesh.Freeze()
}

// labelRegions joins every tile's components with the components they link to,
// across tile borders and authored links alike, and numbers the resulting
// regions densely from 1 in slot and polygon order. It runs once per snapshot,
// off the caller's tick, and reads the tiles' small region tables only: no
// polygon or link of a tile the snapshot shares with its base is visited.
func (s *Snapshot) labelRegions() {
	total := uint32(0)
	for slot := range s.dependencies {
		s.dependencies[slot].labels = total
		if local := s.local[slot]; local != nil {
			total += uint32(len(local.sides))
		}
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
	for slot, local := range s.local {
		if local == nil {
			continue
		}
		first := s.dependencies[slot].labels
		for _, edge := range local.edges {
			a, b := find(first+uint32(edge.component)), find(s.dependencies[edge.slot].labels+uint32(edge.other))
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
	// Reuse size as the root-to-label table.
	for i := range size {
		size[i] = 0
	}
	s.regions = make([]uint32, total)
	next := uint32(0)
	for i := range s.regions {
		root := find(uint32(i))
		if size[root] == 0 {
			next++
			size[root] = next
		}
		s.regions[i] = size[root]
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
	for slot, local := range s.local {
		if local == nil {
			continue
		}
		d := &s.dependencies[slot]
		for component, sides := range local.sides {
			region := s.regions[d.labels+uint32(component)]
			for side := 0; side < 8 && !s.open[region]; side++ {
				if sides&(1<<side) == 0 {
					continue
				}
				x, z := d.tile.Key.X+steps[side][0], d.tile.Key.Z+steps[side][1]
				if float64(x) < x0 || float64(x) >= x1 || float64(z) < z0 || float64(z) >= z1 {
					continue
				}
				if _, loaded := s.tiles[artifact.TileKey{X: x, Z: z}]; !loaded {
					s.open[region] = true
				}
			}
		}
	}
}
