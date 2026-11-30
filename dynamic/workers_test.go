package dynamic_test

import (
	"bytes"
	"context"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/dynamic"
	"github.com/demiurgos-hub/navmesh-go/geom"
	"github.com/demiurgos-hub/navmesh-go/internal/testworld"
)

func publishedBytes(t *testing.T, w *dynamic.World) []byte {
	t.Helper()
	bundle, err := w.Snapshot().Bundle()
	if err != nil {
		t.Fatal(err)
	}
	data, err := artifact.Encode(bundle)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestWorkerCountChangesNeitherBundleNorCheckpoint(t *testing.T) {
	scene, c := testworld.Scene()
	// Two-metre tiles give the pool 64 of them.
	c.Settings.TileSize = 10
	sequential, err := dynamic.New(context.Background(), scene, c)
	if err != nil {
		t.Fatal(err)
	}
	c.Workers = 4
	concurrent, err := dynamic.New(context.Background(), scene, c)
	if err != nil {
		t.Fatal(err)
	}
	same := func(step string) {
		t.Helper()
		if !bytes.Equal(publishedBytes(t, sequential), publishedBytes(t, concurrent)) {
			t.Fatalf("%s: the worker count changed the published bundle", step)
		}
		a, err := sequential.Checkpoint("checkpoint")
		if err != nil {
			t.Fatal(err)
		}
		b, err := concurrent.Checkpoint("checkpoint")
		if err != nil || !bytes.Equal(a, b) {
			t.Fatalf("%s: the worker count changed the checkpoint: %v", step, err)
		}
	}
	same("initial bake")
	if concurrent.SetWorkers(-1) == nil {
		t.Fatal("a negative worker count was accepted")
	}
	if _, config, _ := concurrent.Desired(); config.Workers != 4 {
		t.Fatalf("a rejected count replaced the world's: %d", config.Workers)
	}
	if err = concurrent.SetWorkers(3); err != nil {
		t.Fatal(err)
	}
	if _, config, _ := concurrent.Desired(); config.Workers != 3 {
		t.Fatalf("the world reports %d workers", config.Workers)
	}
	wall := testworld.Plane("wall", geom.Vec3{X: -7, Y: 1, Z: -7}, geom.Vec3{X: 7, Y: 1, Z: 7})
	for _, changes := range []dynamic.Changes{
		{RemoveInstances: []string{"bridge-instance"}},
		{Assets: []geom.Asset{wall}, Instances: []geom.Instance{{ID: "wall", AssetID: "wall", Transform: geom.Identity()}}},
	} {
		for _, w := range []*dynamic.World{sequential, concurrent} {
			if _, err = w.Apply(changes); err != nil {
				t.Fatal(err)
			}
			commit(t, w)
		}
		same("live change")
	}
}
