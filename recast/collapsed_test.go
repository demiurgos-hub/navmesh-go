package recast

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"reflect"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/detour"
)

func tileParams(m *PolyMesh, d *PolyMeshDetail) detour.DtNavMeshCreateParams {
	flags := make([]uint16, m.Npolys)
	for i := range flags {
		flags[i] = 1
	}
	p := detour.DtNavMeshCreateParams{Verts: m.Verts, VertCount: int32(m.Nverts), Polys: m.Polys, PolyFlags: flags, PolyAreas: m.Areas, PolyCount: int32(m.Npolys), Nvp: int32(m.Nvp), Bmin: m.Bmin, Bmax: m.Bmax, WalkableHeight: 1.8, WalkableRadius: .4, WalkableClimb: .4, Cs: m.Cs, Ch: m.Ch, BuildBvTree: true}
	if d != nil {
		p.DetailMeshes, p.DetailVerts, p.DetailVertsCount, p.DetailTris, p.DetailTriCount = d.Meshes, d.Verts, int32(d.Nverts), d.Tris, int32(d.Ntris)
	}
	return p
}

// encodeTile fails unless the mesh is one that the runtime loads.
func encodeTile(t *testing.T, m *PolyMesh, d *PolyMeshDetail) ([]byte, int) {
	t.Helper()
	p := tileParams(m, d)
	if err := detour.ValidateCreateParams(&p); err != nil {
		t.Fatal(err)
	}
	var data []byte
	var size int
	if !detour.DtCreateNavMeshData(&p, &data, &size) {
		t.Fatal("the runtime refused the tile")
	}
	return data, size
}

func TestNarrowLaneKeepsItsWidth(t *testing.T) {
	// Tiles of an authored world, reduced to the triangles that matter. In both a
	// lane one cell wide runs between the outline of a region and a hole in it,
	// and simplification moved a wall of the outline onto the hole. The mesh had
	// a polygon without area there, which made the whole bake fail. Leaving that
	// polygon out is not enough: it was the way through the lane.
	for _, tc := range []struct {
		name     string
		from, to [2]float32 // On either side of the lane, in cells of the tile.
	}{
		{"narrow_lane_at_corner", [2]float32{58.5, 9.5}, [2]float32{60.5, 16.5}},
		{"narrow_lane_along_wall", [2]float32{25.5, 23.5}, [2]float32{46.5, 23.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/" + tc.name + ".json")
			if err != nil {
				t.Fatal(err)
			}
			var f terrainBorderTile
			if err = json.Unmarshal(data, &f); err != nil {
				t.Fatal(err)
			}
			r, err := Build(context.Background(), f.Config, f.Vertices, f.Triangles, f.Areas, f.Options)
			if err != nil {
				t.Fatal(err)
			}
			tile, size := encodeTile(t, r.Mesh, r.Detail)
			again, err := Build(context.Background(), f.Config, f.Vertices, f.Triangles, f.Areas, f.Options)
			if err != nil || !reflect.DeepEqual(r, again) {
				t.Fatalf("the same input gave another mesh: %v", err)
			}

			nav := detour.DtAllocNavMesh()
			if s := nav.Init2(tile, size, 0); detour.DtStatusFailed(s) {
				t.Fatalf("load: %x", s)
			}
			q := detour.DtAllocNavMeshQuery()
			if s := q.Init(nav, 2048); detour.DtStatusFailed(s) {
				t.Fatalf("query: %x", s)
			}
			filter := detour.DtAllocDtQueryFilter()
			var refs [2]detour.DtPolyRef
			var points [2][]float32
			for i, cell := range [][2]float32{tc.from, tc.to} {
				points[i] = make([]float32, 3)
				border := float32(f.Config.BorderSize)
				center := []float32{f.Config.Bmin[0] + (cell[0]+border)*f.Config.Cs, (f.Config.Bmin[1] + f.Config.Bmax[1]) / 2, f.Config.Bmin[2] + (cell[1]+border)*f.Config.Cs}
				q.FindNearestPoly(center, []float32{.2, 100, .2}, filter, &refs[i], points[i])
				if refs[i] == 0 {
					t.Fatalf("no surface at %v", center)
				}
			}
			path := make([]detour.DtPolyRef, 64)
			var count int
			if s := q.FindPath(refs[0], refs[1], points[0], points[1], filter, path, &count, len(path)); !detour.DtStatusSucceed(s) || detour.DtStatusDetail(s, detour.DT_PARTIAL_RESULT) {
				t.Fatalf("no path through the lane: %x", s)
			}
			corners := make([]float32, 64*3)
			var n int
			q.FindStraightPath(points[0], points[1], path[:count], count, corners, nil, nil, &n, 64, 0)
			length := 0.0
			for i := 1; i < n; i++ {
				length += math.Hypot(float64(corners[i*3]-corners[i*3-3]), float64(corners[i*3+2]-corners[i*3-1]))
			}
			direct := math.Hypot(float64(points[1][0]-points[0][0]), float64(points[1][2]-points[0][2]))
			if length > direct*1.1 {
				t.Fatalf("the path takes %.2f m where the lane needs %.2f m", length, direct)
			}
		})
	}
}

