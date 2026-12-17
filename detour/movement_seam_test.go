package detour

import (
	"math"
	"testing"
)

// Build each tile independently. The stored vertices use the rounded origin
// plus cell offsets, so the far edge can differ from the next tile's origin.
const seamSpan = 12.8

func seamTile(x, z int32) DtNavMeshCreateParams {
	return DtNavMeshCreateParams{
		TileX: x, TileY: z,
		Bmin: [3]float32{float32(float64(x) * seamSpan), 0, float32(float64(z) * seamSpan)},
		Bmax: [3]float32{float32(float64(x+1) * seamSpan), 3, float32(float64(z+1) * seamSpan)},
		Cs:   .1, Ch: .1, WalkableHeight: 2, WalkableClimb: .5, WalkableRadius: .3,
		VertCount: 4, Verts: []uint16{0, 0, 0, 0, 0, 128, 128, 0, 128, 128, 0, 0},
		Nvp: 4, PolyCount: 1, PolyFlags: []uint16{1}, PolyAreas: []uint8{0},
		Polys: []uint16{0, 1, 2, 3, 0x8000, 0x8001, 0x8002, 0x8003}, BuildBvTree: true,
	}
}

func seamQuery(t testing.TB, tiles ...DtNavMeshCreateParams) (*DtNavMesh, *DtNavMeshQuery) {
	t.Helper()
	m := DtAllocNavMesh()
	if st := m.Init(&DtNavMeshParams{TileWidth: seamSpan, TileHeight: seamSpan, MaxTiles: uint32(len(tiles)), MaxPolys: 4}); DtStatusFailed(st) {
		t.Fatal(st)
	}
	for i := range tiles {
		var data []byte
		var n int
		if !DtCreateNavMeshData(&tiles[i], &data, &n) {
			t.Fatalf("build tile %d", i)
		}
		if st := m.AddTile(data, n, DT_TILE_FREE_DATA, 0, nil); DtStatusFailed(st) {
			t.Fatalf("add tile %d: %#x", i, st)
		}
	}
	q := DtAllocNavMeshQuery()
	if st := q.Init(m, 128); DtStatusFailed(st) {
		t.Fatal(st)
	}
	return m, q
}

func checkSeamMove(t *testing.T, q *DtNavMeshQuery, start DtPolyRef, from, to [3]float32, filter *DtQueryFilter, want [3]float32, last DtPolyRef, count int, wall bool) {
	t.Helper()
	var got [3]float32
	var visited [8]DtPolyRef
	var n int
	var hit bool
	st := q.MoveAlongSurface(start, from[:], to[:], filter, got[:], visited[:], &n, len(visited), &hit)
	if st != DT_SUCCESS || got != want || hit != wall || n != count || visited[0] != start || visited[n-1] != last {
		t.Fatalf("%v -> %v: status=%#x result=%v hit=%v visited=%v, want %v hit=%v and %d refs from %d to %d",
			from, to, st, got, hit, visited[:n], want, wall, count, start, last)
	}
}

func TestMoveToLinkedTileBoundary(t *testing.T) {
	for _, tc := range []struct {
		name string
		axis int
		row  int32
	}{
		{"Z", 2, 23}, {"X", 0, 23}, {"negativeZ", 2, -24}, {"negativeX", 0, -24},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := seamTile(0, tc.row), seamTile(0, tc.row+1)
			out, in := 1, 3 // +Z, -Z
			if tc.axis == 0 {
				a, b = seamTile(tc.row, 0), seamTile(tc.row+1, 0)
				out, in = 2, 0 // +X, -X
			}
			for i := 0; i < 4; i++ {
				if i != out {
					a.Polys[4+i] = MESH_NULL_IDX
				}
				if i != in {
					b.Polys[4+i] = MESH_NULL_IDX
				}
			}
			m, q := seamQuery(t, a, b)
			lower, upper := m.GetTileAt(a.TileX, a.TileY, 0), m.GetTileAt(b.TileX, b.TileY, 0)
			lo, hi := lower.Verts[6+tc.axis], upper.Verts[tc.axis]
			if math.Nextafter32(lo, math.MaxFloat32) != hi {
				t.Fatalf("expected a one-ULP seam, got %.9f and %.9f", lo, hi)
			}
			lowRef, highRef := m.GetPolyRefBase(lower), m.GetPolyRefBase(upper)
			filter := DtAllocDtQueryFilter()
			for _, start := range []DtPolyRef{highRef, lowRef} {
				var from, to [3]float32
				from[2-tc.axis], to[2-tc.axis] = .65, .70
				from[tc.axis] = hi
				if start == lowRef {
					from[tc.axis] = lo - .05
				}
				for _, v := range []float32{lo, hi, math.Nextafter32(lo, -math.MaxFloat32), math.Nextafter32(hi, math.MaxFloat32)} {
					to[tc.axis] = v
					last := lowRef
					if v >= hi {
						last = highRef
					}
					count := 1
					if last != start {
						count++
					}
					checkSeamMove(t, q, start, from, to, filter, to, last, count, false)
				}
			}
		})
	}
}

