package geom

import (
	"fmt"
	"math/rand"
	"testing"
)

// indexBenchScene places about 26,000 small objects on a grid, the size of a
// hosted open-world region.
func indexBenchScene() Scene {
	random := rand.New(rand.NewSource(29))
	scene := Scene{Assets: []Asset{updateFixtureAsset("a", random, false), updateFixtureAsset("b", random, false)}}
	for z := 0; z < 162; z++ {
		for x := 0; x < 163; x++ {
			scene.Instances = append(scene.Instances, Instance{ID: fmt.Sprintf("object-%03d-%03d", z, x), AssetID: "a", Revision: 1,
				Transform: Translation(Vec3{X: float64(x) * 8, Z: float64(z) * 8})})
		}
	}
	return scene
}

// BenchmarkPreparedIndexChange replaces one placement and then queries a
// tile-sized box around it, as a rebuild of the tiles it touches does.
func BenchmarkPreparedIndexChange(b *testing.B) {
	scene := indexBenchScene()
	fresh, err := scene.Prepare(Vec3{}, true)
	if err != nil {
		b.Fatal(err)
	}
	adopted, err := scene.PrepareAdopted(Vec3{}, true, fresh.ResolvedFingerprint())
	if err != nil {
		b.Fatal(err)
	}
	for name, prepared := range map[string]*PreparedScene{"resolved": fresh, "adopted": adopted} {
		b.Run(name, func(b *testing.B) {
			current := prepared
			swapped := scene.Instances[len(scene.Instances)/2]
			at := swapped.Transform.Point(Vec3{})
			box := Bounds{Vec3{at.X - 6, -10, at.Z - 6}, Vec3{at.X + 6, 10, at.Z + 6}}
			count := 0
			visit := func(ResolvedTriangle) error { count++; return nil }
			if err := current.Index().Visit(box, visit); err != nil || count == 0 {
				b.Fatal("empty query", err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				swapped.AssetID = [2]string{"b", "a"}[i%2]
				next, _, err := current.Update(Changes{Instances: []Instance{swapped}})
				if err != nil {
					b.Fatal(err)
				}
				count = 0
				if err := next.Index().Visit(box, visit); err != nil || count == 0 {
					b.Fatal("empty query", err)
				}
				current = next
			}
		})
	}
}
