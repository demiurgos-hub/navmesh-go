package detour

import (
	"fmt"
	"reflect"
	"sort"
	"testing"
)

// gridTile is a four-meter tile at (tx, ty) open on all four sides. split cuts
// it into two polygons; link adds a two-way connection into the x+ neighbour.
func gridTile(t testing.TB, tx, ty int32, split, link bool) []byte {
	t.Helper()
	quads := [][2]uint16{{0, 4}}
	if split {
		quads = [][2]uint16{{0, 2}, {2, 4}}
	}
	n := len(quads)
	p := DtNavMeshCreateParams{Nvp: 6, PolyCount: int32(n), VertCount: int32(n * 4), Cs: 1, Ch: 1, WalkableHeight: 2, WalkableRadius: .3, WalkableClimb: .5,
		TileX: tx, TileY: ty, Bmin: [3]float32{float32(tx * 4), 0, float32(ty * 4)}, Bmax: [3]float32{float32(tx*4 + 4), 3, float32(ty*4 + 4)}, BuildBvTree: true}
	p.PolyFlags = make([]uint16, n)
	p.PolyAreas = make([]uint8, n)
	p.Polys = make([]uint16, n*12)
	for i := range p.Polys {
		p.Polys[i] = 65535
	}
	for i, q := range quads {
		p.Verts = append(p.Verts, q[0], 0, 0, q[0], 0, 4, q[1], 0, 4, q[1], 0, 0)
		p.PolyFlags[i] = 1
		for j := 0; j < 4; j++ {
			p.Polys[i*12+j] = uint16(i*4 + j)
		}
		// Edges in order: x-, z+, x+, z-. Recast numbers those portals 0 to 3.
		p.Polys[i*12+6], p.Polys[i*12+7], p.Polys[i*12+8], p.Polys[i*12+9] = 0x8000, 0x8001, 0x8002, 0x8003
		if split && i == 0 {
			p.Polys[i*12+8] = 1
		}
		if split && i == 1 {
			p.Polys[i*12+6] = 0
		}
	}
	if link {
		p.OffMeshConCount = 1
		p.OffMeshConVerts = []float32{float32(tx*4 + 3), 0, float32(ty*4 + 2), float32(tx*4 + 5), .25, float32(ty*4 + 2)}
		p.OffMeshConRad = []float32{.4}
		p.OffMeshConDir = []uint8{1}
		p.OffMeshConFlags = []uint16{1}
		p.OffMeshConAreas = []uint8{0}
		p.OffMeshConUserID = []uint32{uint32(100 + tx*10 + ty)}
	}
	var data []byte
	var size int
	if !DtCreateNavMeshData(&p, &data, &size) {
		t.Fatal("tile construction failed")
	}
	return data
}

type gridSpec struct {
	split, link bool
}

func gridMesh(t testing.TB, tiles map[[2]int32]gridSpec, maxTiles uint32) *DtNavMesh {
	t.Helper()
	m := DtAllocNavMesh()
	if s := m.Init(&DtNavMeshParams{TileWidth: 4, TileHeight: 4, MaxTiles: maxTiles, MaxPolys: 4}); DtStatusFailed(s) {
		t.Fatalf("init: %#x", s)
	}
	keys := make([][2]int32, 0, len(tiles))
	for key := range tiles {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i][0] < keys[j][0] || keys[i][0] == keys[j][0] && keys[i][1] < keys[j][1]
	})
	for _, key := range keys {
		addGridTile(t, m, key, tiles[key])
	}
	return m
}

func addGridTile(t testing.TB, m *DtNavMesh, key [2]int32, spec gridSpec) {
	t.Helper()
	data := gridTile(t, key[0], key[1], spec.split, spec.link)
	if s := m.AddTile(data, len(data), DT_TILE_FREE_DATA, 0, nil); DtStatusFailed(s) {
		t.Fatalf("add %v: %#x", key, s)
	}
}

func removeGridTile(t testing.TB, m *DtNavMesh, key [2]int32) {
	t.Helper()
	if s := m.RemoveTile(m.GetTileRefAt(key[0], key[1], 0), nil, nil); DtStatusFailed(s) {
		t.Fatalf("remove %v: %#x", key, s)
	}
}

func grid(width, height int32, spec func(x, y int32) gridSpec) map[[2]int32]gridSpec {
	tiles := map[[2]int32]gridSpec{}
	for x := int32(0); x < width; x++ {
		for y := int32(0); y < height; y++ {
			tiles[[2]int32{x, y}] = spec(x, y)
		}
	}
	return tiles
}

