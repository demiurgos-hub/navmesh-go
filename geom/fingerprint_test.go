package geom

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/big"
	"reflect"
	"testing"
)

// referenceSum restates the documented fingerprint: the sum modulo 2^256 of
// the SHA-256 of the tag and of every record, as 64 hex digits.
func referenceSum(tag string, records [][]byte) string {
	sum := new(big.Int).SetBytes(reverse(sha256.Sum256([]byte(tag))))
	for _, record := range records {
		sum.Add(sum, new(big.Int).SetBytes(reverse(sha256.Sum256(record))))
	}
	sum.Mod(sum, new(big.Int).Lsh(big.NewInt(1), 256))
	return hex.EncodeToString(sum.FillBytes(make([]byte, 32)))
}

// reverse reads a digest as a little-endian number.
func reverse(digest [32]byte) []byte {
	out := make([]byte, 32)
	for i, b := range digest {
		out[31-i] = b
	}
	return out
}

func lengthPrefixed(record []byte, value string) []byte {
	record = binary.LittleEndian.AppendUint64(record, uint64(len(value)))
	return append(record, value...)
}

func TestFingerprintMatchesDocumentedRecords(t *testing.T) {
	transform := Translation(Vec3{X: 3, Y: math.Copysign(0, -1)})
	s := Scene{
		Assets:    []Asset{{ID: "z", Vertices: []Vec3{}, Triangles: []Triangle{}}, {ID: "a", Vertices: []Vec3{{X: math.Copysign(0, -1), Y: 2, Z: 3}, {X: 1}, {Z: 1}}, Triangles: []Triangle{{Indices: [3]uint32{0, 1, 2}, Area: 7}}}},
		Instances: []Instance{{ID: "placed", AssetID: "a", Revision: 4, Transform: transform, Disabled: true}},
		Volumes:   []Volume{{ID: "volume", Points: []Vec3{}}},
		Links:     []Link{{ID: "link<>&\n", Profiles: []string{"z", "a"}, Action: " \n"}},
	}
	before := s.Clone()
	var records [][]byte
	for _, a := range s.Assets {
		geometry := binary.LittleEndian.AppendUint64(nil, uint64(len(a.Vertices)))
		for _, v := range a.Vertices {
			for _, c := range []float64{v.X, v.Y, v.Z} {
				geometry = binary.LittleEndian.AppendUint64(geometry, math.Float64bits(c))
			}
		}
		geometry = binary.LittleEndian.AppendUint64(geometry, uint64(len(a.Triangles)))
		for _, tr := range a.Triangles {
			for _, index := range tr.Indices {
				geometry = binary.LittleEndian.AppendUint32(geometry, index)
			}
			geometry = append(geometry, tr.Area)
		}
		digest := sha256.Sum256(geometry)
		records = append(records, append(lengthPrefixed([]byte{1}, a.ID), digest[:]...))
	}
	for _, o := range s.Instances {
		record := lengthPrefixed(lengthPrefixed([]byte{2}, o.ID), o.AssetID)
		record = binary.LittleEndian.AppendUint64(record, o.Revision)
		for _, v := range o.Transform {
			record = binary.LittleEndian.AppendUint64(record, math.Float64bits(v))
		}
		records = append(records, append(record, 1))
	}
	volume := s.Volumes[0]
	volume.Points = nil
	data, err := json.Marshal(volume)
	if err != nil {
		t.Fatal(err)
	}
	records = append(records, append([]byte{3}, data...))
	link := s.Links[0]
	link.Profiles = []string{"a", "z"}
	if data, err = json.Marshal(link); err != nil {
		t.Fatal(err)
	}
	records = append(records, append([]byte{4}, data...))
	got, err := s.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	if got != referenceSum("navmesh-go source fingerprint v2\x00", records) {
		t.Fatal("persisted fingerprint representation changed")
	}
	if !reflect.DeepEqual(before, s.Clone()) {
		t.Fatal("fingerprinting reordered caller slices")
	}
	reordered := s.Clone()
	reordered.Assets[0], reordered.Assets[1] = reordered.Assets[1], reordered.Assets[0]
	reordered.Volumes[0].Points = nil
	if again, _ := reordered.Fingerprint(); again != got {
		t.Fatal("fingerprint depends on list order or on empty against absent arrays")
	}
	for name, change := range map[string]func(*Scene){
		"vertex":         func(s *Scene) { s.Assets[1].Vertices[0].X = 0 },
		"triangle area":  func(s *Scene) { s.Assets[1].Triangles[0].Area = 8 },
		"triangle order": func(s *Scene) { s.Assets[1].Triangles[0].Indices = [3]uint32{1, 0, 2} },
		"asset ID":       func(s *Scene) { s.Assets[0].ID = "y" },
		"revision":       func(s *Scene) { s.Instances[0].Revision++ },
		"transform":      func(s *Scene) { s.Instances[0].Transform[7] = 0 },
		"enabled":        func(s *Scene) { s.Instances[0].Disabled = false },
		"volume":         func(s *Scene) { s.Volumes[0].Area = 2 },
		"link":           func(s *Scene) { s.Links[0].Flags = 2 },
		"removal":        func(s *Scene) { s.Links = nil },
	} {
		changed := s.Clone()
		change(&changed)
		if other, _ := changed.Fingerprint(); other == got {
			t.Fatalf("fingerprint ignores a changed %s", name)
		}
	}
}

