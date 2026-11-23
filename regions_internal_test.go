package navmesh

import (
	"context"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/qualification/worldgen"
)

// BenchmarkLabelRegions measures relabelling the full-size terrain world, the
// work every assembly adds, and reports its polygon count and label memory.
func BenchmarkLabelRegions(b *testing.B) {
	f, err := worldgen.Generate(worldgen.DefaultConfig())
	if err != nil {
		b.Fatal(err)
	}
	built, err := bake.Build(context.Background(), f.Scene, f.Profiles[0])
	if err != nil {
		b.Fatal(err)
	}
	s, err := NewSnapshot(built.Bundle)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		s.labelRegions()
	}
	// ResetTimer discards metrics, so report them after the loop.
	b.ReportMetric(float64(len(s.regions)), "polygons")
	b.ReportMetric(float64(len(s.open)-1), "regions")
	b.ReportMetric(float64(4*len(s.regions)+len(s.open)), "label-bytes")
}