// meshState copies everything a reader of the mesh can observe.
type meshState struct {
	Slots  []slotState
	Lookup map[[2]int32]int
}

type slotState struct {
	Salt, Free uint32
	Live       bool
	Polys      []DtPoly
	Links      []DtLink
	Verts      []float32
}

func captureMesh(m *DtNavMesh) meshState {
	state := meshState{Lookup: map[[2]int32]int{}}
	for i := 0; i < int(m.GetMaxTiles()); i++ {
		tile := m.GetTile(i)
		slot := slotState{Salt: tile.Salt, Free: tile.LinksFreeList, Live: tile.Header != nil}
		slot.Polys = append([]DtPoly(nil), tile.Polys...)
		slot.Links = append([]DtLink(nil), tile.Links...)
		slot.Verts = append([]float32(nil), tile.Verts...)
		state.Slots = append(state.Slots, slot)
		if tile.Header != nil {
			if m.GetTileAt(tile.Header.X, tile.Header.Y, 0) != tile {
				panic("tile missing from the position lookup")
			}
			state.Lookup[[2]int32{tile.Header.X, tile.Header.Y}] = i
		}
	}
	return state
}

// meshGraph describes the mesh without slots, salts or link order: per tile, each
// polygon's vertices and its links as neighbour tile, polygon, edge, side and
// portal limits.
func meshGraph(m *DtNavMesh) map[string][]string {
	graph := map[string][]string{}
	for i := 0; i < int(m.GetMaxTiles()); i++ {
		tile := m.GetTile(i)
		if tile.Header == nil {
			continue
		}
		for p := range tile.Polys {
			poly := &tile.Polys[p]
			var links []string
			for j := poly.FirstLink; j != DT_NULL_LINK; j = tile.Links[j].Next {
				link := tile.Links[j]
				var other *DtMeshTile
				var otherPoly *DtPoly
				if DtStatusFailed(m.GetTileAndPolyByRef(link.Ref, &other, &otherPoly)) {
					links = append(links, "dangling")
					continue
				}
				links = append(links, fmt.Sprintf("%d,%d/%d edge %d side %d %d..%d", other.Header.X, other.Header.Y, m.DecodePolyIdPoly(link.Ref), link.Edge, link.Side, link.Bmin, link.Bmax))
			}
			sort.Strings(links)
			var verts []float32
			for v := 0; v < int(poly.VertCount); v++ {
				verts = append(verts, tile.Verts[int(poly.Verts[v])*3:int(poly.Verts[v])*3+3]...)
			}
			key := fmt.Sprintf("%d,%d/%d", tile.Header.X, tile.Header.Y, p)
			graph[key] = append([]string{fmt.Sprint(poly.Flags, poly.AreaAndtype, poly.Neis, verts)}, links...)
		}
	}
	return graph
}

func requireSameGraph(t *testing.T, step string, got, want *DtNavMesh) {
	t.Helper()
	a, b := meshGraph(got), meshGraph(want)
	if !reflect.DeepEqual(a, b) {
		for key, links := range b {
			if !reflect.DeepEqual(a[key], links) {
				t.Fatalf("%s: polygon %s is %v, a mesh built from scratch has %v", step, key, a[key], links)
			}
		}
		t.Fatalf("%s: the derived mesh has polygons a mesh built from scratch lacks", step)
	}
}

// linkEnd reports whether the connection owned by tile (x, y) reached a polygon
// at its far end, and that end vertex's height.
func linkEnd(t *testing.T, m *DtNavMesh, x, y int32) (bool, float32) {
	t.Helper()
	tile := m.GetTileAt(x, y, 0)
	if tile == nil || len(tile.OffMeshCons) != 1 {
		t.Fatalf("tile %d,%d owns no connection", x, y)
	}
	poly := &tile.Polys[tile.OffMeshCons[0].Poly]
	attached := false
	for j := poly.FirstLink; j != DT_NULL_LINK; j = tile.Links[j].Next {
		attached = attached || tile.Links[j].Edge == 1
	}
	return attached, tile.Verts[int(poly.Verts[1])*3+1]
}