func TestResolveDoesNotBorrowMutableSourceArrays(t *testing.T) {
	s := Scene{Assets: []Asset{{ID: "a", Vertices: []Vec3{{}, {Z: 2}, {X: 2}}, Triangles: []Triangle{{Indices: [3]uint32{0, 1, 2}, Area: 1}}}}, Instances: []Instance{{ID: "floor", AssetID: "a", Transform: Identity()}}, Volumes: []Volume{{ID: "area", Shape: "convex", Bounds: Bounds{Min: Vec3{}, Max: Vec3{X: 2, Y: 2, Z: 2}}, Points: []Vec3{{}, {Z: 2}, {X: 2}}, Area: 1}}, Links: []Link{{ID: "link", Start: Vec3{}, End: Vec3{X: 1}, Radius: .2, Flags: 1, Profiles: []string{"z", "a"}}}}
	r, err := s.Resolve(Vec3{}, false)
	if err != nil {
		t.Fatal(err)
	}
	before, _ := json.Marshal(r)
	if r.ResolvedFingerprint != referenceResolvedFingerprint(t, r) {
		t.Fatal("resolved fingerprint wire representation changed")
	}
	s.Assets[0].Vertices[0].X = 99
	s.Assets[0].Triangles[0].Area = 63
	s.Volumes[0].Points[0].X = 99
	s.Links[0].Profiles[0] = "changed"
	after, _ := json.Marshal(r)
	if string(before) != string(after) {
		t.Fatal("resolved data aliases caller arrays")
	}
}

func TestEmptyResolvedFingerprintIsItsTag(t *testing.T) {
	for _, s := range []Scene{{}, {Assets: []Asset{{ID: "point", Vertices: []Vec3{{}}, Triangles: []Triangle{{}}}}, Instances: []Instance{{ID: "point", AssetID: "point", Transform: Identity()}}}} {
		r, err := s.Resolve(Vec3{}, false)
		if err != nil {
			t.Fatal(err)
		}
		if r.ResolvedFingerprint != referenceSum("navmesh-go resolved fingerprint v3\x00", nil) || r.Triangles != nil {
			t.Fatal("empty or degenerate geometry changed canonical representation")
		}
	}
}

// referenceResolvedFingerprint restates the documented resolved representation.
func referenceResolvedFingerprint(t *testing.T, r Resolved) string {
	t.Helper()
	var records [][]byte
	for start := 0; start < len(r.Triangles); {
		end := start
		object := sha256.New()
		for ; end < len(r.Triangles) && r.Triangles[end].ObjectID == r.Triangles[start].ObjectID; end++ {
			tr := r.Triangles[end]
			var record [81]byte
			for i, p := range tr.Vertices {
				binary.LittleEndian.PutUint64(record[24*i:], math.Float64bits(p.X))
				binary.LittleEndian.PutUint64(record[24*i+8:], math.Float64bits(p.Y))
				binary.LittleEndian.PutUint64(record[24*i+16:], math.Float64bits(p.Z))
			}
			record[72] = tr.Area
			binary.LittleEndian.PutUint64(record[73:], uint64(tr.SourceTriangle))
			object.Write(record[:])
		}
		record := lengthPrefixed([]byte{1}, r.Triangles[start].ObjectID)
		record = binary.LittleEndian.AppendUint64(record, uint64(end-start))
		records = append(records, object.Sum(record))
		start = end
	}
	for _, volume := range r.Volumes {
		data, err := json.Marshal(volume)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, append([]byte{2}, data...))
	}
	for _, link := range r.Links {
		data, err := json.Marshal(link)
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, append([]byte{3}, data...))
	}
	return referenceSum("navmesh-go resolved fingerprint v3\x00", records)
}

