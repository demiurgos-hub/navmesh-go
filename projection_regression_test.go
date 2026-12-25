package navmesh_test

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"testing"

	navmesh "github.com/demiurgos-hub/navmesh-go"
	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/bake"
	"github.com/demiurgos-hub/navmesh-go/geom"
	"github.com/demiurgos-hub/navmesh-go/internal/testworld"
)

func TestProjectionDoesNotConfuseSlopeNeighborsWithStackedFloors(t *testing.T) {
	for _, tc := range []struct {
		fixture string
		point   navmesh.Vec3
	}{
		{"projection-human-slope.json", navmesh.Vec3{X: 28.132944107, Y: -.381159037, Z: -93.158912659}},
		{"projection-large-seam.json", navmesh.Vec3{X: -95.809951782, Y: -.501140177, Z: -63.994953156}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			// These are reduced baked tiles from captured terrain rehearsal
			// failures. Exact support was incorrectly tied with a neighbor
			// 6.7mm (human) or 5.0mm (large) away on the same sloping floor.
			data, err := os.ReadFile("testdata/" + tc.fixture)
			if err != nil {
				t.Fatal(err)
			}
			var bundle artifact.Bundle
			if err := json.Unmarshal(data, &bundle); err != nil {
				t.Fatal(err)
			}
			snapshot, err := navmesh.NewSnapshot(bundle)
			if err != nil {
				t.Fatal(err)
			}
			query, err := snapshot.NewQuery(navmesh.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			result := query.Project(context.Background(), tc.point, navmesh.ProjectionOptions{Horizontal: 1, Up: .8, Down: .8}, navmesh.Filter{})
			if result.Code != navmesh.Complete {
				t.Fatal(result.Status)
			}
			point := result.Surface.Position()
			if math.Abs(point.X-tc.point.X) > 1e-5 || math.Abs(point.Y-tc.point.Y) > 1e-5 || math.Abs(point.Z-tc.point.Z) > 1e-5 {
				t.Fatalf("did not retain the nearest support: got %+v want %+v", point, tc.point)
			}
		})
	}
}

func TestProjectionJoinsTileBorderHeightsWithinClimb(t *testing.T) {
	// Tiles of two flat bakes meet at X=0. Baking a step instead would slope
	// both sides of the border to one height. The bakes' MaxClimb is .4.
	flat := func(height float64) artifact.Bundle {
		t.Helper()
		_, c := testworld.Scene()
		c.Settings.TileSize = 40
		scene := geom.Scene{
			Assets:    []geom.Asset{testworld.Plane("floor", geom.Vec3{X: -8, Y: height, Z: -8}, geom.Vec3{X: 8, Y: height, Z: 8})},
			Instances: []geom.Instance{{ID: "floor", AssetID: "floor", Transform: geom.Identity()}},
		}
		result, err := bake.Build(context.Background(), scene, c)
		if err != nil {
			t.Fatal(err)
		}
		return result.Bundle
	}
	for _, tc := range []struct {
		name        string
		left, right float64
		code        navmesh.Code
	}{
		{"right higher", 0, .2, navmesh.Complete},
		{"left higher", .2, 0, navmesh.Complete},
		{"above climb", 0, .8, navmesh.Ambiguous},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle, other := flat(tc.left), flat(tc.right)
			for i := range bundle.Tiles {
				if bundle.Tiles[i].Key.X >= 0 {
					bundle.Tiles[i] = other.Tiles[i]
				}
			}
			snapshot, err := navmesh.NewSnapshot(bundle)
			if err != nil {
				t.Fatal(err)
			}
			query, err := snapshot.NewQuery(navmesh.Limits{})
			if err != nil {
				t.Fatal(err)
			}
			left, right := project(t, query, -2, tc.left, 4), project(t, query, 2, tc.right, 4)
			point := navmesh.Vec3{Y: (left.Position().Y + right.Position().Y) / 2, Z: 4}
			got := query.Project(context.Background(), point, navmesh.ProjectionOptions{Horizontal: .05, Up: 1, Down: 1}, navmesh.Filter{})
			if got.Code != tc.code {
				t.Fatalf("got %+v want %v", got.Status, tc.code)
			}
			if higher := math.Max(left.Position().Y, right.Position().Y); got.Code == navmesh.Complete && math.Abs(got.Surface.Position().Y-higher) > 1e-4 {
				t.Fatalf("selected Y %v, want the higher %v", got.Surface.Position().Y, higher)
			}
		})
	}
}
