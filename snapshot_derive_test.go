package navmesh

import (
	"bytes"
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"sync"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/detour"
	"github.com/demiurgos-hub/navmesh-go/geom"
	"github.com/demiurgos-hub/navmesh-go/internal/testworld"
)

// snapshotGraph describes a runtime mesh without slots, salts or link order:
// per tile key, each polygon's flags, area, edges and vertices, then its links
// as neighbour tile and polygon, edge, side and portal limits.
func snapshotGraph(s *Snapshot) map[string][]string {
	graph := map[string][]string{}
	for i := 0; i < int(s.mesh.GetMaxTiles()); i++ {
		tile := s.mesh.GetTile(i)
		if tile.Header == nil {
			continue
		}
		for p := range tile.Polys {
			poly := &tile.Polys[p]
			var links []string
			for j := poly.FirstLink; j != detour.DT_NULL_LINK; j = tile.Links[j].Next {
				link := tile.Links[j]
				var other *detour.DtMeshTile
				var otherPoly *detour.DtPoly
				if detour.DtStatusFailed(s.mesh.GetTileAndPolyByRef(link.Ref, &other, &otherPoly)) {
					links = append(links, "dangling")
					continue
				}
				links = append(links, fmt.Sprintf("%d,%d,%d/%d edge %d side %d %d..%d", other.Header.X, other.Header.Y, other.Header.Layer, s.mesh.DecodePolyIdPoly(link.Ref), link.Edge, link.Side, link.Bmin, link.Bmax))
			}
			sort.Strings(links)
			var verts []float32
			for v := 0; v < int(poly.VertCount); v++ {
				verts = append(verts, tile.Verts[int(poly.Verts[v])*3:int(poly.Verts[v])*3+3]...)
			}
			key := fmt.Sprintf("%d,%d,%d/%d", tile.Header.X, tile.Header.Y, tile.Header.Layer, p)
			graph[key] = append([]string{fmt.Sprint(poly.Flags, poly.AreaAndtype, poly.Neis, verts)}, links...)
		}
	}
	return graph
}

// snapshotRegions returns every polygon's region label by tile key and index.
func snapshotRegions(s *Snapshot) map[string]uint32 {
	labels := map[string]uint32{}
	for slot, d := range s.dependencies {
		for i := uint32(0); i < d.count; i++ {
			region, ok := Surface{snapshot: s, ref: d.first + detour.DtPolyRef(i)}.region()
			if !ok {
				panic("an assembled polygon has no region entry")
			}
			if tile := s.mesh.GetTile(slot); tile.Polys[i].Flags == 0 && region != 0 {
				panic("a polygon without flags has a region")
			}
			labels[fmt.Sprintf("%v/%d", d.tile.Key, i)] = region
		}
	}
	return labels
}

// requireSameNavigation compares a rebuilt snapshot with one assembled from
// scratch from the same bundle: construction bytes, runtime polygons and links,
// link states, loaded tiles, and regions up to their numbering.
func requireSameNavigation(t *testing.T, step string, got, want *Snapshot) {
	t.Helper()
	if !bytes.Equal(snapshotBytes(t, got), snapshotBytes(t, want)) {
		t.Fatalf("%s: construction data differs", step)
	}
	a, b := snapshotGraph(got), snapshotGraph(want)
	if !reflect.DeepEqual(a, b) {
		for key, links := range b {
			if !reflect.DeepEqual(a[key], links) {
				t.Fatalf("%s: polygon %s is\n%v\nassembled from scratch it is\n%v", step, key, a[key], links)
			}
		}
		t.Fatalf("%s: the rebuilt mesh has polygons an assembled one lacks", step)
	}
	if !reflect.DeepEqual(got.LinkStates(), want.LinkStates()) {
		t.Fatalf("%s: link states %+v, assembled %+v", step, got.LinkStates(), want.LinkStates())
	}
	if !reflect.DeepEqual(got.tiles, want.tiles) || got.incomplete != want.incomplete || got.columns != want.columns || got.usage != want.usage || !reflect.DeepEqual(got.linked, want.linked) || !reflect.DeepEqual(got.links, want.links) {
		t.Fatalf("%s: snapshot tables differ: incomplete %v/%v, columns %d/%d, usage %v/%v, linked %v/%v", step, got.incomplete, want.incomplete, got.columns, want.columns, got.usage, want.usage, got.linked, want.linked)
	}
	ours, theirs := snapshotRegions(got), snapshotRegions(want)
	forward, backward := map[uint32]uint32{}, map[uint32]uint32{}
	for key, region := range ours {
		other, ok := theirs[key]
		if !ok || (region == 0) != (other == 0) {
			t.Fatalf("%s: polygon %s has region %d, assembled %d", step, key, region, other)
		}
		if mapped, seen := forward[region]; seen && mapped != other {
			t.Fatalf("%s: region %d of the rebuilt snapshot spans assembled regions %d and %d", step, region, mapped, other)
		}
		if mapped, seen := backward[other]; seen && mapped != region {
			t.Fatalf("%s: assembled region %d is split into %d and %d", step, other, mapped, region)
		}
		forward[region], backward[other] = other, region
		if got.open[region] != want.open[other] {
			t.Fatalf("%s: region of %s is open=%v, assembled %v", step, key, got.open[region], want.open[other])
		}
	}
	if len(ours) != len(theirs) || len(got.open) != len(want.open) {
		t.Fatalf("%s: %d polygons in %d regions, assembled %d in %d", step, len(ours), len(got.open)-1, len(theirs), len(want.open)-1)
	}
}

