package bake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/geom"
)

// workersFixture is the prepared fixture cut into one-metre tiles, so a build
// has 256 of them to hand out.
func workersFixture(strict bool) (geom.Scene, Config) {
	scene, cfg := preparedFixture(!strict)
	cfg.Strict = strict
	cfg.Settings.TileSize = 4
	return scene, cfg
}

func withoutDurations(diagnostics []TileDiagnostic) []TileDiagnostic {
	out := append([]TileDiagnostic(nil), diagnostics...)
	for i := range out {
		out[i].Duration = 0
	}
	return out
}

func TestConcurrentBuildMatchesSequentialBuild(t *testing.T) {
	for _, strict := range []bool{false, true} {
		scene, cfg := workersFixture(strict)
		all, err := TileKeys(cfg)
		if err != nil {
			t.Fatal(err)
		}
		// A subset in an order of its own: the bundle follows the request.
		var subset []artifact.TileKey
		for i := len(all) - 1; i >= 0; i -= 3 {
			subset = append(subset, all[i])
		}
		for name, keys := range map[string][]artifact.TileKey{"region": nil, "subset": subset, "one": all[:1]} {
			want, err := BuildTiles(context.Background(), scene, cfg, keys)
			if err != nil {
				t.Fatal(err)
			}
			for _, workers := range []int{2, 3, 8, 1000} {
				t.Run(fmt.Sprintf("strict=%v/%s/workers=%d", strict, name, workers), func(t *testing.T) {
					current := cfg
					current.Workers = workers
					got, err := BuildTiles(context.Background(), scene, current, keys)
					if err != nil {
						t.Fatal(err)
					}
					if !bytes.Equal(preparedBytes(t, want), preparedBytes(t, got)) {
						t.Fatal("the worker count changed the bundle")
					}
					if !reflect.DeepEqual(withoutDurations(want.Diagnostics), withoutDurations(got.Diagnostics)) || !reflect.DeepEqual(want.Sources, got.Sources) {
						t.Fatal("the worker count changed the diagnostics")
					}
				})
			}
		}
	}
}

func TestConcurrentBuildReportsTheFirstFailingTile(t *testing.T) {
	scene, cfg := workersFixture(true)
	// The ground alone fits the limit; every tile the bridge also reaches fails.
	cfg.MaxTrianglesPerTile = 2
	source, err := PrepareSource(scene, cfg.Settings.Origin, cfg.Strict)
	if err != nil {
		t.Fatal(err)
	}
	_, want := source.BuildTiles(context.Background(), cfg, nil)
	keys, _ := TileKeys(cfg)
	if want == nil || strings.Contains(want.Error(), fmt.Sprint(keys[0])) {
		t.Fatalf("the fixture needs passing tiles before its first failure: %v", want)
	}
	for _, workers := range []int{2, 3, 8, 1000} {
		for round := 0; round < 20; round++ {
			current := cfg
			current.Workers = workers
			result, err := source.BuildTiles(context.Background(), current, nil)
			if result != nil || err == nil || err.Error() != want.Error() {
				t.Fatalf("workers=%d: %v, want %v", workers, err, want)
			}
		}
	}
	current := cfg
	current.MaxTrianglesPerTile, current.Workers = 0, 8
	if _, err := source.BuildTiles(context.Background(), current, nil); err != nil {
		t.Fatal("a failed build poisoned the shared source", err)
	}
}

// countedCancelContext reports cancellation after a number of checks, from any goroutine.
type countedCancelContext struct {
	context.Context
	left atomic.Int64
}

func (c *countedCancelContext) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

func TestConcurrentBuildStopsOnCancellation(t *testing.T) {
	scene, cfg := workersFixture(true)
	cfg.Workers = 4
	source, err := PrepareSource(scene, cfg.Settings.Origin, cfg.Strict)
	if err != nil {
		t.Fatal(err)
	}
	for _, checks := range []int64{2, 40, 400} {
		ctx := &countedCancelContext{Context: context.Background()}
		ctx.left.Store(checks)
		if result, err := source.BuildTiles(ctx, cfg, nil); result != nil || !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation after %d checks: %v", checks, err)
		}
	}
	if _, err := source.BuildTiles(context.Background(), cfg, nil); err != nil {
		t.Fatal("a cancelled build poisoned the shared source", err)
	}
}

func TestBuildConcurrentlyRunsEveryIndexBelowTheLowestFailure(t *testing.T) {
	const count = 500
	for round := 0; round < 50; round++ {
		ran := make([]atomic.Bool, count)
		lowest := 100 + round
		err := buildConcurrently(8, count, func(scratch *tileScratch, i int) error {
			if scratch == nil {
				return errors.New("no scratch")
			}
			ran[i].Store(true)
			if i >= lowest && i%7 == lowest%7 {
				return fmt.Errorf("index %d", i)
			}
			return nil
		})
		if err == nil || err.Error() != fmt.Sprintf("index %d", lowest) {
			t.Fatalf("round %d: %v", round, err)
		}
		for i := 0; i < lowest; i++ {
			if !ran[i].Load() {
				t.Fatalf("round %d: index %d below the failure never ran", round, i)
			}
		}
	}
	if err := buildConcurrently(8, count, func(*tileScratch, int) error { return nil }); err != nil {
		t.Fatal(err)
	}
}

func TestBuildConcurrentlyRaisesAWorkerPanicOnTheCaller(t *testing.T) {
	defer func() {
		if p := recover(); p != "tile panic" {
			t.Fatalf("recovered %v", p)
		}
	}()
	buildConcurrently(4, 64, func(_ *tileScratch, i int) error {
		if i == 9 {
			panic("tile panic")
		}
		return nil
	})
	t.Fatal("the panic was swallowed")
}

func TestWorkerCountIsNotPartOfTheConfigurationIdentity(t *testing.T) {
	_, cfg := workersFixture(true)
	want, err := cfg.Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Workers = 8
	got, err := cfg.Fingerprint()
	if err != nil || got != want {
		t.Fatal("the worker count changed the settings fingerprint", err)
	}
	if again, err := json.Marshal(cfg); err != nil || !bytes.Equal(encoded, again) {
		t.Fatal("the worker count is serialized", err)
	}
	cfg.Workers = -1
	if cfg.Validate() == nil {
		t.Fatal("a negative worker count was accepted")
	}
}