func TestDerivedMeshMatchesAMeshBuiltFromScratchAndLeavesItsBase(t *testing.T) {
	// A 5-by-3 grid; the tiles left of the middle column link into it.
	tiles := grid(5, 3, func(x, y int32) gridSpec { return gridSpec{split: (x+y)%2 == 1, link: x == 1} })
	base := gridMesh(t, tiles, 18)
	if base.Derive(0) != nil {
		t.Fatal("derived from a mesh that can still change")
	}
	base.Freeze()
	before := captureMesh(base)
	current := base
	steps := []struct {
		name   string
		remove [][2]int32
		add    map[[2]int32]gridSpec
	}{
		{"replace the middle", [][2]int32{{2, 1}}, map[[2]int32]gridSpec{{2, 1}: {split: true}}},
		{"replace a link owner and its landing", [][2]int32{{1, 0}, {2, 0}}, map[[2]int32]gridSpec{{1, 0}: {link: true}, {2, 0}: {}}},
		{"remove a landing", [][2]int32{{2, 2}}, nil},
		{"restore the landing", nil, map[[2]int32]gridSpec{{2, 2}: {split: true}}},
		{"remove a link owner", [][2]int32{{1, 1}}, nil},
		{"add a column", nil, map[[2]int32]gridSpec{{5, 0}: {}, {5, 1}: {split: true}, {5, 2}: {}}},
	}
	for _, step := range steps {
		parent := captureMesh(current)
		next := current.Derive(18)
		if next == nil {
			t.Fatal(step.name, "no derived mesh")
		}
		for _, key := range step.remove {
			removeGridTile(t, next, key)
			delete(tiles, key)
		}
		added := make([][2]int32, 0, len(step.add))
		for key := range step.add {
			added = append(added, key)
		}
		sort.Slice(added, func(i, j int) bool {
			return added[i][0] < added[j][0] || added[i][0] == added[j][0] && added[i][1] < added[j][1]
		})
		for _, key := range added {
			addGridTile(t, next, key, step.add[key])
			tiles[key] = step.add[key]
		}
		next.Freeze()
		requireSameGraph(t, step.name, next, gridMesh(t, tiles, 18))
		// The connection of (1, 2) is authored a quarter meter above the ground it
		// lands on in (2, 2), and is back there while that tile is away.
		_, landing := tiles[[2]int32{2, 2}]
		if attached, height := linkEnd(t, next, 1, 2); attached != landing || landing != (height == 0) || !landing && height != .25 {
			t.Fatalf("%s: connection attached=%v at height %v with landing=%v", step.name, attached, height, landing)
		}
		if !reflect.DeepEqual(parent, captureMesh(current)) {
			t.Fatal(step.name, "deriving changed the mesh it started from")
		}
		// Slots further than one column from every change keep their arrays.
		touched := func(x int32) bool {
			for _, key := range append(append([][2]int32(nil), step.remove...), added...) {
				if x >= key[0]-1 && x <= key[0]+1 {
					return true
				}
			}
			return false
		}
		for i := 0; i < int(current.GetMaxTiles()); i++ {
			old, tile := current.GetTile(i), next.GetTile(i)
			if old.Header == nil || touched(old.Header.X) {
				continue
			}
			if next.OwnsTile(i) || &tile.Polys[0] != &old.Polys[0] || &tile.Links[0] != &old.Links[0] || &tile.Verts[0] != &old.Verts[0] || tile.Salt != old.Salt {
				t.Fatalf("%s: untouched tile %d,%d was copied", step.name, old.Header.X, old.Header.Y)
			}
		}
		for i := 0; i < int(current.GetMaxTiles()); i++ {
			old, tile := current.GetTile(i), next.GetTile(i)
			if old.Header == nil || tile.Header != old.Header || !next.OwnsTile(i) {
				continue
			}
			// A relinked neighbour owns its link state and still shares the rest.
			if &tile.Polys[0] == &old.Polys[0] || &tile.Links[0] == &old.Links[0] || &tile.DetailMeshes[0] != &old.DetailMeshes[0] || &tile.Data[0] != &old.Data[0] {
				t.Fatalf("%s: relinked tile %d,%d shares link state or copied fixed data", step.name, old.Header.X, old.Header.Y)
			}
			if (len(old.OffMeshCons) != 0) == (&tile.Verts[0] == &old.Verts[0]) {
				t.Fatalf("%s: relinked tile %d,%d has the wrong vertex ownership", step.name, old.Header.X, old.Header.Y)
			}
		}
		current = next
	}
	if !reflect.DeepEqual(before, captureMesh(base)) {
		t.Fatal("later generations changed the first mesh")
	}
}