func TestResolvedFingerprintSeparatesObjectsAndTriangleIdentity(t *testing.T) {
	plane := Asset{ID: "a", Vertices: []Vec3{{}, {Z: 2}, {X: 2}, {X: 2, Z: 2}}, Triangles: []Triangle{{Indices: [3]uint32{0, 1, 2}, Area: 1}, {Indices: [3]uint32{2, 1, 3}, Area: 1}}}
	base := Scene{Assets: []Asset{plane}, Instances: []Instance{{ID: "left", AssetID: "a", Transform: Identity()}, {ID: "right", AssetID: "a", Transform: Translation(Vec3{X: 4})}}}
	fingerprint := func(s Scene) string {
		r, err := s.Resolve(Vec3{}, false)
		if err != nil {
			t.Fatal(err)
		}
		if want := referenceResolvedFingerprint(t, r); r.ResolvedFingerprint != want {
			t.Fatal("resolved fingerprint differs from its documented representation")
		}
		prepared, err := s.Prepare(Vec3{}, false)
		if err != nil {
			t.Fatal(err)
		}
		if prepared.Metadata().ResolvedFingerprint != r.ResolvedFingerprint {
			t.Fatal("prepared and resolved fingerprints differ")
		}
		return r.ResolvedFingerprint
	}
	want := fingerprint(base)
	renamed := base.Clone()
	renamed.Instances[1].ID = "rightmost"
	area := base.Clone()
	area.Assets[0].Triangles[1].Area = 2
	moved := base.Clone()
	moved.Instances[1].Transform[3] = 4.5
	for name, s := range map[string]Scene{"object ID": renamed, "area": area, "vertex": moved} {
		if fingerprint(s) == want {
			t.Fatalf("resolved fingerprint ignores a changed %s", name)
		}
	}
}

func TestPreparedObjectsSummarizeResolvedPlacements(t *testing.T) {
	plane := Asset{ID: "a", Vertices: []Vec3{{}, {Z: 2}, {X: 2}}, Triangles: []Triangle{{Indices: [3]uint32{0, 1, 2}, Area: 1}}}
	s := Scene{Assets: []Asset{plane}, Instances: []Instance{{ID: "b", AssetID: "a", Transform: Translation(Vec3{X: 4})}, {ID: "a", AssetID: "a", Transform: Identity()}, {ID: "off", AssetID: "a", Transform: Identity(), Disabled: true}}}
	prepared, err := s.Prepare(Vec3{}, false)
	if err != nil {
		t.Fatal(err)
	}
	objects := prepared.Objects()
	if len(objects) != 2 || objects[0].ID != "a" || objects[1].ID != "b" || objects[0].Triangles != 1 {
		t.Fatalf("objects = %+v", objects)
	}
	if objects[1].Bounds != (Bounds{Vec3{X: 4}, Vec3{X: 6, Z: 2}}) {
		t.Fatalf("bounds = %+v", objects[1].Bounds)
	}
	if objects[0].Signature == objects[1].Signature || objects[0].Signature == ([32]byte{}) {
		t.Fatal("object signatures do not identify transformed triangles")
	}
}

func TestResolveStreamsLargeArrays(t *testing.T) {
	makeScene := func(count int) Scene {
		triangles := make([]Triangle, count)
		for i := range triangles {
			triangles[i] = Triangle{Indices: [3]uint32{0, 1, 2}, Area: 1}
		}
		return Scene{Assets: []Asset{{ID: "mesh", Vertices: []Vec3{{}, {Z: 2}, {X: 2}}, Triangles: triangles}}, Instances: []Instance{{ID: "mesh", AssetID: "mesh", Transform: Identity()}}}
	}
	small, large := makeScene(8), makeScene(2048)
	r, err := large.Resolve(Vec3{}, false)
	if err != nil || len(r.Triangles) != 2048 {
		t.Fatal("large source resolution failed", err)
	}
	t.Run("ResolutionAllocations", func(t *testing.T) {
		measure := func(scene Scene) float64 {
			return testing.AllocsPerRun(5, func() {
				if _, err := scene.Resolve(Vec3{}, false); err != nil {
					panic(err)
				}
			})
		}
		few, many := measure(small), measure(large)
		if many > few+4 {
			t.Fatalf("allocation count scales with triangle count: small=%v large=%v", few, many)
		}
	})
}