// handMesh is an unconnected mesh of the given polygons on a tile of 40 cells.
func handMesh(verts [][3]uint16, polys ...[]uint16) (*PolyMesh, *ContourSet) {
	set := &ContourSet{Width: 40, Height: 40, BorderSize: 5}
	m := &PolyMesh{Nverts: len(verts), Npolys: len(polys), Nvp: 6, MaxPolys: len(polys), Cs: .2, Ch: .1, BorderSize: 5, Bmin: [3]float32{12.8, 0, 25.6}, Bmax: [3]float32{20.8, 10, 33.6}}
	for _, v := range verts {
		m.Verts = append(m.Verts, v[:]...)
	}
	for i, p := range polys {
		row := make([]uint16, m.Nvp*2)
		for j := range row {
			row[j] = meshNullIdx
		}
		copy(row, p)
		m.Polys = append(m.Polys, row...)
		m.Regs = append(m.Regs, uint16(i+1))
		m.Areas = append(m.Areas, uint8(i+1))
	}
	return m, set
}

// linkAt returns what a mesh has beyond the edge between two positions, for the
// polygon that came from the given one of handMesh, as the area of the polygon
// there, 0 for a wall, or -1 less the direction of a portal.
func linkAt(t *testing.T, m *PolyMesh, area uint8, a, b [2]uint16) int {
	t.Helper()
	at := func(v uint16, p [2]uint16) bool { return m.Verts[int(v)*3] == p[0] && m.Verts[int(v)*3+2] == p[1] }
	for i := 0; i < m.Npolys; i++ {
		p := m.polyVerts(i)
		for j, v := range p {
			if w := p[(j+1)%len(p)]; m.Areas[i] != area || !(at(v, a) && at(w, b) || at(v, b) && at(w, a)) {
				continue
			}
			switch n := m.Polys[(i*2+1)*m.Nvp+j]; {
			case n == meshNullIdx:
				return 0
			case n&0x8000 != 0:
				return -1 - int(n&0xf)
			default:
				return int(m.Areas[n])
			}
		}
	}
	t.Fatalf("polygon %d has no edge from %v to %v", area, a, b)
	return 0
}