// navigationAnswers runs the same projections, reachability checks and path
// searches from a seed and records everything a host can observe of them.
func navigationAnswers(t *testing.T, s *Snapshot, seed int64, bounds geom.Bounds) []string {
	t.Helper()
	random := rand.New(rand.NewSource(seed))
	q, err := s.NewQuery(Limits{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var answers []string
	var surfaces []Surface
	for i := 0; i < 40; i++ {
		point := Vec3{X: bounds.Min.X + random.Float64()*(bounds.Max.X-bounds.Min.X), Y: random.Float64() * 1.6, Z: bounds.Min.Z + random.Float64()*(bounds.Max.Z-bounds.Min.Z)}
		r := q.Project(ctx, point, ProjectionOptions{Horizontal: 1, Up: 2, Down: 2}, Filter{})
		answer := fmt.Sprintf("project %v: %d/%d", point, r.Code, r.Reason)
		if r.Code == Complete {
			tile, _ := r.Surface.Tile()
			answer += fmt.Sprintf(" at %v in %v", r.Surface.Position(), tile)
			surfaces = append(surfaces, r.Surface)
		}
		answers = append(answers, answer)
	}
	for i := 0; i < 30 && len(surfaces) > 1; i++ {
		from, to := surfaces[random.Intn(len(surfaces))], surfaces[random.Intn(len(surfaces))]
		possible := from.PathPossible(to)
		path := q.FindPath(ctx, from, to, Filter{})
		answer := fmt.Sprintf("path %v to %v: possible %d/%d, search %d/%d", from.Position(), to.Position(), possible.Code, possible.Reason, path.Code, path.Reason)
		if path.Path != nil {
			for _, corner := range path.Path.Corners() {
				answer += fmt.Sprintf(" %v", corner.Position)
				if corner.Link != nil {
					answer += fmt.Sprintf("%+v", *corner.Link)
				}
			}
			answer += fmt.Sprintf(" via %v ending %v", path.Path.Tiles(), path.Path.End().Position())
		}
		answers = append(answers, answer)
	}
	return answers
}

func requireSameAnswers(t *testing.T, step string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d answers, want %d", step, len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%s:\n%s\nassembled from scratch:\n%s", step, got[i], want[i])
		}
	}
}

