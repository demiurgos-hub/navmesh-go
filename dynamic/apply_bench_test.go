package dynamic_test

import (
	"context"
	"fmt"
	"math/rand"
	"runtime"
	"strings"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/dynamic"
	"github.com/demiurgos-hub/navmesh-go/geom"
)

// benchGrid is a flat n-by-n quad grid spanning size meters around the origin.
func benchGrid(id string, n int, size, y float64) geom.Asset {
	a := geom.Asset{ID: id, Vertices: make([]geom.Vec3, 0, (n+1)*(n+1)), Triangles: make([]geom.Triangle, 0, 2*n*n)}
	for z := 0; z <= n; z++ {
		for x := 0; x <= n; x++ {
			a.Vertices = append(a.Vertices, geom.Vec3{X: (float64(x)/float64(n) - .5) * size, Y: y, Z: (float64(z)/float64(n) - .5) * size})
		}
	}
	for z := 0; z < n; z++ {
		for x := 0; x < n; x++ {
			i := uint32(z*(n+1) + x)
			a.Triangles = append(a.Triangles, geom.Triangle{Indices: [3]uint32{i, i + uint32(n) + 1, i + 1}, Area: 1}, geom.Triangle{Indices: [3]uint32{i + 1, i + uint32(n) + 1, i + uint32(n) + 2}, Area: 1})
		}
	}
	return a
}

// largeScene is a source the size of a streamed game map: two terrains of a
// million triangles, a hundred props of ten thousand, and thirty thousand
// placements over two kilometers. The gate placement has a closed and an open
// state; the scene holds the closed one.
func largeScene() (scene geom.Scene, closed, open geom.Instance) {
	random := rand.New(rand.NewSource(1))
	scene = geom.Scene{Assets: []geom.Asset{benchGrid("terrain-0", 707, 2000, 0), benchGrid("terrain-1", 707, 2000, -40)}}
	scene.Instances = []geom.Instance{{ID: "terrain-0", AssetID: "terrain-0", Transform: geom.Identity()}, {ID: "terrain-1", AssetID: "terrain-1", Transform: geom.Identity()}}
	for i := 0; i < 100; i++ {
		scene.Assets = append(scene.Assets, benchGrid(fmt.Sprintf("prop-%03d", i), 70, 2+random.Float64()*4, .5))
	}
	for i := 0; i < 30000; i++ {
		x, z := random.Float64()*1900-950, random.Float64()*1900-950
		if x > -40 && x < 40 && z > -40 && z < 40 {
			x += 100
		}
		scene.Instances = append(scene.Instances, geom.Instance{ID: fmt.Sprintf("prop-%05d", i), AssetID: fmt.Sprintf("prop-%03d", i%100), Transform: geom.Translation(geom.Vec3{X: x, Z: z})})
	}
	closed = geom.Instance{ID: "gate", AssetID: "prop-000", Transform: geom.Translation(geom.Vec3{X: 3, Z: 3})}
	open = geom.Instance{ID: "gate", AssetID: "prop-001", Transform: geom.Translation(geom.Vec3{X: 3, Z: 3})}
	scene.Instances = append(scene.Instances, closed)
	// Revisions are part of the source fingerprint; a dynamic world assigns one.
	for i := range scene.Instances {
		scene.Instances[i].Revision = 1
	}
	return scene, closed, open
}

func largeConfig(half float64) bake.Config {
	c := bake.DefaultConfig("large", geom.Bounds{Min: geom.Vec3{X: -half, Y: -2, Z: -half}, Max: geom.Vec3{X: half, Y: 6, Z: half}})
	c.Settings.CellSize, c.Settings.TileSize, c.Strict = .25, 32, true
	return c
}

// largeWorld bakes a 32 m region of largeScene. It is adopted, so nothing but
// the benchmarked change resolves any placement.
func largeWorld(b *testing.B) (*dynamic.World, geom.Instance, geom.Instance) {
	b.Helper()
	scene, closed, open := largeScene()
	c := largeConfig(16)
	source, err := bake.PrepareAdoptedSource(scene, c.Settings.Origin, c.Strict, strings.Repeat("0", 64))
	if err != nil {
		b.Fatal(err)
	}
	result, err := source.BuildTiles(context.Background(), c, nil)
	if err != nil {
		b.Fatal(err)
	}
	w, err := dynamic.Adopt(context.Background(), scene, c, result.Bundle)
	if err != nil {
		b.Fatal(err)
	}
	return w, closed, open
}

// BenchmarkApplySmallChange swaps one placement's asset in a large source, as a
// gate changing state does. Apply alone covers validation, resolution, both
// fingerprints and dirty-column selection; Publish adds the rebuild of the
// dirty columns and the replacement snapshot.
func BenchmarkApplySmallChange(b *testing.B) {
	w, closed, open := largeWorld(b)
	states := []geom.Instance{open, closed}
	b.Run("Apply", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := w.Apply(dynamic.Changes{Instances: []geom.Instance{states[i%2]}}); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("Publish", func(b *testing.B) {
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			if _, err := w.Apply(dynamic.Changes{Instances: []geom.Instance{states[i%2]}}); err != nil {
				b.Fatal(err)
			}
			candidate, err := w.Prepare(context.Background())
			if err != nil {
				b.Fatal(err)
			}
			if err = w.Commit(candidate); err != nil {
				b.Fatal(err)
			}
		}
	})
}

// BenchmarkBuildTilesWorkers bakes the 1024 tiles of a 256 m region of
// largeScene on one goroutine and on every processor. The source is adopted
// and a first build indexes the assets the region reaches, so each op is the
// tile bake alone.
func BenchmarkBuildTilesWorkers(b *testing.B) {
	scene, _, _ := largeScene()
	c := largeConfig(128)
	source, err := bake.PrepareAdoptedSource(scene, c.Settings.Origin, c.Strict, strings.Repeat("0", 64))
	if err != nil {
		b.Fatal(err)
	}
	c.Workers = runtime.GOMAXPROCS(0)
	if _, err = source.BuildTiles(context.Background(), c, nil); err != nil {
		b.Fatal(err)
	}
	for _, workers := range []int{1, runtime.GOMAXPROCS(0)} {
		b.Run(fmt.Sprintf("workers=%d", workers), func(b *testing.B) {
			c.Workers = workers
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				if _, err := source.BuildTiles(context.Background(), c, nil); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
