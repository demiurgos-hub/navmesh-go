package artifact

import (
	"bytes"
	"crypto/sha256"
	"reflect"
	"strings"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/detour"
	"github.com/demiurgos-hub/navmesh-go/geom"
)

func filledCloneParameters() detour.DtNavMeshCreateParams {
	var p detour.DtNavMeshCreateParams
	v := reflect.ValueOf(&p).Elem()
	for i := 0; i < v.NumField(); i++ {
		if v.Field(i).Kind() == reflect.Slice {
			v.Field(i).Set(reflect.MakeSlice(v.Field(i).Type(), 2, 2))
		}
	}
	return p
}

func TestCloneOwnsEveryConstructionArray(t *testing.T) {
	p := filledCloneParameters()
	copy := cloneParameters(p)
	a, b := reflect.ValueOf(&p).Elem(), reflect.ValueOf(&copy).Elem()
	for i := 0; i < a.NumField(); i++ {
		if a.Field(i).Kind() != reflect.Slice {
			continue
		}
		x, y := a.Field(i), b.Field(i)
		if x.Index(0).Kind() == reflect.Float32 {
			x.Index(0).SetFloat(3)
			y.Index(1).SetFloat(7)
		} else {
			x.Index(0).SetUint(3)
			y.Index(1).SetUint(7)
		}
		if !y.Index(0).IsZero() || !x.Index(1).IsZero() {
			t.Fatalf("construction array %s aliases", a.Type().Field(i).Name)
		}
	}
}

func TestCloneLimitAccountingMatchesPortableWire(t *testing.T) {
	b := Bundle{WorldID: "world", Tiles: []Tile{{Parameters: filledCloneParameters(), Layers: []Layer{{Heights: []uint8{1, 2, 3}, Areas: []uint8{1, 2, 3}, Connections: []uint8{1, 2, 3}}}}}, Links: []geom.Link{{ID: "link", Action: "action", Profiles: []string{"z", "human"}}}}
	c := codec{w: new(bytes.Buffer)}
	c.w.WriteString(magic)
	major, minor, features := uint16(1), uint16(0), uint32(0)
	c.value(&major)
	c.value(&minor)
	c.value(&features)
	upstream, producer := UpstreamRevision, ProducerVersion
	c.str(&upstream)
	c.str(&producer)
	c.bundle(&b, DefaultLimits())
	if c.err != nil {
		t.Fatal(c.err)
	}
	limits := DefaultLimits()
	limits.MaxBytes = uint64(c.w.Len() + sha256.Size)
	limits.MaxElements = 40
	if err := cloneLimitsWith(b, limits); err != nil {
		t.Fatal("exact wire limits rejected", err)
	}
	limits.MaxBytes--
	if cloneLimitsWith(b, limits) == nil {
		t.Fatal("wire byte limit ignored")
	}
	limits = DefaultLimits()
	limits.MaxElements = 39
	if cloneLimitsWith(b, limits) == nil {
		t.Fatal("aggregate element limit ignored")
	}
	b.Links[0].Action = strings.Repeat("x", (1<<20)+1)
	if cloneLimits(b) == nil {
		t.Fatal("string limit ignored")
	}
}

func TestUsageOfPartsMatchesTheWholeBundle(t *testing.T) {
	tile := Tile{Parameters: filledCloneParameters(), Layers: []Layer{{Heights: []uint8{1, 2, 3}, Areas: []uint8{1, 2, 3}, Connections: []uint8{1, 2, 3}}}}
	empty := Tile{Key: TileKey{X: 1}, Empty: true, Layers: []Layer{{Heights: []uint8{1}, Areas: []uint8{1}, Connections: []uint8{1}}, {}}}
	for name, b := range map[string]Bundle{
		"metadata": {WorldID: "world", Settings: Settings{Partition: "watershed"}},
		"tiles":    {WorldID: "world", Tiles: []Tile{tile, empty, {Key: TileKey{X: 2}, Empty: true}}},
		"links":    {WorldID: "w", Profile: geom.Profile{ID: "human"}, Tiles: []Tile{empty}, Links: []geom.Link{{ID: "link", Action: "action", Profiles: []string{"z", "human"}}, {ID: "other"}}},
	} {
		usage := b.MetadataUsage()
		for _, tile := range b.Tiles {
			usage = usage.Add(TileUsage(tile))
		}
		exact := Limits{MaxBytes: usage.Bytes, MaxTiles: uint64(len(b.Tiles)), MaxElements: usage.Elements}
		if err := cloneLimitsWith(b, exact); err != nil {
			t.Fatal(name, "the summed usage is below the bundle's", err)
		}
		if err := usage.Within(exact, len(b.Tiles)); err != nil {
			t.Fatal(name, err)
		}
		for _, less := range []Limits{{exact.MaxBytes - 1, exact.MaxTiles, exact.MaxElements}, {exact.MaxBytes, exact.MaxTiles, exact.MaxElements - 1}} {
			if usage.Elements == 0 && less.MaxElements != 0 {
				continue
			}
			want := cloneLimitsWith(b, less)
			got := usage.Within(less, len(b.Tiles))
			if want == nil || got == nil || want.Error() != got.Error() {
				t.Fatalf("%s: the bundle reports %v, its summed usage %v", name, want, got)
			}
		}
		if len(b.Tiles) > 0 {
			less := Limits{exact.MaxBytes, exact.MaxTiles - 1, exact.MaxElements}
			if want, got := cloneLimitsWith(b, less), usage.Within(less, len(b.Tiles)); want == nil || got == nil || want.Error() != got.Error() {
				t.Fatalf("%s: the bundle reports %v for its tile count, its summed usage %v", name, want, got)
			}
			if usage.Sub(TileUsage(b.Tiles[0])).Add(TileUsage(b.Tiles[0])) != usage {
				t.Fatal(name, "removing a tile's usage is not exact")
			}
		}
	}
}
