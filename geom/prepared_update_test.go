package geom

import (
	"context"
	"fmt"
	"math/rand"
	"reflect"
	"sort"
	"testing"
)

// applyReference applies changes to a plain scene the way Update documents.
func applyReference(s Scene, ch Changes) Scene {
	drop := func(ids []string, more ...string) map[string]bool {
		set := map[string]bool{}
		for _, id := range append(append([]string(nil), ids...), more...) {
			set[id] = true
		}
		return set
	}
	out := Scene{}
	set := drop(ch.RemoveAssets)
	for _, v := range ch.Assets {
		set[v.ID] = true
	}
	for _, v := range s.Assets {
		if !set[v.ID] {
			out.Assets = append(out.Assets, v)
		}
	}
	out.Assets = append(out.Assets, ch.Assets...)
	set = drop(ch.RemoveInstances)
	for _, v := range ch.Instances {
		set[v.ID] = true
	}
	for _, v := range s.Instances {
		if !set[v.ID] {
			out.Instances = append(out.Instances, v)
		}
	}
	out.Instances = append(out.Instances, ch.Instances...)
	set = drop(ch.RemoveVolumes)
	for _, v := range ch.Volumes {
		set[v.ID] = true
	}
	for _, v := range s.Volumes {
		if !set[v.ID] {
			out.Volumes = append(out.Volumes, v)
		}
	}
	out.Volumes = append(out.Volumes, ch.Volumes...)
	set = drop(ch.RemoveLinks)
	for _, v := range ch.Links {
		set[v.ID] = true
	}
	for _, v := range s.Links {
		if !set[v.ID] {
			out.Links = append(out.Links, v)
		}
	}
	out.Links = append(out.Links, ch.Links...)
	return out.Clone()
}

func sortedScene(s Scene) Scene {
	s = s.Clone()
	sort.Slice(s.Assets, func(i, j int) bool { return s.Assets[i].ID < s.Assets[j].ID })
	sort.Slice(s.Instances, func(i, j int) bool { return s.Instances[i].ID < s.Instances[j].ID })
	sort.Slice(s.Volumes, func(i, j int) bool { return s.Volumes[i].ID < s.Volumes[j].ID })
	sort.Slice(s.Links, func(i, j int) bool { return s.Links[i].ID < s.Links[j].ID })
	return s
}