// deriveFixture bakes three variants of one 6-by-6 tile world: the same uneven
// terrain and links across tile borders, with platforms in different places.
// Tiles of different variants meet with partly matching borders.
func deriveFixture(t testing.TB) ([]artifact.Bundle, geom.Bounds) {
	t.Helper()
	const size, cells = 24.0, 24
	random := rand.New(rand.NewSource(3))
	terrain := geom.Asset{ID: "terrain"}
	for z := 0; z <= cells; z++ {
		for x := 0; x <= cells; x++ {
			terrain.Vertices = append(terrain.Vertices, geom.Vec3{X: float64(x) * size / cells, Y: random.Float64() * .25, Z: float64(z) * size / cells})
		}
	}
	for z := 0; z < cells; z++ {
		for x := 0; x < cells; x++ {
			i := uint32(z*(cells+1) + x)
			terrain.Triangles = append(terrain.Triangles, geom.Triangle{Indices: [3]uint32{i, i + cells + 1, i + 1}, Area: 1}, geom.Triangle{Indices: [3]uint32{i + 1, i + cells + 1, i + cells + 2}, Area: 1})
		}
	}
	// Tiles are four meters wide; every link crosses a border.
	var links []geom.Link
	for i, at := range [][4]float64{{3.4, 2.2, 4.7, 2.3}, {11.5, 6.1, 12.6, 6.3}, {9.7, 15.4, 9.9, 16.8}, {20.4, 19.3, 19.5, 20.6}, {7.5, 9.5, 8.5, 9.5}, {15.6, 13.1, 16.5, 13.2}, {13.3, 20.4, 13.4, 19.4}} {
		links = append(links, geom.Link{ID: fmt.Sprintf("link-%d", i), Start: geom.Vec3{X: at[0], Y: .2, Z: at[1]}, End: geom.Vec3{X: at[2], Y: .2, Z: at[3]}, Radius: .4, Flags: 1, Bidirectional: i%2 == 0})
	}
	cfg := bake.DefaultConfig("derive", geom.Bounds{Min: geom.Vec3{Y: -1}, Max: geom.Vec3{X: size, Y: 6, Z: size}})
	cfg.Settings.TileSize = 20
	var variants []artifact.Bundle
	for v := 0; v < 3; v++ {
		scene := geom.Scene{Assets: []geom.Asset{terrain}, Instances: []geom.Instance{{ID: "terrain", AssetID: "terrain", Revision: 1, Transform: geom.Identity()}}, Links: links}
		for i := 0; i < 5+v; i++ {
			x, z := random.Float64()*(size-4), random.Float64()*(size-4)
			id := fmt.Sprintf("platform-%d", i)
			scene.Assets = append(scene.Assets, testworld.Plane(id, geom.Vec3{X: x, Y: 1.5, Z: z}, geom.Vec3{X: x + 1 + random.Float64()*3, Y: 1.5, Z: z + 1 + random.Float64()*3}))
			scene.Instances = append(scene.Instances, geom.Instance{ID: id, AssetID: id, Revision: 1, Transform: geom.Identity()})
		}
		built, err := bake.Build(context.Background(), scene, cfg)
		if err != nil {
			t.Fatal(err)
		}
		variants = append(variants, built.Bundle)
	}
	return variants, cfg.Settings.Bounds
}

// columnTiles returns a variant's tiles of one column, with a new revision.
func columnTiles(b artifact.Bundle, column artifact.TileKey, revision uint64) []artifact.Tile {
	var tiles []artifact.Tile
	for _, tile := range b.Tiles {
		if tile.Key.X == column.X && tile.Key.Z == column.Z {
			tile.Revision = revision
			tiles = append(tiles, tile)
		}
	}
	return tiles
}

