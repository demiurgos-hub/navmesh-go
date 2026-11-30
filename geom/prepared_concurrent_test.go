package geom

import (
	"fmt"
	"math/rand"
	"testing"
)

func concurrentFixture(random *rand.Rand, instances int) Scene {
	var s Scene
	for i := 0; i < 6; i++ {
		s.Assets = append(s.Assets, updateFixtureAsset(fmt.Sprintf("asset-%d", i), random, i%3 == 0))
	}
	for i := 0; i < instances; i++ {
		s.Instances = append(s.Instances, Instance{ID: fmt.Sprintf("object-%03d", random.Intn(1e6)*1000+i), AssetID: fmt.Sprintf("asset-%d", random.Intn(6)),
			Transform: randomTransform(random), Disabled: random.Intn(9) == 0})
	}
	s.Volumes = []Volume{{ID: "paint", Shape: "box", Bounds: Bounds{Min: Vec3{1, -1, 1}, Max: Vec3{3, 1, 3}}, Area: 2}}
	s.Links = []Link{{ID: "ladder", Start: Vec3{1, 0, 1}, End: Vec3{2, 3, 2}, Radius: .4, Flags: 1}}
	return s
}

func TestPrepareConcurrentMatchesPrepare(t *testing.T) {
	random := rand.New(rand.NewSource(7))
	origin := Vec3{3, -1, 2}
	for _, instances := range []int{0, 1, 5, 200} {
		scene := concurrentFixture(random, instances)
		want, err := scene.Prepare(origin, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, workers := range []int{0, 2, 3, 8, 1000} {
			got, err := scene.PrepareConcurrent(origin, false, workers)
			if err != nil {
				t.Fatal(err)
			}
			requireSamePrepared(t, fmt.Sprintf("instances=%d workers=%d", instances, workers), got, want, random)
		}
	}
}

func TestPrepareConcurrentReportsTheFirstFailureInIDOrder(t *testing.T) {
	random := rand.New(rand.NewSource(11))
	// Strict preparation rejects every placement of a degenerate asset; several
	// fail, and each names itself in its error.
	scene := concurrentFixture(random, 200)
	_, want := scene.Prepare(Vec3{}, true)
	if want == nil {
		t.Fatal("the fixture has no failing placement")
	}
	for _, workers := range []int{2, 3, 8, 1000} {
		for round := 0; round < 20; round++ {
			prepared, err := scene.PrepareConcurrent(Vec3{}, true, workers)
			if prepared != nil || err == nil || err.Error() != want.Error() {
				t.Fatalf("workers=%d: %v, want %v", workers, err, want)
			}
		}
	}
}