func visited(t *testing.T, p *PreparedScene, box Bounds) []ResolvedTriangle {
	t.Helper()
	var out []ResolvedTriangle
	if err := p.Index().Visit(box, func(tr ResolvedTriangle) error { out = append(out, tr); return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// requireSamePrepared compares every observable result of two prepared scenes.
func requireSamePrepared(t *testing.T, step string, got, want *PreparedScene, random *rand.Rand) {
	t.Helper()
	if got.Fingerprint() != want.Fingerprint() || got.ResolvedFingerprint() != want.ResolvedFingerprint() {
		t.Fatalf("%s: fingerprints differ from a fresh preparation", step)
	}
	boxes := []Bounds{{Min: Vec3{-1e6, -1e6, -1e6}, Max: Vec3{1e6, 1e6, 1e6}}}
	for i := 0; i < 24; i++ {
		x, z := random.Float64()*60-20, random.Float64()*60-20
		boxes = append(boxes, Bounds{Vec3{x, -20, z}, Vec3{x + 5, 20, z + 5}})
	}
	// Queries run first: an adopted scene answers them without resolving all.
	rebuilt := got.NewIndex()
	for _, box := range boxes {
		found := visited(t, got, box)
		if !reflect.DeepEqual(found, visited(t, want, box)) {
			t.Fatalf("%s: query %+v differs from a fresh preparation", step, box)
		}
		var again []ResolvedTriangle
		if err := rebuilt.Visit(box, func(tr ResolvedTriangle) error { again = append(again, tr); return nil }); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(found, again) {
			t.Fatalf("%s: query %+v differs from an index built from every placement", step, box)
		}
	}
	if !reflect.DeepEqual(got.Source(), want.Source()) {
		t.Fatalf("%s: authored source differs", step)
	}
	if !reflect.DeepEqual(got.Metadata(), want.Metadata()) {
		t.Fatalf("%s: metadata differs\n%+v\n%+v", step, got.Metadata(), want.Metadata())
	}
	if !reflect.DeepEqual(got.Objects(), want.Objects()) {
		t.Fatalf("%s: objects differ", step)
	}
	if got.TriangleCount() != want.TriangleCount() {
		t.Fatalf("%s: triangle count %d != %d", step, got.TriangleCount(), want.TriangleCount())
	}
	for i := 0; i < want.TriangleCount(); i++ {
		a, _ := got.TriangleAt(i)
		b, _ := want.TriangleAt(i)
		if a != b {
			t.Fatalf("%s: triangle %d differs", step, i)
		}
	}
}

func objectMap(p *PreparedScene) map[string]ResolvedObject {
	out := map[string]ResolvedObject{}
	for _, object := range p.Objects() {
		out[object.ID] = object
	}
	return out
}

func updateFixtureAsset(id string, random *rand.Rand, degenerate bool) Asset {
	a := Asset{ID: id}
	n := 2 + random.Intn(4)
	for z := 0; z <= n; z++ {
		for x := 0; x <= n; x++ {
			a.Vertices = append(a.Vertices, Vec3{float64(x), random.Float64() * .5, float64(z)})
		}
	}
	for z := 0; z < n; z++ {
		for x := 0; x < n; x++ {
			i := uint32(z*(n+1) + x)
			a.Triangles = append(a.Triangles, Triangle{Indices: [3]uint32{i, i + uint32(n) + 1, i + 1}, Area: uint8(1 + random.Intn(3))},
				Triangle{Indices: [3]uint32{i + 1, i + uint32(n) + 1, i + uint32(n) + 2}, Area: 1})
		}
	}
	if degenerate {
		a.Triangles = append(a.Triangles, Triangle{Indices: [3]uint32{0, 0, 1}, Area: 1})
		a.Triangles[len(a.Triangles)/2].Indices = [3]uint32{2, 2, 2}
	}
	return a
}

func randomTransform(random *rand.Rand) Transform {
	tr := Translation(Vec3{random.Float64()*40 - 10, random.Float64() * 3, random.Float64()*40 - 10})
	tr[0], tr[10] = .5+random.Float64()*2, .5+random.Float64()*2
	tr[2], tr[8] = random.Float64()*.4-.2, random.Float64()*.4-.2
	if random.Intn(4) == 0 {
		tr[0] = -tr[0]
	}
	return tr
}

func TestPreparedSceneUpdateMatchesFreshPreparation(t *testing.T) {
	// The second limit makes the placement index outgrow its overlay often.
	for _, limit := range []int{placementOverlayLimit, 6} {
		t.Run(fmt.Sprintf("overlay=%d", limit), func(t *testing.T) {
			defer func(old int) { placementOverlayLimit = old }(placementOverlayLimit)
			placementOverlayLimit = limit
			testUpdateMatchesFreshPreparation(t, limit)
		})
	}
}

func testUpdateMatchesFreshPreparation(t *testing.T, limit int) {
	for _, strict := range []bool{false, true} {
		for _, adopted := range []bool{false, true} {
			for _, origin := range []Vec3{{}, {X: 13, Y: -2, Z: 7}} {
				t.Run(fmt.Sprintf("strict=%v/adopted=%v/origin=%v", strict, adopted, origin.X), func(t *testing.T) {
					shared, built := 0, 0
					random := rand.New(rand.NewSource(7))
					scene := Scene{}
					for i := 0; i < 5; i++ {
						scene.Assets = append(scene.Assets, updateFixtureAsset(fmt.Sprintf("asset-%d", i), random, !strict && i == 1))
					}
					for i := 0; i < 30; i++ {
						scene.Instances = append(scene.Instances, Instance{ID: fmt.Sprintf("object-%02d", i), AssetID: fmt.Sprintf("asset-%d", i%4), Revision: 1, Transform: randomTransform(random), Disabled: i%9 == 0})
					}
					scene.Volumes = []Volume{{ID: "paint", Shape: "box", Bounds: Bounds{Min: Vec3{}, Max: Vec3{X: 2, Y: 2, Z: 2}}, Area: 2, Priority: 1}}
					scene.Links = []Link{{ID: "door", Start: Vec3{}, End: Vec3{X: 1}, Radius: .2, Flags: 1, Profiles: []string{"b", "a"}}}
					fresh, err := scene.Prepare(origin, strict)
					if err != nil {
						t.Fatal(err)
					}
					current := fresh
					if adopted {
						if current, err = scene.PrepareAdopted(origin, strict, fresh.ResolvedFingerprint()); err != nil {
							t.Fatal(err)
						}
						if current.Fingerprint() != fresh.Fingerprint() || current.ResolvedFingerprint() != fresh.ResolvedFingerprint() {
							t.Fatal("adopted fingerprints differ")
						}
					}
					next := 100
					for step := 0; step < 120; step++ {
						var ch Changes
						pick := func() Instance { return scene.Instances[random.Intn(len(scene.Instances))] }
						switch kind := random.Intn(14); kind {
						case 0, 1:
							next++
							ch.Instances = []Instance{{ID: fmt.Sprintf("object-%02d", next), AssetID: scene.Assets[random.Intn(len(scene.Assets))].ID, Revision: 1, Transform: randomTransform(random)}}
						case 2:
							ch.RemoveInstances = []string{pick().ID}
						case 3:
							obj := pick()
							obj.Transform = randomTransform(random)
							ch.Instances = []Instance{obj}
						case 4:
							obj := pick()
							obj.Disabled = !obj.Disabled
							ch.Instances = []Instance{obj}
						case 5:
							obj := pick()
							obj.Revision++
							ch.Instances = []Instance{obj}
						case 6:
							// A gate swap: one placement replaced by another asset in place.
							obj := pick()
							obj.AssetID = scene.Assets[random.Intn(len(scene.Assets))].ID
							ch.Instances = []Instance{obj}
						case 7:
							id := scene.Assets[random.Intn(len(scene.Assets))].ID
							ch.Assets = []Asset{updateFixtureAsset(id, random, false)}
						case 8:
							next++
							ch.Assets = []Asset{updateFixtureAsset(fmt.Sprintf("asset-%d", next), random, false)}
						case 9:
							// Removes an asset together with every placement that uses it.
							if len(scene.Assets) < 3 {
								continue
							}
							id := scene.Assets[random.Intn(len(scene.Assets))].ID
							ch.RemoveAssets = []string{id}
							for _, obj := range scene.Instances {
								if obj.AssetID == id {
									ch.RemoveInstances = append(ch.RemoveInstances, obj.ID)
								}
							}
							if len(ch.RemoveInstances) == len(scene.Instances) {
								continue
							}
						case 10:
							next++
							x := random.Float64() * 10
							ch.Volumes = []Volume{{ID: fmt.Sprintf("volume-%d", next%7), Shape: "box", Bounds: Bounds{Min: Vec3{X: x}, Max: Vec3{X: x + 2, Y: 2, Z: 2}}, Area: uint8(random.Intn(4)), Priority: int32(random.Intn(3)), Disabled: random.Intn(5) == 0, Exclude: random.Intn(3) == 0}}
						case 11:
							if len(scene.Volumes) == 0 {
								continue
							}
							ch.RemoveVolumes = []string{scene.Volumes[random.Intn(len(scene.Volumes))].ID}
						case 12:
							next++
							ch.Links = []Link{{ID: fmt.Sprintf("link-%d", next%5), Start: Vec3{X: random.Float64()}, End: Vec3{X: 3, Z: random.Float64()}, Radius: .2, Flags: 1, Profiles: []string{"z", "a"}, Disabled: random.Intn(5) == 0}}
						case 13:
							if len(scene.Links) == 0 {
								continue
							}
							ch.RemoveLinks = []string{scene.Links[random.Intn(len(scene.Links))].ID}
						}
						before := current
						derived, summary, err := current.Update(ch)
						if err != nil {
							t.Fatalf("step %d: %v", step, err)
						}
						// Every version but the first derives from one whose index exists.
						switch index, previous := derived.built.Load(), before.built.Load(); {
						case index == nil:
							built++
							if step != 0 && limit > 100 {
								t.Fatalf("step %d: the placement index was not derived", step)
							}
						case previous == nil || index.base != previous.base:
							t.Fatalf("step %d: a derived placement index does not share its predecessor's tree", step)
						case len(index.added)+index.count > limit:
							t.Fatalf("step %d: the overlay holds %d placements", step, len(index.added)+index.count)
						default:
							shared++
						}
						scene = applyReference(scene, ch)
						want, err := scene.Prepare(origin, strict)
						if err != nil {
							t.Fatalf("step %d: reference: %v", step, err)
						}
						if !reflect.DeepEqual(derived.Source(), sortedScene(scene)) {
							t.Fatalf("step %d: source differs from the changed scene", step)
						}
						requireSamePrepared(t, fmt.Sprintf("step %d", step), derived, want, random)
						listed := map[string]ObjectChange{}
						for _, change := range summary.Objects {
							listed[change.ID] = change
						}
						old, now := objectMap(before), objectMap(derived)
						for id := range mergeKeys(old, now) {
							a, hadA := old[id]
							b, hasB := now[id]
							change, ok := listed[id]
							if hadA == hasB && a == b {
								continue
							}
							if !ok || (change.Before != nil) != hadA || (change.After != nil) != hasB || hadA && *change.Before != a || hasB && *change.After != b {
								t.Fatalf("step %d: summary misreports object %q", step, id)
							}
						}
						current = derived
					}
					if shared < 20 || built == 0 || limit < 100 && built < 5 {
						t.Fatalf("%d placement indexes were derived and %d built", shared, built)
					}
				})
			}
		}
	}
}

func mergeKeys(a, b map[string]ResolvedObject) map[string]bool {
	out := map[string]bool{}
	for id := range a {
		out[id] = true
	}
	for id := range b {
		out[id] = true
	}
	return out
}

func TestAdoptedSceneResolvesOnlyWhatAChangeTouches(t *testing.T) {
	random := rand.New(rand.NewSource(3))
	scene := Scene{Assets: []Asset{updateFixtureAsset("a", random, false), updateFixtureAsset("b", random, false)}}
	for i := 0; i < 40; i++ {
		scene.Instances = append(scene.Instances, Instance{ID: fmt.Sprintf("object-%02d", i), AssetID: "a", Revision: 1, Transform: Translation(Vec3{X: float64(i) * 10})})
	}
	fresh, err := scene.Prepare(Vec3{}, true)
	if err != nil {
		t.Fatal(err)
	}
	adopted, err := scene.PrepareAdopted(Vec3{}, true, fresh.ResolvedFingerprint())
	if err != nil {
		t.Fatal(err)
	}
	swapped := scene.Instances[7]
	swapped.AssetID = "b"
	next, summary, err := adopted.Update(Changes{Instances: []Instance{swapped}})
	if err != nil {
		t.Fatal(err)
	}
	if len(summary.Objects) != 1 || summary.Objects[0].Before == nil || summary.Objects[0].After == nil {
		t.Fatalf("summary = %+v", summary)
	}
	if len(visited(t, next, summary.Objects[0].After.Bounds)) == 0 {
		t.Fatal("changed placement is not queryable")
	}
	resolved, trees := 0, 0
	for _, instance := range next.instances {
		if instance.ready.Load() {
			resolved++
		}
	}
	for _, asset := range next.assets {
		if asset.tree != nil {
			trees++
		}
	}
	if resolved != 1 || trees != 1 {
		t.Fatalf("a one-placement change resolved %d placements and built %d asset trees", resolved, trees)
	}
	scene.Instances[7] = swapped
	want, err := scene.Prepare(Vec3{}, true)
	if err != nil {
		t.Fatal(err)
	}
	if next.ResolvedFingerprint() != want.ResolvedFingerprint() || next.Fingerprint() != want.Fingerprint() {
		t.Fatal("adopted update diverged from a fresh preparation")
	}
	if verified, err := next.Verified(context.Background()); err != nil || verified != next {
		t.Fatal("verification rejected an exact adopted update", err)
	}
	wrong, err := scene.PrepareAdopted(Vec3{}, true, fresh.ResolvedFingerprint())
	if err != nil {
		t.Fatal(err)
	}
	corrected, err := wrong.Verified(context.Background())
	if err != nil || corrected == wrong || corrected.ResolvedFingerprint() != want.ResolvedFingerprint() {
		t.Fatal("verification kept a fingerprint adopted from other geometry", err)
	}
}

func TestPreparedSceneUpdateRejectsInvalidChanges(t *testing.T) {
	random := rand.New(rand.NewSource(5))
	scene := Scene{Assets: []Asset{updateFixtureAsset("a", random, false), updateFixtureAsset("spare", random, false)},
		Instances: []Instance{{ID: "one", AssetID: "a", Revision: 1, Transform: Identity()}},
		Links:     []Link{{ID: "door", Start: Vec3{}, End: Vec3{X: 1}, Radius: .2, Flags: 1}}}
	prepared, err := scene.Prepare(Vec3{}, true)
	if err != nil {
		t.Fatal(err)
	}
	degenerate := updateFixtureAsset("a", random, true)
	singular := Instance{ID: "two", AssetID: "a", Transform: Transform{}}
	for name, ch := range map[string]Changes{
		"missing removal":      {RemoveInstances: []string{"absent"}},
		"empty removal":        {RemoveLinks: []string{""}},
		"duplicate removal":    {RemoveInstances: []string{"one", "one"}},
		"conflicting change":   {RemoveInstances: []string{"one"}, Instances: []Instance{scene.Instances[0]}},
		"duplicate upsert":     {Instances: []Instance{{ID: "two", AssetID: "a", Transform: Identity()}, {ID: "two", AssetID: "a", Transform: Identity()}}},
		"empty ID":             {Instances: []Instance{{AssetID: "a", Transform: Identity()}}},
		"missing asset":        {Instances: []Instance{{ID: "two", AssetID: "absent", Transform: Identity()}}},
		"singular transform":   {Instances: []Instance{singular}},
		"used asset removed":   {RemoveAssets: []string{"a"}},
		"strict degenerate":    {Assets: []Asset{degenerate}},
		"invalid asset":        {Assets: []Asset{{ID: "bad", Vertices: []Vec3{{}}, Triangles: []Triangle{{Indices: [3]uint32{0, 1, 2}}}}}},
		"invalid volume":       {Volumes: []Volume{{ID: "v", Shape: "sphere", Bounds: Bounds{Max: Vec3{X: 1, Y: 1, Z: 1}}}}},
		"invalid link":         {Links: []Link{{ID: "l", Radius: -1, Flags: 1}}},
		"removed asset reused": {RemoveAssets: []string{"spare"}, Instances: []Instance{{ID: "two", AssetID: "spare", Transform: Identity()}}},
	} {
		next, _, err := prepared.Update(ch)
		if err == nil || next != nil {
			t.Fatalf("%s accepted", name)
		}
	}
	// A rejected change leaves the scene usable and unchanged.
	want, err := scene.Prepare(Vec3{}, true)
	if err != nil {
		t.Fatal(err)
	}
	requireSamePrepared(t, "after rejections", prepared, want, random)
	if next, _, err := prepared.Update(Changes{RemoveAssets: []string{"a"}, RemoveInstances: []string{"one"}}); err != nil || next.TriangleCount() != 0 {
		t.Fatal("removing an asset with its only placement was rejected", err)
	}
}

func TestIndexSplitMatchesSortedMedian(t *testing.T) {
	random := rand.New(rand.NewSource(17))
	for _, n := range []int{0, 1, 16, 17, 33, 500, 4096} {
		for _, pattern := range []string{"random", "grid", "equal", "reversed"} {
			bounds := make([]Bounds, n)
			for i := range bounds {
				var p Vec3
				switch pattern {
				case "random":
					p = Vec3{random.Float64() * 100, random.Float64() * 5, random.Float64() * 100}
				case "grid":
					p = Vec3{float64(i % 64), 0, float64(i / 64)}
				case "reversed":
					p = Vec3{float64(n - i), 0, 0}
				}
				bounds[i] = Bounds{p, Vec3{p.X + 1 + random.Float64(), p.Y + 1, p.Z + 1 + random.Float64()}}
			}
			index := newBoundsIndex(append([]Bounds(nil), bounds...))
			seen := make([]bool, n)
			for _, node := range index.nodes {
				if node.left >= 0 {
					continue
				}
				for _, i := range index.order[node.start : node.start+node.count] {
					if seen[i] {
						t.Fatalf("%s/%d: leaf entry repeated", pattern, n)
					}
					seen[i] = true
				}
			}
			for i, ok := range seen {
				if !ok {
					t.Fatalf("%s/%d: entry %d is in no leaf", pattern, n, i)
				}
			}
			for q := 0; q < 40; q++ {
				x, z := random.Float64()*100, random.Float64()*100
				box := Bounds{Vec3{x, -1, z}, Vec3{x + 10, 10, z + 10}}
				var want []int
				for i, b := range bounds {
					if b.Intersects(box) {
						want = append(want, i)
					}
				}
				if got := index.Query(box); !reflect.DeepEqual(got, want) {
					t.Fatalf("%s/%d: query mismatch", pattern, n)
				}
			}
		}
	}
}

func indexFixture(t testing.TB, count int) (Scene, *PreparedScene) {
	t.Helper()
	random := rand.New(rand.NewSource(41))
	scene := Scene{Assets: []Asset{updateFixtureAsset("a", random, false), updateFixtureAsset("b", random, false)}}
	for i := 0; i < count; i++ {
		scene.Instances = append(scene.Instances, Instance{ID: fmt.Sprintf("object-%03d", i), AssetID: "a", Revision: 1, Transform: randomTransform(random)})
	}
	prepared, err := scene.Prepare(Vec3{}, true)
	if err != nil {
		t.Fatal(err)
	}
	return scene, prepared
}

func TestPlacementIndexIsBuiltWhenItCannotBeDerived(t *testing.T) {
	defer func(old int) { placementOverlayLimit = old }(placementOverlayLimit)
	placementOverlayLimit = 8
	scene, prepared := indexFixture(t, 40)
	moved := func(from, to int) Changes {
		var ch Changes
		for _, obj := range scene.Instances[from:to] {
			obj.Transform = Translation(Vec3{X: 3, Z: float64(from)})
			ch.Instances = append(ch.Instances, obj)
		}
		return ch
	}
	// No index exists yet, so there is none to derive from.
	next, _, err := prepared.Update(moved(0, 1))
	if err != nil || next.built.Load() != nil {
		t.Fatal("a version derived before any index existed has one", err)
	}
	base := next.Index().base
	if len(base.entries) != 40 {
		t.Fatalf("the index holds %d placements", len(base.entries))
	}
	// Four moved placements occupy eight overlay entries, the limit.
	within, _, err := next.Update(moved(10, 14))
	if err != nil || within.built.Load() == nil || within.Index().base != base {
		t.Fatal("a change within the overlay limit built a new tree", err)
	}
	if x := within.Index(); x.count != 4 || len(x.added) != 4 {
		t.Fatalf("overlay = %d gone, %d added", x.count, len(x.added))
	}
	over, _, err := within.Update(moved(20, 21))
	if err != nil || over.built.Load() != nil {
		t.Fatal("a change beyond the overlay limit was derived", err)
	}
	if x := over.Index(); x.base == base || x.count != 0 || len(x.added) != 0 || len(x.base.entries) != 40 {
		t.Fatal("the rebuilt index is not a tree of every placement")
	}
	// Verification changes no placement, so it keeps the index.
	wrong := &PreparedScene{origin: within.origin, strict: true, assets: within.assets, instances: within.instances}
	if verified, err := wrong.Verified(context.Background()); err != nil || verified == wrong || verified.built.Load() != nil {
		t.Fatal("a scene without an index verified into one with it", err)
	}
	index := wrong.Index()
	if verified, err := wrong.Verified(context.Background()); err != nil || verified == wrong || verified.built.Load() != index {
		t.Fatal("verification dropped the placement index", err)
	}
}

func TestPlacementIndexOverlayFollowsDistinctPlacements(t *testing.T) {
	scene, prepared := indexFixture(t, 40)
	prepared.Index()
	current := prepared
	// One placement swapped back and forth, as a gate does.
	for step := 0; step < 50; step++ {
		obj := scene.Instances[17]
		obj.AssetID = [2]string{"b", "a"}[step%2]
		next, _, err := current.Update(Changes{Instances: []Instance{obj}})
		if err != nil {
			t.Fatal(err)
		}
		if x := next.built.Load(); x == nil || x.count != 1 || len(x.added) != 1 {
			t.Fatalf("step %d: one swapped placement is not one gone and one added entry", step)
		}
		current = next
	}
	// Removed and disabled placements leave the index; a new one enters.
	disabled := scene.Instances[5]
	disabled.Disabled = true
	next, _, err := current.Update(Changes{
		RemoveInstances: []string{"object-017", "object-030"},
		Instances:       []Instance{disabled, {ID: "object-0170", AssetID: "b", Revision: 1, Transform: Identity()}},
	})
	if err != nil {
		t.Fatal(err)
	}
	x := next.built.Load()
	if x == nil || x.count != 3 || len(x.added) != 1 || x.added[0].instance.object.ID != "object-0170" {
		t.Fatalf("overlay after removals = %+v", x)
	}
	if !reflect.DeepEqual(x.gone, []uint64{1<<5 | 1<<17 | 1<<30}) {
		t.Fatalf("gone = %b", x.gone)
	}
	if got := current.built.Load(); got.count != 1 || got.gone[0] != 1<<17 || len(got.added) != 1 {
		t.Fatal("a derivation wrote to its predecessor's index")
	}
}

func TestDerivedPlacementIndexesLeaveReadersOfEarlierOnesUndisturbed(t *testing.T) {
	scene, prepared := indexFixture(t, 120)
	random := rand.New(rand.NewSource(43))
	boxes := []Bounds{{Min: Vec3{-1e6, -1e6, -1e6}, Max: Vec3{1e6, 1e6, 1e6}}}
	for i := 0; i < 16; i++ {
		x, z := random.Float64()*50-15, random.Float64()*50-15
		boxes = append(boxes, Bounds{Vec3{x, -20, z}, Vec3{x + 6, 20, z + 6}})
	}
	answers := func(p *PreparedScene) [][]ResolvedTriangle {
		out := make([][]ResolvedTriangle, len(boxes))
		for i, box := range boxes {
			if err := p.Index().Visit(box, func(tr ResolvedTriangle) error { out[i] = append(out[i], tr); return nil }); err != nil {
				t.Error(err)
			}
		}
		return out
	}
	versions := []*PreparedScene{prepared}
	want := [][][]ResolvedTriangle{answers(prepared)}
	first := want[0]
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if !reflect.DeepEqual(answers(prepared), first) {
				t.Error("a reader of the first version saw another version's placements")
				return
			}
		}
	}()
	current := prepared
	for step := 0; step < 200; step++ {
		obj := scene.Instances[random.Intn(len(scene.Instances))]
		switch random.Intn(3) {
		case 0:
			obj.Transform = randomTransform(random)
		case 1:
			obj.AssetID = [2]string{"a", "b"}[random.Intn(2)]
			obj.Transform = randomTransform(random)
		default:
			obj = Instance{ID: fmt.Sprintf("%s-%d", obj.ID, step), AssetID: "b", Revision: 1, Transform: randomTransform(random)}
		}
		next, _, err := current.Update(Changes{Instances: []Instance{obj}})
		if err != nil {
			t.Fatal(err)
		}
		if next.built.Load() == nil || next.built.Load().base != prepared.built.Load().base {
			t.Fatalf("step %d: the index was not derived", step)
		}
		if step%20 == 0 {
			versions, want = append(versions, next), append(want, answers(next))
		}
		current = next
	}
	close(stop)
	<-done
	for i, version := range versions {
		if !reflect.DeepEqual(answers(version), want[i]) {
			t.Fatalf("version %d answers differently after later derivations", i)
		}
	}
}
