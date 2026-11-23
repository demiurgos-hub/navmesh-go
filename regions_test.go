package navmesh_test

import (
	"context"
	"math/rand"
	"testing"

	navmesh "github.com/demiurgos-hub/navmesh-go"
	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/dynamic"
	"github.com/demiurgos-hub/navmesh-go/geom"
	"github.com/demiurgos-hub/navmesh-go/internal/testworld"
	"github.com/demiurgos-hub/navmesh-go/qualification/worldgen"
)

// The fixture's ground and raised bridge share no link unless a test adds one.
var (
	groundWest = geom.Vec3{X: -7, Y: .1, Z: 5}
	groundEast = geom.Vec3{X: 5, Y: .1, Z: 5}
	bridgeEast = geom.Vec3{X: 3, Y: 3.1, Z: 0}
)

func possible(t *testing.T, s *navmesh.Snapshot, a, b geom.Vec3) navmesh.Code {
	t.Helper()
	q, err := s.NewQuery(navmesh.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return project(t, q, a.X, a.Y, a.Z).PathPossible(project(t, q, b.X, b.Y, b.Z)).Code
}

func linkedWorld(t *testing.T, links ...geom.Link) *dynamic.World {
	t.Helper()
	scene, cfg := testworld.Scene()
	scene.Links = links
	w, err := dynamic.New(context.Background(), scene, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func publish(t *testing.T, w *dynamic.World) {
	t.Helper()
	c, err := w.Prepare(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err = w.Commit(c); err != nil {
		t.Fatal(err)
	}
}

func stairs(bidirectional bool) geom.Link {
	return geom.Link{ID: "stairs", Revision: 1, Start: geom.Vec3{X: -3, Y: .1}, End: geom.Vec3{X: -3, Y: 3.1}, Radius: .4, Area: 2, Flags: 1, Bidirectional: bidirectional}
}

func TestPathPossibleSeparatesUnlinkedFloors(t *testing.T) {
	s, q := setup(t)
	if got := possible(t, s, groundWest, groundEast); got != navmesh.Complete {
		t.Fatalf("ground to ground: %v", got)
	}
	if got := possible(t, s, groundWest, bridgeEast); got != navmesh.Unreachable {
		t.Fatalf("ground to bridge: %v", got)
	}
	a, b := project(t, q, groundWest.X, groundWest.Y, groundWest.Z), project(t, q, bridgeEast.X, bridgeEast.Y, bridgeEast.Z)
	if r := q.FindPath(context.Background(), a, b, navmesh.Filter{}); r.Code == navmesh.Complete {
		t.Fatal("search joined floors that regions separate")
	}
}

func TestPathPossibleFollowsAuthoredLinks(t *testing.T) {
	two := linkedWorld(t, stairs(true)).Snapshot()
	if got := possible(t, two, groundWest, bridgeEast); got != navmesh.Complete {
		t.Fatalf("two-way link: %v", got)
	}
	// Regions ignore direction, as A* flood fill does: the reverse of a one-way
	// link is possible although the search fails.
	one := linkedWorld(t, stairs(false)).Snapshot()
	if got := possible(t, one, bridgeEast, groundWest); got != navmesh.Complete {
		t.Fatalf("one-way link reversed: %v", got)
	}
	disabled := stairs(true)
	disabled.Disabled = true
	if got := possible(t, linkedWorld(t, disabled).Snapshot(), groundWest, bridgeEast); got != navmesh.Unreachable {
		t.Fatalf("disabled link: %v", got)
	}
	excluded := stairs(true)
	excluded.Profiles = []string{"giant"}
	if got := possible(t, linkedWorld(t, excluded).Snapshot(), groundWest, bridgeEast); got != navmesh.Unreachable {
		t.Fatalf("profile-excluded link: %v", got)
	}
}

func TestPathPossibleRelabelsRebuiltSnapshots(t *testing.T) {
	w := linkedWorld(t, stairs(true))
	old := w.Acquire()
	defer old.Release()
	if _, err := w.Apply(dynamic.Changes{RemoveLinks: []string{"stairs"}}); err != nil {
		t.Fatal(err)
	}
	publish(t, w)
	if got := possible(t, w.Snapshot(), groundWest, bridgeEast); got != navmesh.Unreachable {
		t.Fatalf("after removal: %v", got)
	}
	if got := possible(t, old.Snapshot, groundWest, bridgeEast); got != navmesh.Complete {
		t.Fatalf("retained snapshot changed: %v", got)
	}
}

func TestPathPossibleRejectsForeignAndInvalidSurfaces(t *testing.T) {
	_, q := setup(t)
	_, other := setup(t)
	a := project(t, q, groundWest.X, groundWest.Y, groundWest.Z)
	b := project(t, other, groundEast.X, groundEast.Y, groundEast.Z)
	if got := a.PathPossible(b).Code; got != navmesh.Stale {
		t.Fatalf("foreign surface: %v", got)
	}
	if got := a.PathPossible(navmesh.Surface{}).Code; got != navmesh.Stale {
		t.Fatalf("zero surface: %v", got)
	}
	if got := (navmesh.Surface{}).PathPossible(navmesh.Surface{}).Code; got != navmesh.Stale {
		t.Fatalf("two zero surfaces: %v", got)
	}
}

func TestPathPossibleReportsUnloadedColumns(t *testing.T) {
	unload := func(column int32) *navmesh.Snapshot {
		scene, cfg := testworld.Scene()
		w, err := dynamic.New(context.Background(), scene, cfg)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := bake.TileKeys(cfg)
		if err != nil {
			t.Fatal(err)
		}
		var selected []artifact.TileKey
		for _, key := range keys {
			if key.X == column {
				selected = append(selected, key)
			}
		}
		if _, err = w.SetLoaded(selected, false); err != nil {
			t.Fatal(err)
		}
		publish(t, w)
		return w.Snapshot()
	}
	// Columns are 6.4 m wide: x=-1 spans [-6.4, 0) and splits the ground.
	split := unload(-1)
	if got := possible(t, split, groundWest, groundEast); got != navmesh.Unloaded {
		t.Fatalf("ground split by an unloaded column: %v", got)
	}
	// x=-2 spans the west edge; the bridge never reaches it, so it stays closed.
	edge := unload(-2)
	if got := possible(t, edge, groundEast, bridgeEast); got != navmesh.Unreachable {
		t.Fatalf("closed bridge beside open ground: %v", got)
	}
	if got := possible(t, edge, groundEast, geom.Vec3{X: -5, Y: .1, Z: 5}); got != navmesh.Complete {
		t.Fatalf("loaded ground: %v", got)
	}
}

// TestPathPossibleAgreesWithExhaustiveSearch checks both directions on a
// qualification world with only two-way links: Unreachable must never complete,
// and Complete must complete when the search is not limited.
func TestPathPossibleAgreesWithExhaustiveSearch(t *testing.T) {
	if testing.Short() {
		t.Skip("bakes a qualification world")
	}
	c := worldgen.DefaultConfig()
	c.Family, c.HalfExtent = "multilevel", 64
	f, err := worldgen.Generate(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range f.Scene.Links {
		if !l.Bidirectional {
			t.Fatalf("fixture link %s is one-way", l.ID)
		}
	}
	built, err := bake.Build(context.Background(), f.Scene, f.Profiles[0])
	if err != nil {
		t.Fatal(err)
	}
	s, err := navmesh.NewSnapshot(built.Bundle)
	if err != nil {
		t.Fatal(err)
	}
	q, err := s.NewQuery(navmesh.Limits{Nodes: 65535, PathPolygons: 65535, Corners: 65535})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	random := rand.New(rand.NewSource(1))
	var surfaces []navmesh.Surface
	for len(surfaces) < 160 {
		p := geom.Vec3{X: (random.Float64()*2 - 1) * c.HalfExtent, Y: 0, Z: (random.Float64()*2 - 1) * c.HalfExtent}
		for _, y := range []float64{-20, 0, 4, 8, 12} {
			p.Y = y
			if r := q.Project(ctx, p, navmesh.ProjectionOptions{Horizontal: 1, Up: 2, Down: 2}, navmesh.Filter{}); r.Code == navmesh.Complete {
				surfaces = append(surfaces, r.Surface)
			}
		}
	}
	counts := map[navmesh.Code]int{}
	for i := 0; i+1 < len(surfaces); i += 2 {
		a, b := surfaces[i], surfaces[i+1]
		code := a.PathPossible(b).Code
		counts[code]++
		path := q.FindPath(ctx, a, b, navmesh.Filter{})
		switch code {
		case navmesh.Unreachable:
			if path.Code == navmesh.Complete {
				t.Fatalf("unreachable pair %v -> %v completed", a.Position(), b.Position())
			}
		case navmesh.Complete:
			if path.Code != navmesh.Complete {
				t.Fatalf("possible pair %v -> %v: %+v", a.Position(), b.Position(), path.Status)
			}
		default:
			t.Fatalf("pair %v -> %v: %v", a.Position(), b.Position(), code)
		}
	}
	if counts[navmesh.Complete] == 0 || counts[navmesh.Unreachable] == 0 {
		t.Fatalf("sample does not exercise both outcomes: %v", counts)
	}
	t.Logf("outcomes %v", counts)
}

func BenchmarkPathPossible(b *testing.B) {
	_, q := setup(b)
	from, to := project(b, q, groundWest.X, groundWest.Y, groundWest.Z), project(b, q, bridgeEast.X, bridgeEast.Y, bridgeEast.Z)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		from.PathPossible(to)
	}
}