func TestCollapsedPolygonJoinsItsNeighbors(t *testing.T) {
	type edge struct {
		area uint8
		a, b [2]uint16
		want int
	}
	for _, tc := range []struct {
		name  string
		verts [][3]uint16
		polys [][]uint16
		// The polygons that remain, and what is beyond their edges.
		count int
		edges []edge
	}{
		// 0, 1 and 2 are on one sloping line. Polygon 2, with as many vertices as
		// fit, faces polygons 3 and 4 across polygon 1.
		{"long side", [][3]uint16{{3, 0, 10}, {12, 0, 13}, {30, 0, 19}, {1, 0, 20}, {10, 0, 28}, {20, 0, 28}, {28, 0, 26}, {10, 0, 3}, {25, 0, 5}},
			[][]uint16{{0, 2, 1}, {2, 0, 3, 4, 5, 6}, {0, 1, 7}, {1, 2, 8}}, 4,
			[]edge{{3, [2]uint16{3, 10}, [2]uint16{12, 13}, 2}, {4, [2]uint16{12, 13}, [2]uint16{30, 19}, 2}, {2, [2]uint16{3, 10}, [2]uint16{12, 13}, 3}, {2, [2]uint16{12, 13}, [2]uint16{30, 19}, 4}, {2, [2]uint16{3, 10}, [2]uint16{1, 20}, 0}}},
		// Two of them, one behind the other, and two dividing vertices.
		{"in a row", [][3]uint16{{0, 0, 20}, {10, 0, 20}, {20, 0, 20}, {30, 0, 20}, {15, 0, 35}, {5, 0, 10}, {15, 0, 10}, {25, 0, 10}},
			[][]uint16{{0, 3, 2}, {0, 2, 1}, {3, 0, 4}, {0, 1, 5}, {1, 2, 6}, {2, 3, 7}}, 6,
			[]edge{{4, [2]uint16{0, 20}, [2]uint16{10, 20}, 3}, {5, [2]uint16{10, 20}, [2]uint16{20, 20}, 3}, {6, [2]uint16{20, 20}, [2]uint16{30, 20}, 3}}},
		// On the border of the tile the neighbor gets the portals.
		{"tile border", [][3]uint16{{40, 0, 5}, {40, 0, 15}, {40, 0, 30}, {20, 0, 15}},
			[][]uint16{{0, 2, 1}, {2, 0, 3}}, 2,
			[]edge{{2, [2]uint16{40, 5}, [2]uint16{40, 15}, -3}, {2, [2]uint16{40, 15}, [2]uint16{40, 30}, -3}}},
		// A wall on one side stays a wall on the other.
		{"wall", [][3]uint16{{5, 0, 10}, {12, 0, 10}, {30, 0, 10}, {10, 0, 3}, {25, 0, 5}},
			[][]uint16{{0, 2, 1}, {0, 1, 3}, {1, 2, 4}}, 2,
			[]edge{{2, [2]uint16{5, 10}, [2]uint16{12, 10}, 0}, {3, [2]uint16{12, 10}, [2]uint16{30, 10}, 0}}},
		// A contour that passes one point twice repeats a vertex.
		{"repeated vertex", [][3]uint16{{5, 0, 10}, {20, 0, 16}, {5, 0, 30}, {25, 0, 5}},
			[][]uint16{{0, 1, 0}, {1, 0, 2}, {0, 1, 3}}, 2,
			[]edge{{2, [2]uint16{5, 10}, [2]uint16{20, 16}, 3}, {3, [2]uint16{5, 10}, [2]uint16{20, 16}, 2}}},
		// Or has two heights there.
		{"two heights", [][3]uint16{{5, 0, 10}, {20, 0, 16}, {5, 0, 30}, {25, 0, 5}, {5, 4, 10}},
			[][]uint16{{0, 1, 4}, {1, 0, 2}, {4, 1, 3}}, 2,
			[]edge{{2, [2]uint16{5, 10}, [2]uint16{20, 16}, 3}, {3, [2]uint16{5, 10}, [2]uint16{20, 16}, 2}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The order of polygons and the vertex they start at must not matter.
			for turn := 0; turn < 3; turn++ {
				var polys [][]uint16
				for _, p := range tc.polys {
					polys = append(polys, append(append([]uint16(nil), p[turn%len(p):]...), p[:turn%len(p)]...))
				}
				m, set := handMesh(tc.verts, polys...)
				if turn == 2 {
					for i, j := 0, m.Npolys-1; i < j; i, j = i+1, j-1 {
						for k := 0; k < 12; k++ {
							m.Polys[i*12+k], m.Polys[j*12+k] = m.Polys[j*12+k], m.Polys[i*12+k]
						}
						m.Regs[i], m.Regs[j] = m.Regs[j], m.Regs[i]
						m.Areas[i], m.Areas[j] = m.Areas[j], m.Areas[i]
					}
				}
				covered := meshArea(m)
				dropCollapsedPolys(m)
				if err := connectPolyMesh(set, m); err != nil {
					t.Fatal(err)
				}
				if m.Npolys != tc.count || meshArea(m) != covered {
					t.Fatalf("%d polygons cover %d, want %d that cover %d", m.Npolys, meshArea(m), tc.count, covered)
				}
				encodeTile(t, m, nil)
				for _, e := range tc.edges {
					if got := linkAt(t, m, e.area, e.a, e.b); got != e.want {
						t.Errorf("turn %d: beyond the edge of %d from %v to %v is %d, want %d", turn, e.area, e.a, e.b, got, e.want)
					}
				}
			}
		})
	}
}

func meshArea(m *PolyMesh) int {
	area := 0
	for i := 0; i < m.Npolys; i++ {
		p := m.polyVerts(i)
		for j := 2; j < len(p); j++ {
			area += m.ccw2(p[0], p[j-1], p[j])
		}
	}
	return area
}

func TestOnlyCollapsedPolygonsAreLeftOut(t *testing.T) {
	verts := [][3]uint16{{0, 0, 0}, {10, 0, 0}, {10, 0, 10}, {0, 0, 10}, {20, 0, 0}, {30, 0, 0}}
	// Nothing is left of a tile in which no polygon has an area.
	m, set := handMesh(verts, []uint16{0, 1, 4}, []uint16{4, 1, 0, 5})
	if dropCollapsedPolys(m) != 2 || connectPolyMesh(set, m) != nil || m.Npolys != 0 {
		t.Fatalf("%d polygons without area are left", m.Npolys)
	}
	// Reversed, and crossing itself so that its area cancels out.
	for _, broken := range [][]uint16{{0, 1, 2, 3}, {0, 2, 1, 3}} {
		m, set = handMesh(verts, broken)
		before := append([]uint16(nil), m.Polys...)
		if dropCollapsedPolys(m) != 0 || !reflect.DeepEqual(before, m.Polys) {
			t.Fatalf("polygon %v was changed", broken)
		}
		if err := connectPolyMesh(set, m); err != nil {
			t.Fatal(err)
		}
		if p := tileParams(m, nil); detour.ValidateCreateParams(&p) == nil {
			t.Fatalf("broken polygon %v was accepted", broken)
		}
	}
}
