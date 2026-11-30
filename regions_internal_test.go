package navmesh

import (
	"context"
	"os"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/qualification/worldgen"
)

// benchBundle is the bundle the snapshot benchmarks run on: the encoded bundle
// file named by NAVMESH_BENCH_BUNDLE, such as a host's navigation cache, or
// else the full-size generated terrain world.
func benchBundle(b *testing.B) artifact.Bundle {
	b.Helper()
	if path := os.Getenv("NAVMESH_BENCH_BUNDLE"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		bundle, err := artifact.Decode(data, artifact.Limits{})
		if err != nil {
			b.Fatal(err)
		}
		return bundle
	}
	f, err := worldgen.Generate(worldgen.DefaultConfig())
	if err != nil {
		b.Fatal(err)
	}
	built, err := bake.Build(context.Background(), f.Scene, f.Profiles[0])
	if err != nil {
		b.Fatal(err)
	}
	return built.Bundle
}

func reportSnapshotSize(b *testing.B, s *Snapshot) {
	polygons := 0
	for _, d := range s.dependencies {
		polygons += int(d.count)
	}
	b.ReportMetric(float64(len(s.source)), "tiles")
	b.ReportMetric(float64(polygons), "polygons")
	b.ReportMetric(float64(len(s.open)-1), "regions")
}

// BenchmarkNewSnapshot assembles every tile of the bundle, as a start does.
func BenchmarkNewSnapshot(b *testing.B) {
	bundle := benchBundle(b)
	var s *Snapshot
	var err error
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if s, err = NewSnapshot(bundle); err != nil {
			b.Fatal(err)
		}
	}
	// ResetTimer discards metrics, so report them after the loop.
	reportSnapshotSize(b, s)
}

// BenchmarkRebuildColumns replaces two neighbouring columns near the middle of
// the bundle with rebaked copies of themselves, as a live change to one object
// does, each op on the snapshot of the op before.
func BenchmarkRebuildColumns(b *testing.B) {
	bundle := benchBundle(b)
	s, err := NewSnapshot(bundle)
	if err != nil {
		b.Fatal(err)
	}
	update := bundle
	update.Tiles = nil
	var columns []artifact.TileKey
	for i := len(bundle.Tiles) / 2; i < len(bundle.Tiles) && len(columns) < 2; i++ {
		tile := bundle.Tiles[i]
		if tile.Empty || tile.Key.Layer != 0 || len(columns) == 1 && tile.Key.X != columns[0].X {
			continue
		}
		columns = append(columns, artifact.TileKey{X: tile.Key.X, Z: tile.Key.Z})
		for j := i; j < len(bundle.Tiles) && bundle.Tiles[j].Key.X == tile.Key.X && bundle.Tiles[j].Key.Z == tile.Key.Z; j++ {
			update.Tiles = append(update.Tiles, bundle.Tiles[j])
		}
	}
	if len(columns) != 2 {
		b.Skip("the bundle has no two neighbouring columns with polygons")
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		update.Revision++
		for j := range update.Tiles {
			update.Tiles[j].Revision = update.Revision
		}
		if s, err = s.RebuildColumns(update, columns, nil); err != nil {
			b.Fatal(err)
		}
	}
	reportSnapshotSize(b, s)
}

// BenchmarkLabelRegions measures joining the tiles' region components, the part
// of region labelling every snapshot repeats, and reports the label memory.
func BenchmarkLabelRegions(b *testing.B) {
	s, err := NewSnapshot(benchBundle(b))
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.labelRegions()
	}
	reportSnapshotSize(b, s)
	b.ReportMetric(float64(len(s.regions)), "components")
	b.ReportMetric(float64(4*len(s.regions)+len(s.open)), "label-bytes")
}