func TestDerivedMeshKeepsUnchangedReferencesAndRetiresReplacedOnes(t *testing.T) {
	base := gridMesh(t, grid(3, 1, func(x, y int32) gridSpec { return gridSpec{} }), 4)
	base.Freeze()
	next := base.Derive(0)
	replaced := DtPolyRef(base.GetTileRefAt(1, 0, 0))
	removeGridTile(t, next, [2]int32{1, 0})
	addGridTile(t, next, [2]int32{1, 0}, gridSpec{split: true})
	for _, x := range []int32{0, 2} {
		if ref := base.GetTileRefAt(x, 0, 0); ref == 0 || ref != next.GetTileRefAt(x, 0, 0) || !next.IsValidPolyRef(DtPolyRef(ref)) {
			t.Fatalf("tile %d changed its reference", x)
		}
	}
	current := DtPolyRef(next.GetTileRefAt(1, 0, 0))
	if !base.IsValidPolyRef(replaced) || next.IsValidPolyRef(replaced) || current == replaced || !next.IsValidPolyRef(current) {
		t.Fatal("a reference into the replaced tile resolves in the derived mesh")
	}
	if base.DecodePolyIdTile(replaced) != next.DecodePolyIdTile(current) {
		t.Fatal("the replacement did not reuse the freed slot")
	}
}

func TestFrozenMeshRefusesEveryChange(t *testing.T) {
	m := gridMesh(t, grid(2, 1, func(x, y int32) gridSpec { return gridSpec{} }), 4)
	tile := m.GetTileAt(0, 0, 0)
	ref := m.GetPolyRefBase(tile)
	state := make([]byte, m.GetTileStateSize(tile))
	if s := m.StoreTileState(tile, state, len(state)); DtStatusFailed(s) {
		t.Fatal(s)
	}
	m.Freeze()
	before := captureMesh(m)
	data := gridTile(t, 0, 0, true, false)
	other := gridTile(t, 2, 0, false, false)
	for name, status := range map[string]DtStatus{
		"AddTile":          m.AddTile(other, len(other), DT_TILE_FREE_DATA, 0, nil),
		"RemoveTile":       m.RemoveTile(m.GetTileRef(tile), nil, nil),
		"ReplaceTile":      m.ReplaceTile(data, len(data), DT_TILE_FREE_DATA, nil),
		"SetPolyFlags":     m.SetPolyFlags(ref, 2),
		"SetPolyArea":      m.SetPolyArea(ref, 3),
		"RestoreTileState": m.RestoreTileState(tile, state, len(state)),
		"Init":             m.Init(&DtNavMeshParams{TileWidth: 4, TileHeight: 4, MaxTiles: 4, MaxPolys: 4}),
	} {
		if !DtStatusFailed(status) {
			t.Fatalf("%s changed a frozen mesh", name)
		}
	}
	if !m.Frozen() || !reflect.DeepEqual(before, captureMesh(m)) {
		t.Fatal("a refused change left a trace")
	}
	// Reading state stays possible.
	if s := m.StoreTileState(tile, state, len(state)); DtStatusFailed(s) {
		t.Fatal(s)
	}
}

func TestDerivedMeshCapacity(t *testing.T) {
	// Three tiles in a four-slot table: two bits address four slots.
	base := gridMesh(t, grid(3, 1, func(x, y int32) gridSpec { return gridSpec{} }), 3)
	base.Freeze()
	if base.Derive(5) != nil {
		t.Fatal("derived beyond the reference layout")
	}
	same := base.Derive(0)
	other := gridTile(t, 3, 0, false, false)
	if s := same.AddTile(other, len(other), DT_TILE_FREE_DATA, 0, nil); !DtStatusFailed(s) {
		t.Fatal("added a tile to a full table")
	}
	grown := base.Derive(4)
	if grown == nil || grown.GetMaxTiles() != 4 || base.GetMaxTiles() != 3 {
		t.Fatal("the table did not grow")
	}
	addGridTile(t, grown, [2]int32{3, 0}, gridSpec{})
	grown.Freeze()
	requireSameGraph(t, "grown", grown, gridMesh(t, grid(4, 1, func(x, y int32) gridSpec { return gridSpec{} }), 4))
	// A freed slot is reused before the table has to grow again.
	again := grown.Derive(0)
	removeGridTile(t, again, [2]int32{0, 0})
	addGridTile(t, again, [2]int32{4, 0}, gridSpec{split: true})
	if again.GetTileRefAt(4, 0, 0) == 0 || again.GetTileRefAt(0, 0, 0) != 0 {
		t.Fatal("the freed slot was not reused")
	}
	wide := gridTile(t, 5, 0, true, false)
	narrow := DtAllocNavMesh()
	if s := narrow.Init(&DtNavMeshParams{TileWidth: 4, TileHeight: 4, MaxTiles: 2, MaxPolys: 1}); DtStatusFailed(s) {
		t.Fatal(s)
	}
	if s := narrow.AddTile(wide, len(wide), DT_TILE_FREE_DATA, 0, nil); !DtStatusFailed(s) {
		t.Fatal("added a tile with more polygons than a reference can address")
	}
}