func TestMoveToTileCorner(t *testing.T) {
	m, q := seamQuery(t, seamTile(23, 23), seamTile(23, 24), seamTile(24, 23), seamTile(24, 24))
	sw, ne := m.GetTileAt(23, 23, 0), m.GetTileAt(24, 24, 0)
	lo, hi := sw.Verts[6], ne.Verts[0]
	filter := DtAllocDtQueryFilter()
	from := [3]float32{hi + .05, 0, hi + .05}
	for _, tc := range []struct {
		x, z   float32
		tx, tz int32
		n      int
	}{
		{lo, lo, 23, 23, 3}, {lo, hi, 23, 24, 2},
		{hi, lo, 24, 23, 2}, {hi, hi, 24, 24, 1},
	} {
		to := [3]float32{tc.x, 0, tc.z}
		last := m.GetPolyRefBase(m.GetTileAt(tc.tx, tc.tz, 0))
		checkSeamMove(t, q, m.GetPolyRefBase(ne), from, to, filter, to, last, tc.n, false)
	}
}

func TestMoveToCoincidentTileEdgesKeepsContainingPolygon(t *testing.T) {
	a, b := seamTile(0, 0), seamTile(0, 1)
	b.Bmin[1] = .25
	m, q := seamQuery(t, a, b)
	lower, upper := m.GetTileAt(0, 0, 0), m.GetTileAt(0, 1, 0)
	from, to := [3]float32{1, 0, seamSpan - .05}, [3]float32{1, 5, seamSpan}
	// The lower edge is encountered first, but the upper polygon contains
	// the target. Movement preserves the requested Y until height sampling.
	checkSeamMove(t, q, m.GetPolyRefBase(lower), from, to, DtAllocDtQueryFilter(), to, m.GetPolyRefBase(upper), 2, false)
}

func TestMoveToBlockedTileBoundary(t *testing.T) {
	for _, name := range []string{"wall", "filtered", "disconnected"} {
		t.Run(name, func(t *testing.T) {
			a, b := seamTile(0, 23), seamTile(0, 24)
			filter := DtAllocDtQueryFilter()
			switch name {
			case "wall":
				a.Polys[5] = MESH_NULL_IDX
			case "filtered":
				b.PolyFlags[0] = 2
				filter.SetExcludeFlags(2)
			case "disconnected":
				b.Bmin[1], b.Bmax[1] = 4, 7
			}
			m, q := seamQuery(t, a, b)
			lower, upper := m.GetTileAt(0, 23, 0), m.GetTileAt(0, 24, 0)
			start := m.GetPolyRefBase(lower)
			lo, hi := lower.Verts[5], upper.Verts[2]
			from, wall := [3]float32{6.4, 0, lo - .05}, [3]float32{6.4, 0, lo}
			for _, z := range []float32{lo, hi, hi + .05} {
				checkSeamMove(t, q, start, from, [3]float32{6.4, 0, z}, filter, wall, start, 1, true)
			}
		})
	}
}

func TestMoveToPartialTilePortal(t *testing.T) {
	a, b := seamTile(0, 23), seamTile(0, 24)
	// Only the right half of the edge connects. The byte-encoded link
	// starts at 127/255, slightly to the left of the actual opening.
	b.Verts[0], b.Verts[3] = 64, 64
	m, q := seamQuery(t, a, b)
	lower, upper := m.GetTileAt(0, 23, 0), m.GetTileAt(0, 24, 0)
	ref := m.GetPolyRefBase(lower)
	filter := DtAllocDtQueryFilter()
	lo, split := lower.Verts[5], upper.Verts[0]
	from := [3]float32{split, 0, lo - .05}
	for _, x := range []float32{split - .01, split, split + .01} {
		to := [3]float32{x, 2, lo}
		want := to
		if x < split {
			want[1] = 0
		}
		checkSeamMove(t, q, ref, from, to, filter, want, ref, 1, x < split)
	}
}

