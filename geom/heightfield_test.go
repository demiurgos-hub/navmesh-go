package geom

import (
	"math"
	"reflect"
	"testing"
)

func fieldPair(n int, diagonal Diagonal) (Scene, Scene) {
	w := n - 1
	h := &Heightfield{Resolution: uint32(n), Size: [3]float32{23, 5, 45}, Area: 3, Diagonal: diagonal, Samples: make([]float32, n*n), Surface: make([]byte, (w*w+7)/8)}
	mesh := Asset{ID: "a"}
	for i := range h.Samples {
		h.Samples[i] = float32(i%13) / 13
		mesh.Vertices = append(mesh.Vertices, Vec3{float64(i%n) * 23 / float64(w), float64(h.Samples[i]) * 5, float64(i/n) * 45 / float64(w)})
	}
	for i := 0; i < w*w; i++ {
		if i%7 == 0 || i%w < 16 && i/w < 16 {
			continue
		}
		h.Surface[i/8] |= 1 << uint(i%8)
		a := uint32(i + i/w)
		b, c, d := a+1, a+uint32(n), a+uint32(n)+1
		u, v := [3]uint32{a, c, b}, [3]uint32{b, c, d}
		if diagonal == DiagonalAD {
			u, v = [3]uint32{a, c, d}, [3]uint32{a, d, b}
		}
		mesh.Triangles = append(mesh.Triangles, Triangle{u, 3}, Triangle{v, 3})
	}
	tr := Translation(Vec3{X: 1e6, Z: 31})
	tr[0], tr[2] = -1, .2
	scene := Scene{Assets: []Asset{{ID: "a", Heightfield: h}}, Instances: []Instance{{ID: "b", AssetID: "a", Transform: tr}}}
	expanded := scene.Clone()
	expanded.Assets[0] = mesh
	return scene, expanded
}

func TestHeightfieldEquivalent(t *testing.T) {
	for _, diag := range []Diagonal{DiagonalAD, DiagonalBC} {
		for _, n := range []int{3, 34, 65} {
			s, m := fieldPair(n, diag)
			origin := Vec3{X: 1e6}
			want, err := m.Resolve(origin, true)
			if err != nil {
				t.Fatal(err)
			}
			got, err := s.Resolve(origin, true)
			if err != nil || !reflect.DeepEqual(got.Triangles, want.Triangles) || got.ResolvedFingerprint != want.ResolvedFingerprint {
				t.Fatal(n, diag, err)
			}
			p, err := s.Prepare(origin, true)
			if err != nil {
				t.Fatal(err)
			}
			s.Assets[0].Heightfield.Samples[0] = .9
			if p.Source().Assets[0].Heightfield.Samples[0] != 0 || p.TriangleCount() != len(want.Triangles) {
				t.Fatal("ownership/count")
			}
			for i, tr := range want.Triangles {
				if v, ok := p.TriangleAt(i); !ok || v != tr {
					t.Fatal(i)
				}
			}
			for _, box := range []Bounds{{Vec3{-100, -1, -10}, Vec3{100, 10, 110}}, {Vec3{-10, 2, 47}, Vec3{-5, 3, 71}}} {
				var actual, expected []ResolvedTriangle
				for _, tr := range want.Triangles {
					if tr.Bounds.Intersects(box) {
						expected = append(expected, tr)
					}
				}
				if err = p.Index().Visit(box, func(tr ResolvedTriangle) error { actual = append(actual, tr); return nil }); err != nil || !reflect.DeepEqual(actual, expected) {
					t.Fatal("query", n, diag, err)
				}
			}
		}
	}
}

func TestInvalidHeightfield(t *testing.T) {
	s, _ := fieldPair(34, DiagonalAD)
	for i, mutate := range []func(*Heightfield){
		func(h *Heightfield) { h.Resolution = math.MaxUint32 }, func(h *Heightfield) { h.Area = 64 }, func(h *Heightfield) { h.Samples[0] = float32(math.NaN()) }, func(h *Heightfield) { h.Surface = nil }, func(h *Heightfield) { h.Surface[len(h.Surface)-1] |= 128 }, func(h *Heightfield) { h.Diagonal = 3 }, func(h *Heightfield) { h.Size[2] = 0 },
	} {
		c := s.Clone()
		mutate(c.Assets[0].Heightfield)
		if _, err := c.Prepare(Vec3{}, true); err == nil {
			t.Fatal(i)
		}
	}
	s.Assets[0].Vertices = []Vec3{{}}
	if err := s.Validate(Vec3{}, true); err == nil {
		t.Fatal("mixed asset")
	}
}

func BenchmarkHeightfieldPrepare(b *testing.B) {
	s, _ := fieldPair(513, DiagonalAD)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		p, err := s.Prepare(Vec3{}, true)
		if err != nil {
			b.Fatal(err)
		}
		p.Index().Visit(Bounds{Vec3{-1e7, -1, -1}, Vec3{1e7, 10, 100}}, func(ResolvedTriangle) error { return nil })
	}
}