func TestRebuiltSnapshotsMatchSnapshotsAssembledFromScratch(t *testing.T) {
	variants, bounds := deriveFixture(t)
	current, err := NewSnapshot(variants[0])
	if err != nil {
		t.Fatal(err)
	}
	attached, unreachable := 0, 0
	for _, state := range current.LinkStates() {
		if state.Available {
			attached++
		}
	}
	random := rand.New(rand.NewSource(17))
	fallbacks, unloads := 0, 0
	for step := 0; step < 60; step++ {
		name := fmt.Sprintf("step %d", step)
		update := variants[0]
		update.Revision = uint64(step + 2)
		update.Tiles = nil
		var replace, unload []artifact.TileKey
		chosen := map[artifact.TileKey]bool{}
		for i := 1 + random.Intn(4); i > 0; i-- {
			column := artifact.TileKey{X: int32(random.Intn(6)), Z: int32(random.Intn(6))}
			if chosen[column] {
				continue
			}
			chosen[column] = true
			replace = append(replace, column)
			update.Tiles = append(update.Tiles, columnTiles(variants[random.Intn(len(variants))], column, update.Revision)...)
		}
		if random.Intn(3) == 0 {
			// An unloaded column may be one of the replaced ones.
			unload = append(unload, artifact.TileKey{X: int32(random.Intn(6)), Z: int32(random.Intn(6))})
			unloads++
		}
		before := snapshotGraph(current)
		answers := navigationAnswers(t, current, int64(step), bounds)
		next, err := current.RebuildColumns(update, replace, unload)
		if err != nil {
			t.Fatal(name, err)
		}
		if !reflect.DeepEqual(before, snapshotGraph(current)) {
			t.Fatal(name, "the rebuild changed the runtime mesh of its base")
		}
		requireSameAnswers(t, name+" base", navigationAnswers(t, current, int64(step), bounds), answers)
		bundle, err := next.Bundle()
		if err != nil {
			t.Fatal(name, err)
		}
		assembled, err := NewSnapshot(bundle)
		if err != nil {
			t.Fatal(name, err)
		}
		requireSameNavigation(t, name, next, assembled)
		got, want := navigationAnswers(t, next, int64(step)+1000, bounds), navigationAnswers(t, assembled, int64(step)+1000, bounds)
		requireSameAnswers(t, name, got, want)
		for _, answer := range got {
			if bytes.Contains([]byte(answer), []byte(fmt.Sprintf("possible %d/", Unreachable))) {
				unreachable++
			}
		}
		// Unchanged tiles further than one column from every change are shared.
		for slot := 0; slot < int(current.mesh.GetMaxTiles()); slot++ {
			old, tile := current.mesh.GetTile(slot), next.mesh.GetTile(slot)
			if old.Header == nil {
				continue
			}
			far := true
			for _, column := range append(append([]artifact.TileKey(nil), replace...), unload...) {
				far = far && (old.Header.X < column.X-1 || old.Header.X > column.X+1 || old.Header.Y < column.Z-1 || old.Header.Y > column.Z+1)
			}
			if far && (next.mesh.OwnsTile(slot) || tile.Header != old.Header || &tile.Links[0] != &old.Links[0] || next.local[slot] != current.local[slot]) {
				fallbacks++
				break
			}
		}
		for _, state := range next.LinkStates() {
			if state.Available {
				attached++
			}
		}
		current = next
	}
	if fallbacks != 0 {
		t.Fatalf("%d rebuilds copied tiles far from their change", fallbacks)
	}
	if attached == 0 || unreachable == 0 || unloads == 0 {
		t.Fatalf("the fixture exercised %d attached links, %d unreachable pairs and %d unloads", attached, unreachable, unloads)
	}
	// A second layer needs one more slot than the table has, and still fits the
	// reference layout: the table grows and nothing else is rebuilt.
	column := artifact.TileKey{X: 5, Z: 5}
	update := variants[0]
	update.Revision = 1000
	update.Tiles = columnTiles(variants[1], column, update.Revision)
	upper := update.Tiles[0]
	upper.Key.Layer, upper.Parameters.TileLayer = 1, 1
	upper.Parameters.OffMeshConCount, upper.Parameters.OffMeshConVerts, upper.Parameters.OffMeshConRad, upper.Parameters.OffMeshConFlags = 0, nil, nil, nil
	upper.Parameters.OffMeshConAreas, upper.Parameters.OffMeshConDir, upper.Parameters.OffMeshConUserID = nil, nil, nil
	update.Tiles = append(update.Tiles, upper)
	// Every column must be loaded for the table to be full.
	var missing []artifact.TileKey
	for x := int32(0); x < 6; x++ {
		for z := int32(0); z < 6; z++ {
			if _, ok := current.tiles[artifact.TileKey{X: x, Z: z}]; !ok && (x != 5 || z != 5) {
				missing = append(missing, artifact.TileKey{X: x, Z: z})
				update.Tiles = append(update.Tiles, columnTiles(variants[2], artifact.TileKey{X: x, Z: z}, update.Revision)...)
			}
		}
	}
	grown, err := current.RebuildColumns(update, append(missing, column), nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := grown.Bundle()
	if err != nil {
		t.Fatal(err)
	}
	assembled, err := NewSnapshot(bundle)
	if err != nil {
		t.Fatal(err)
	}
	requireSameNavigation(t, "second layer", grown, assembled)
	far := current.mesh.GetTileAt(0, 0, 0)
	if grown.mesh.GetMaxTiles() <= current.mesh.GetMaxTiles() || grown.incomplete || len(missing) == 0 && grown.mesh.GetTileAt(0, 0, 0).Header != far.Header {
		t.Fatalf("the table has %d slots after %d", grown.mesh.GetMaxTiles(), current.mesh.GetMaxTiles())
	}
}

func TestRebuildBeyondTheReferenceLayoutAssemblesEveryTile(t *testing.T) {
	scene, cfg := testworld.Scene()
	// Four tiles fill the two slot bits exactly.
	cfg.Settings.TileSize = 40
	built, err := bake.Build(context.Background(), scene, cfg)
	if err != nil {
		t.Fatal(err)
	}
	base, err := NewSnapshot(built.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	if len(built.Bundle.Tiles) != 4 || base.mesh.Derive(5) != nil {
		t.Fatalf("the fixture has %d tiles and room for a fifth", len(built.Bundle.Tiles))
	}
	column := artifact.TileKey{X: built.Bundle.Tiles[0].Key.X, Z: built.Bundle.Tiles[0].Key.Z}
	update := built.Bundle
	update.Revision++
	update.Tiles = columnTiles(built.Bundle, column, update.Revision)
	upper := update.Tiles[0]
	upper.Key.Layer, upper.Parameters.TileLayer = 1, 1
	update.Tiles = append(update.Tiles, upper)
	before := snapshotGraph(base)
	next, err := base.RebuildColumns(update, []artifact.TileKey{column}, nil)
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := next.Bundle()
	if err != nil {
		t.Fatal(err)
	}
	assembled, err := NewSnapshot(bundle)
	if err != nil {
		t.Fatal(err)
	}
	requireSameNavigation(t, "fifth tile", next, assembled)
	if len(next.tiles) != 5 || next.mesh.GetMaxTiles() != 5 || !next.mesh.Frozen() || !reflect.DeepEqual(before, snapshotGraph(base)) {
		t.Fatal("the rebuild did not assemble a five-tile mesh beside an unchanged base")
	}
	for slot := 0; slot < int(next.mesh.GetMaxTiles()); slot++ {
		tile := next.mesh.GetTile(slot)
		for old := 0; old < int(base.mesh.GetMaxTiles()); old++ {
			if tile.Header != nil && tile.Header == base.mesh.GetTile(old).Header {
				t.Fatal("a mesh with another reference layout shares a runtime tile")
			}
		}
	}
	// The rebuilt snapshot is an ordinary base for the next change.
	update.Revision++
	update.Tiles = columnTiles(built.Bundle, column, update.Revision)
	again, err := next.RebuildColumns(update, []artifact.TileKey{column}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bundle, err = again.Bundle(); err != nil {
		t.Fatal(err)
	}
	if assembled, err = NewSnapshot(bundle); err != nil {
		t.Fatal(err)
	}
	requireSameNavigation(t, "back to four", again, assembled)
	if again.mesh.GetMaxTiles() != 5 || len(again.tiles) != 4 {
		t.Fatal("the next rebuild did not derive from the five-slot mesh")
	}
}

func TestRebuildLeavesConcurrentReadersOfItsBaseUndisturbed(t *testing.T) {
	variants, bounds := deriveFixture(t)
	base, err := NewSnapshot(variants[0])
	if err != nil {
		t.Fatal(err)
	}
	want := navigationAnswers(t, base, 5, bounds)
	stop := make(chan struct{})
	var readers sync.WaitGroup
	failed := make(chan string, 4)
	for reader := 0; reader < 4; reader++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				got := navigationAnswers(t, base, 5, bounds)
				for i := range want {
					if got[i] != want[i] {
						select {
						case failed <- got[i] + "\nbefore the rebuilds:\n" + want[i]:
						default:
						}
						return
					}
				}
			}
		}()
	}
	random := rand.New(rand.NewSource(23))
	current := base
	for step := 0; step < 40; step++ {
		column := artifact.TileKey{X: int32(random.Intn(6)), Z: int32(random.Intn(6))}
		update := variants[0]
		update.Revision = uint64(step + 2)
		update.Tiles = columnTiles(variants[1+random.Intn(2)], column, update.Revision)
		// Half of the rebuilds start from the snapshot the readers hold.
		from := current
		if step%2 == 0 {
			from = base
		}
		next, err := from.RebuildColumns(update, []artifact.TileKey{column}, nil)
		if err != nil {
			close(stop)
			readers.Wait()
			t.Fatal(err)
		}
		current = next
	}
	close(stop)
	readers.Wait()
	select {
	case difference := <-failed:
		t.Fatal("a reader of the base saw another answer during the rebuilds:\n" + difference)
	default:
	}
	requireSameAnswers(t, "base after the rebuilds", navigationAnswers(t, base, 5, bounds), want)
}