func TestMoveToTilePortalWallVertex(t *testing.T) {
	m, q := seamQuery(t, seamTile(0, 23), seamTile(0, 24))
	lower := m.GetTileAt(0, 23, 0)
	ref := m.GetPolyRefBase(lower)
	from := [3]float32{seamSpan - .05, 0, lower.Verts[5] - .05}
	wall := [3]float32{seamSpan, 0, lower.Verts[5]}
	filter := DtAllocDtQueryFilter()
	for _, x := range []float32{seamSpan, math.Nextafter32(seamSpan, math.MaxFloat32)} {
		checkSeamMove(t, q, ref, from, [3]float32{x, 0, wall[2]}, filter, wall, ref, 1, true)
	}
}

func TestMoveToTileSeamVisitedPrefix(t *testing.T) {
	m, q := seamQuery(t, seamTile(0, 23), seamTile(0, 24))
	lower, upper := m.GetTileAt(0, 23, 0), m.GetTileAt(0, 24, 0)
	start, filter := m.GetPolyRefBase(upper), DtAllocDtQueryFilter()
	from, to := [3]float32{.65, 0, upper.Verts[2]}, [3]float32{.70, 1, lower.Verts[5]}
	var got [3]float32
	var visited [1]DtPolyRef
	var n int
	var hit bool
	move := func() DtStatus {
		return q.MoveAlongSurface(start, from[:], to[:], filter, got[:], visited[:], &n, len(visited), &hit)
	}
	if st := move(); st != DT_SUCCESS|DT_BUFFER_TOO_SMALL || n != 1 || visited[0] != start || got != to || hit {
		t.Fatalf("status=%#x result=%v hit=%v visited=%v", st, got, hit, visited[:n])
	}
	t.Run("WarmAllocations", func(t *testing.T) {
		if allocs := testing.AllocsPerRun(100, func() { move() }); allocs != 0 {
			t.Fatalf("warm movement allocated %g times", allocs)
		}
	})
}

func TestMoveAlongTileSeamRepeatedSteps(t *testing.T) {
	m, q := seamQuery(t, seamTile(0, 23), seamTile(0, 24))
	lower, upper := m.GetTileAt(0, 23, 0), m.GetTileAt(0, 24, 0)
	lo, hi := lower.Verts[5], upper.Verts[2]
	filter := DtAllocDtQueryFilter()
	ref, pos := m.GetPolyRefBase(upper), [3]float32{.65, 0, hi}
	steps := [...]float32{lo, lo - .01, lo, hi, hi + .01, hi}
	for i := 0; i < 128; i++ {
		to := [3]float32{pos[0] + .05, 0, steps[i%len(steps)]}
		var got [3]float32
		var visited [4]DtPolyRef
		var n int
		var hit bool
		st := q.MoveAlongSurface(ref, pos[:], to[:], filter, got[:], visited[:], &n, len(visited), &hit)
		if st != DT_SUCCESS || hit || got != to || n < 1 || n > 2 || visited[0] != ref {
			t.Fatalf("step %d: %v -> %v got %v, hit=%v status=%#x visited=%v", i, pos, to, got, hit, st, visited[:n])
		}
		ref, pos = visited[n-1], got
		var y float32
		if q.GetPolyHeight(ref, pos[:], &y) != DT_SUCCESS || y != 0 {
			t.Fatalf("step %d lost surface height at %v", i, pos)
		}
	}
}

func BenchmarkMoveAlongSurface(b *testing.B) {
	m, q := seamQuery(b, seamTile(0, 23), seamTile(0, 24))
	lower, upper := m.GetTileAt(0, 23, 0), m.GetTileAt(0, 24, 0)
	lo, hi := lower.Verts[5], upper.Verts[2]
	start, filter := m.GetPolyRefBase(upper), DtAllocDtQueryFilter()
	from := [3]float32{.65, 0, hi}
	for _, tc := range []struct {
		name string
		to   [3]float32
	}{
		{"Interior", [3]float32{.7, 0, hi + .05}},
		{"Cross", [3]float32{.7, 0, lo - .05}},
		{"Seam", [3]float32{.7, 0, lo}},
		{"Wall", [3]float32{-.05, 0, hi + .05}},
	} {
		b.Run(tc.name, func(b *testing.B) {
			var got [3]float32
			var visited [8]DtPolyRef
			var n int
			var hit bool
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				q.MoveAlongSurface(start, from[:], tc.to[:], filter, got[:], visited[:], &n, len(visited), &hit)
			}
		})
	}
}
