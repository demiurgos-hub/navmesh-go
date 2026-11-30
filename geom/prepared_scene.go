package geom

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"math"
	"sort"
	"sync"
	"sync/atomic"
)

// PreparedScene owns validated canonical assets and their placements without
// retaining a transformed triangle copy for every instance. It is immutable and
// safe to share. Use Scene.Prepare to construct it and Update to derive the
// next version: versions share every unchanged asset, its search tree and every
// unchanged placement, so a change costs time in proportion to what it touches.
type PreparedScene struct {
	origin Vec3
	strict bool
	// Authored elements in ID order; instances include disabled ones.
	assets    []*preparedAsset
	instances []*preparedInstance
	volumes   []Volume
	links     []Link
	// Enabled region-local annotations in Resolve's order.
	localVolumes []Volume
	localLinks   []Link
	linkKeys     map[uint32]string
	source       digestSum
	resolved     digestSum
	// capacity counts the asset triangles of enabled instances.
	capacity int

	allOnce     sync.Once
	first       []int
	diagnostics []Diagnostic
	indexOnce   sync.Once
	index       *PreparedIndex
}

// preparedAsset is one immutable asset shared by every version that holds it.
type preparedAsset struct {
	Asset
	digest [32]byte
	record [32]byte
	// bounds encloses the vertices of every triangle in asset space.
	bounds   Bounds
	treeOnce sync.Once
	tree     *Index
}

func newPreparedAsset(a Asset, digest [32]byte) *preparedAsset {
	p := &preparedAsset{Asset: a, digest: digest, record: assetRecord(a.ID, digest)}
	for i, tr := range a.Triangles {
		box := triangleBounds(&a, tr)
		if i == 0 {
			p.bounds = box
			continue
		}
		p.bounds.Min = Vec3{lower(p.bounds.Min.X, box.Min.X), lower(p.bounds.Min.Y, box.Min.Y), lower(p.bounds.Min.Z, box.Min.Z)}
		p.bounds.Max = Vec3{upper(p.bounds.Max.X, box.Max.X), upper(p.bounds.Max.Y, box.Max.Y), upper(p.bounds.Max.Z, box.Max.Z)}
	}
	return p
}

// triangleBounds encloses one triangle of a validated asset. Its coordinates
// are finite, so plain comparisons replace the slower NaN-aware math.Min.
func triangleBounds(a *Asset, tr Triangle) Bounds {
	u, v, w := a.Vertices[tr.Indices[0]], a.Vertices[tr.Indices[1]], a.Vertices[tr.Indices[2]]
	return Bounds{
		Vec3{lower(lower(u.X, v.X), w.X), lower(lower(u.Y, v.Y), w.Y), lower(lower(u.Z, v.Z), w.Z)},
		Vec3{upper(upper(u.X, v.X), w.X), upper(upper(u.Y, v.Y), w.Y), upper(upper(u.Z, v.Z), w.Z)},
	}
}

func lower(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

func upper(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// search returns the asset's local triangle tree, built on first use.
func (a *preparedAsset) search() *Index {
	a.treeOnce.Do(func() {
		bounds := make([]Bounds, len(a.Triangles))
		for i, tr := range a.Triangles {
			bounds[i] = triangleBounds(&a.Asset, tr)
		}
		a.tree = newBoundsIndex(bounds)
	})
	return a.tree
}

// preparedInstance is one immutable placement shared by every version that
// holds it. Its resolution is computed on first use.
type preparedInstance struct {
	object Instance
	asset  *preparedAsset
	record [32]byte
	once   sync.Once
	ready  atomic.Bool
	result instanceResolution
}

type instanceResolution struct {
	count int
	// omitted lists degenerate source triangles when some, not all, are valid.
	omitted   []int
	bounds    Bounds
	signature [32]byte
	err       error
}

func (i *preparedInstance) resolve(origin Vec3, strict bool) *instanceResolution {
	i.once.Do(func() {
		if !i.object.Disabled {
			i.result = resolveInstance(i.asset, i.object, origin, strict)
		}
		i.ready.Store(true)
	})
	return &i.result
}

// inherit gives a placement whose geometry is unchanged its predecessor's
// resolution, if that one has already been computed.
func (i *preparedInstance) inherit(old *preparedInstance) {
	if old.ready.Load() {
		i.once.Do(func() {
			i.result = old.result
			i.ready.Store(true)
		})
	}
}

func resolveInstance(a *preparedAsset, obj Instance, origin Vec3, strict bool) instanceResolution {
	var r instanceResolution
	object := sha256.New()
	records := make([]byte, 0, 64*resolvedTriangleRecord)
	for n := range a.Triangles {
		tr, valid, err := resolveTriangle(a.Asset, obj, origin, n)
		if err != nil {
			return instanceResolution{err: err}
		}
		if !valid {
			if strict {
				return instanceResolution{err: fmt.Errorf("geom: %s triangle %d is degenerate", obj.ID, n)}
			}
			r.omitted = append(r.omitted, n)
			continue
		}
		if r.count == 0 {
			r.bounds = tr.Bounds
		} else {
			r.bounds = r.bounds.Union(tr.Bounds)
		}
		r.count++
		if len(records)+resolvedTriangleRecord > cap(records) {
			object.Write(records)
			records = records[:0]
		}
		records = appendTriangleRecord(records, &tr)
	}
	if r.count == 0 {
		r.omitted = nil
		return r
	}
	object.Write(records)
	object.Sum(r.signature[:0])
	return r
}

// ResolvedObject summarizes one placement's valid resolved triangles. Bounds
// is the union of their region-local bounds; Signature is the object digest
// that the resolved fingerprint commits to, covering vertices, areas and order.
type ResolvedObject struct {
	ID        string
	Triangles int
	Bounds    Bounds
	Signature [32]byte
}

// Prepare validates and copies the scene, preserving Resolve's exact ordering,
// diagnostics and fingerprints. Transformation and hashing run once; only shared
// source arrays, placement metadata and omission diagnostics are retained.
func (s Scene) Prepare(origin Vec3, strict bool) (*PreparedScene, error) {
	return s.prepare(origin, strict, nil, 1)
}

// PrepareConcurrent is Prepare transforming and hashing placements on up to
// workers goroutines, all joined before it returns. Placements resolve
// independently and the fingerprint is a sum, so the prepared scene and any
// error are exactly those of Prepare.
func (s Scene) PrepareConcurrent(origin Vec3, strict bool, workers int) (*PreparedScene, error) {
	return s.prepare(origin, strict, nil, workers)
}

// PrepareAdopted validates and copies a scene whose resolved fingerprint is
// already known, such as the source of a previously baked bundle. It checks
// assets, references, transforms, volumes and links but transforms no triangle:
// each placement is resolved the first time something needs it, and a strict
// scene's placements are trusted to be free of degenerate triangles until then.
// Verified checks that trust.
func (s Scene) PrepareAdopted(origin Vec3, strict bool, resolvedFingerprint string) (*PreparedScene, error) {
	sum, err := parseDigestSum(resolvedFingerprint)
	if err != nil {
		return nil, err
	}
	return s.prepare(origin, strict, &sum, 1)
}

func (s Scene) prepare(origin Vec3, strict bool, adopted *digestSum, workers int) (*PreparedScene, error) {
	if !origin.Finite() {
		return nil, fmt.Errorf("geom: invalid origin")
	}
	p := &PreparedScene{origin: origin, strict: strict, source: newDigestSum(sourceFingerprintTag), resolved: newDigestSum(resolvedFingerprintTag), linkKeys: map[uint32]string{}}
	assets := make(map[string]*preparedAsset, len(s.Assets))
	for i := range s.Assets {
		a := s.Assets[i]
		if a.ID == "" || assets[a.ID] != nil {
			return nil, fmt.Errorf("geom: duplicate/empty asset %q", a.ID)
		}
		if err := validateAsset(&a); err != nil {
			return nil, err
		}
		owned := newPreparedAsset(cloneAsset(a), assetDigest(&a))
		assets[a.ID] = owned
		p.assets = append(p.assets, owned)
		p.source.add(owned.record)
	}
	sort.Slice(p.assets, func(i, j int) bool { return p.assets[i].ID < p.assets[j].ID })
	if len(s.Instances) != 0 {
		p.instances = make([]*preparedInstance, len(s.Instances))
	}
	for i := range s.Instances {
		p.instances[i] = &preparedInstance{object: s.Instances[i]}
	}
	sort.Slice(p.instances, func(i, j int) bool { return p.instances[i].object.ID < p.instances[j].object.ID })
	for i, instance := range p.instances {
		obj := &instance.object
		if obj.ID == "" || i > 0 && p.instances[i-1].object.ID == obj.ID {
			return nil, fmt.Errorf("geom: duplicate/empty object %q", obj.ID)
		}
		asset, ok := assets[obj.AssetID]
		if !ok {
			return nil, fmt.Errorf("geom: object %q missing asset %q", obj.ID, obj.AssetID)
		}
		if err := validateTransform(obj); err != nil {
			return nil, err
		}
		if !obj.Disabled {
			if len(asset.Triangles) > math.MaxInt-p.capacity {
				return nil, fmt.Errorf("geom: resolved triangle count overflow")
			}
			p.capacity += len(asset.Triangles)
		}
		instance.asset, instance.record = asset, instanceRecord(obj)
		p.source.add(instance.record)
	}
	if adopted == nil {
		resolveConcurrently(p.instances, origin, strict, workers)
		// Each resolution is computed once, here or above; this loop fixes the
		// order of the sum and of the reported error.
		for _, instance := range p.instances {
			r := instance.resolve(origin, strict)
			if r.err != nil {
				return nil, r.err
			}
			if r.count != 0 {
				p.resolved.add(objectRecord(instance.object.ID, r.count, r.signature))
			}
		}
	}
	ids := make(map[string]bool, len(s.Volumes))
	for _, v := range s.Volumes {
		if ids[v.ID] {
			return nil, fmt.Errorf("geom: invalid volume %q", v.ID)
		}
		ids[v.ID] = true
		if err := p.addVolume(v); err != nil {
			return nil, err
		}
	}
	sort.Slice(p.volumes, func(i, j int) bool { return p.volumes[i].ID < p.volumes[j].ID })
	sortResolvedVolumes(p.localVolumes)
	ids = make(map[string]bool, len(s.Links))
	for _, l := range s.Links {
		if ids[l.ID] {
			return nil, fmt.Errorf("geom: invalid link %q", l.ID)
		}
		ids[l.ID] = true
		if err := p.addLink(l); err != nil {
			return nil, err
		}
	}
	sort.Slice(p.links, func(i, j int) bool { return p.links[i].ID < p.links[j].ID })
	sort.Slice(p.localLinks, func(i, j int) bool { return p.localLinks[i].ID < p.localLinks[j].ID })
	if adopted != nil {
		p.resolved = *adopted
	}
	return p, nil
}

// resolveConcurrently resolves placements ahead of the caller's ordered pass
// on up to workers goroutines and joins them. It stops handing out work once a
// placement fails; the ordered pass resolves whatever is left and reports the
// first failure in ID order.
func resolveConcurrently(instances []*preparedInstance, origin Vec3, strict bool, workers int) {
	if workers > len(instances) {
		workers = len(instances)
	}
	if workers <= 1 {
		return
	}
	var (
		next   atomic.Int64
		failed atomic.Bool
		wg     sync.WaitGroup
	)
	for n := 0; n < workers; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !failed.Load() {
				i := next.Add(1) - 1
				if i >= int64(len(instances)) {
					return
				}
				if instances[i].resolve(origin, strict).err != nil {
					failed.Store(true)
				}
			}
		}()
	}
	wg.Wait()
}

func cloneAsset(a Asset) Asset {
	a.Vertices = append([]Vec3(nil), a.Vertices...)
	a.Triangles = append([]Triangle(nil), a.Triangles...)
	return a
}

// addVolume validates one volume whose ID is not yet present, copies it and
// appends it unsorted to the authored and region-local lists.
func (p *PreparedScene) addVolume(v Volume) error {
	if err := validateVolume(v); err != nil {
		return err
	}
	if v.ID == "" {
		return fmt.Errorf("geom: invalid volume %q", v.ID)
	}
	v.Points = append([]Vec3(nil), v.Points...)
	local, err := resolveVolume(v, p.origin, true)
	if err != nil {
		return err
	}
	record, err := volumeRecord(sourceVolumeRecord, v)
	if err != nil {
		return err
	}
	p.source.add(record)
	p.volumes = append(p.volumes, v)
	if !v.Disabled {
		if record, err = volumeRecord(resolvedVolumeRecord, local); err != nil {
			return err
		}
		p.resolved.add(record)
		p.localVolumes = append(p.localVolumes, local)
	}
	return nil
}

// removeVolume subtracts one authored volume's records; the caller removes it
// from the lists.
func (p *PreparedScene) removeVolume(v Volume) error {
	record, err := volumeRecord(sourceVolumeRecord, v)
	if err != nil {
		return err
	}
	p.source.sub(record)
	if !v.Disabled {
		local, err := resolveVolume(v, p.origin, true)
		if err != nil {
			return err
		}
		if record, err = volumeRecord(resolvedVolumeRecord, local); err != nil {
			return err
		}
		p.resolved.sub(record)
	}
	return nil
}

// addLink validates one link whose ID is not yet present, copies it and
// appends it unsorted to the authored and region-local lists.
func (p *PreparedScene) addLink(l Link) error {
	if l.ID == "" {
		return fmt.Errorf("geom: invalid link %q", l.ID)
	}
	if err := validateLink(l); err != nil {
		return err
	}
	key := LinkKey(l.ID)
	if prior, ok := p.linkKeys[key]; ok {
		return fmt.Errorf("geom: runtime link key collision %q and %q", prior, l.ID)
	}
	p.linkKeys[key] = l.ID
	l.Profiles = append([]string(nil), l.Profiles...)
	local, err := resolveLink(l, p.origin, true)
	if err != nil {
		return err
	}
	record, err := linkRecord(sourceLinkRecord, l)
	if err != nil {
		return err
	}
	p.source.add(record)
	p.links = append(p.links, l)
	if !l.Disabled {
		if record, err = linkRecord(resolvedLinkRecord, local); err != nil {
			return err
		}
		p.resolved.add(record)
		p.localLinks = append(p.localLinks, local)
	}
	return nil
}

func (p *PreparedScene) removeLink(l Link) error {
	record, err := linkRecord(sourceLinkRecord, l)
	if err != nil {
		return err
	}
	p.source.sub(record)
	delete(p.linkKeys, LinkKey(l.ID))
	if !l.Disabled {
		local, err := resolveLink(l, p.origin, true)
		if err != nil {
			return err
		}
		if record, err = linkRecord(resolvedLinkRecord, local); err != nil {
			return err
		}
		p.resolved.sub(record)
	}
	return nil
}

// Changes adds, replaces and removes independent source elements. An element
// in Assets, Instances, Volumes or Links replaces the one with its ID or is
// added. Empty IDs, missing removals and an ID that appears twice are rejected.
type Changes struct {
	Assets                                                    []Asset
	Instances                                                 []Instance
	Volumes                                                   []Volume
	Links                                                     []Link
	RemoveAssets, RemoveInstances, RemoveVolumes, RemoveLinks []string
}

// ObjectChange describes a placement whose resolved triangles may differ. A nil
// side means the placement had or has no valid triangles there: it is absent,
// disabled or entirely degenerate.
type ObjectChange struct {
	ID            string
	Before, After *ResolvedObject
}

// VolumeChange and LinkChange describe an authored annotation that was added
// (nil Before), removed (nil After) or replaced by different content.
type VolumeChange struct{ Before, After *Volume }

// LinkChange is VolumeChange for links.
type LinkChange struct{ Before, After *Link }

// UpdateSummary lists what one Update changed, for dirty-region tracking. An
// element replaced by identical content is not listed, and neither is a
// placement whose asset, transform and enabled state all stay the same.
type UpdateSummary struct {
	Objects []ObjectChange
	Volumes []VolumeChange
	Links   []LinkChange
}

// Update returns the scene after the changes; p is unchanged and stays valid.
// Only changed elements are copied, validated, transformed and hashed, with the
// rules and results of preparing the changed scene from scratch. Replacing an
// asset re-resolves the placements that use it, and removing a used asset is
// rejected. A placement of an adopted scene is resolved when it is removed or
// replaced, so its failure to resolve rejects the change.
func (p *PreparedScene) Update(ch Changes) (*PreparedScene, UpdateSummary, error) {
	var summary UpdateSummary
	if p == nil {
		return nil, summary, errors.New("geom: nil prepared scene")
	}
	next := &PreparedScene{origin: p.origin, strict: p.strict, assets: p.assets, instances: p.instances, volumes: p.volumes, links: p.links,
		localVolumes: p.localVolumes, localLinks: p.localLinks, linkKeys: p.linkKeys, source: p.source, resolved: p.resolved, capacity: p.capacity}
	replaced, err := next.updateAssets(p, ch)
	if err != nil {
		return nil, summary, err
	}
	if summary.Objects, err = next.updateInstances(p, ch, replaced); err != nil {
		return nil, summary, err
	}
	if summary.Volumes, err = next.updateVolumes(p, ch); err != nil {
		return nil, summary, err
	}
	if summary.Links, err = next.updateLinks(p, ch); err != nil {
		return nil, summary, err
	}
	return next, summary, nil
}

// changeSet validates removals and gives upserts a duplicate check.
type changeSet struct{ seen, drop map[string]bool }

func newChangeSet(removes []string, exists func(string) bool) (changeSet, error) {
	c := changeSet{seen: make(map[string]bool, len(removes)), drop: make(map[string]bool, len(removes))}
	for _, key := range removes {
		if key == "" || c.seen[key] {
			return c, errors.New("geom: duplicate/empty removal")
		}
		c.seen[key] = true
		if !exists(key) {
			return c, fmt.Errorf("geom: missing removal %q", key)
		}
		c.drop[key] = true
	}
	return c, nil
}

func (c changeSet) upsert(key string) error {
	if key == "" || c.seen[key] {
		return errors.New("geom: duplicate/conflicting change")
	}
	c.seen[key] = true
	return nil
}

func findSorted[T any](items []T, id string, key func(T) string) (T, bool) {
	i := sort.Search(len(items), func(i int) bool { return key(items[i]) >= id })
	if i < len(items) && key(items[i]) == id {
		return items[i], true
	}
	var zero T
	return zero, false
}

// splice returns a new ID-ordered list without the dropped IDs and with the
// upserts, which must not share an ID with a kept element.
func splice[T any](old, upserts []T, drop map[string]bool, key func(T) string) []T {
	sort.Slice(upserts, func(i, j int) bool { return key(upserts[i]) < key(upserts[j]) })
	out := make([]T, 0, len(old)+len(upserts))
	n := 0
	for _, v := range old {
		id := key(v)
		if drop[id] {
			continue
		}
		for n < len(upserts) && key(upserts[n]) < id {
			out = append(out, upserts[n])
			n++
		}
		out = append(out, v)
	}
	out = append(out, upserts[n:]...)
	if len(out) == 0 {
		return nil
	}
	return out
}

func assetKey(a *preparedAsset) string       { return a.ID }
func instanceKey(i *preparedInstance) string { return i.object.ID }
func volumeKey(v Volume) string              { return v.ID }
func linkKey(l Link) string                  { return l.ID }

// updateAssets returns every asset that leaves the scene mapped to its
// replacement, or to nil when it is removed.
func (next *PreparedScene) updateAssets(p *PreparedScene, ch Changes) (map[*preparedAsset]*preparedAsset, error) {
	if len(ch.Assets)+len(ch.RemoveAssets) == 0 {
		return nil, nil
	}
	set, err := newChangeSet(ch.RemoveAssets, func(id string) bool { _, ok := findSorted(p.assets, id, assetKey); return ok })
	if err != nil {
		return nil, err
	}
	replaced := map[*preparedAsset]*preparedAsset{}
	for id := range set.drop {
		old, _ := findSorted(p.assets, id, assetKey)
		replaced[old] = nil
		next.source.sub(old.record)
	}
	var upserts []*preparedAsset
	for i := range ch.Assets {
		a := ch.Assets[i]
		if err := set.upsert(a.ID); err != nil {
			return nil, err
		}
		if err := validateAsset(&a); err != nil {
			return nil, err
		}
		digest := assetDigest(&a)
		old, exists := findSorted(p.assets, a.ID, assetKey)
		if exists && old.digest == digest {
			continue
		}
		owned := newPreparedAsset(cloneAsset(a), digest)
		if exists {
			replaced[old] = owned
			next.source.sub(old.record)
			set.drop[a.ID] = true
		}
		next.source.add(owned.record)
		upserts = append(upserts, owned)
	}
	next.assets = splice(p.assets, upserts, set.drop, assetKey)
	return replaced, nil
}

func sameTransform(a, b *Transform) bool {
	for i := range a {
		if math.Float64bits(a[i]) != math.Float64bits(b[i]) {
			return false
		}
	}
	return true
}

func (next *PreparedScene) updateInstances(p *PreparedScene, ch Changes, replaced map[*preparedAsset]*preparedAsset) ([]ObjectChange, error) {
	if len(ch.Instances)+len(ch.RemoveInstances)+len(replaced) == 0 {
		return nil, nil
	}
	set, err := newChangeSet(ch.RemoveInstances, func(id string) bool { _, ok := findSorted(p.instances, id, instanceKey); return ok })
	if err != nil {
		return nil, err
	}
	type change struct{ old, new *preparedInstance }
	var changed []change
	for id := range set.drop {
		old, _ := findSorted(p.instances, id, instanceKey)
		changed = append(changed, change{old: old})
	}
	for i := range ch.Instances {
		obj := ch.Instances[i]
		if err := set.upsert(obj.ID); err != nil {
			return nil, err
		}
		asset, ok := findSorted(next.assets, obj.AssetID, assetKey)
		if !ok {
			return nil, fmt.Errorf("geom: object %q missing asset %q", obj.ID, obj.AssetID)
		}
		if err := validateTransform(&obj); err != nil {
			return nil, err
		}
		record := instanceRecord(&obj)
		old, exists := findSorted(p.instances, obj.ID, instanceKey)
		if exists && old.record == record && old.asset == asset {
			continue
		}
		if exists {
			set.drop[obj.ID] = true
		}
		changed = append(changed, change{old, &preparedInstance{object: obj, asset: asset, record: record}})
	}
	if len(replaced) != 0 {
		for _, old := range p.instances {
			asset, leaves := replaced[old.asset]
			if !leaves || set.seen[old.object.ID] {
				continue
			}
			if asset == nil {
				return nil, fmt.Errorf("geom: object %q missing asset %q", old.object.ID, old.object.AssetID)
			}
			set.drop[old.object.ID] = true
			changed = append(changed, change{old, &preparedInstance{object: old.object, asset: asset, record: old.record}})
		}
	}
	// Resolution order is irrelevant to the result; ID order keeps the first
	// reported error and the summary deterministic.
	sort.Slice(changed, func(i, j int) bool {
		a, b := changed[i], changed[j]
		return changeID(a.old, a.new) < changeID(b.old, b.new)
	})
	var objects []ObjectChange
	var upserts []*preparedInstance
	for _, c := range changed {
		if c.old != nil {
			next.source.sub(c.old.record)
		}
		if c.new != nil {
			next.source.add(c.new.record)
			upserts = append(upserts, c.new)
		}
		if c.old != nil && c.new != nil && c.old.asset == c.new.asset && c.old.object.Disabled == c.new.object.Disabled && sameTransform(&c.old.object.Transform, &c.new.object.Transform) {
			c.new.inherit(c.old)
			continue
		}
		object := ObjectChange{ID: changeID(c.old, c.new)}
		if c.old != nil && !c.old.object.Disabled {
			r := c.old.resolve(p.origin, p.strict)
			if r.err != nil {
				return nil, r.err
			}
			next.capacity -= len(c.old.asset.Triangles)
			if r.count != 0 {
				object.Before = &ResolvedObject{object.ID, r.count, r.bounds, r.signature}
				next.resolved.sub(objectRecord(object.ID, r.count, r.signature))
			}
		}
		if c.new != nil && !c.new.object.Disabled {
			if len(c.new.asset.Triangles) > math.MaxInt-next.capacity {
				return nil, fmt.Errorf("geom: resolved triangle count overflow")
			}
			next.capacity += len(c.new.asset.Triangles)
			r := c.new.resolve(p.origin, p.strict)
			if r.err != nil {
				return nil, r.err
			}
			if r.count != 0 {
				object.After = &ResolvedObject{object.ID, r.count, r.bounds, r.signature}
				next.resolved.add(objectRecord(object.ID, r.count, r.signature))
			}
		}
		if object.Before != nil || object.After != nil {
			objects = append(objects, object)
		}
	}
	next.instances = splice(p.instances, upserts, set.drop, instanceKey)
	return objects, nil
}

func changeID(old, new *preparedInstance) string {
	if old != nil {
		return old.object.ID
	}
	return new.object.ID
}

func (next *PreparedScene) updateVolumes(p *PreparedScene, ch Changes) ([]VolumeChange, error) {
	if len(ch.Volumes)+len(ch.RemoveVolumes) == 0 {
		return nil, nil
	}
	set, err := newChangeSet(ch.RemoveVolumes, func(id string) bool { _, ok := findSorted(p.volumes, id, volumeKey); return ok })
	if err != nil {
		return nil, err
	}
	var changes []VolumeChange
	for id := range set.drop {
		old, _ := findSorted(p.volumes, id, volumeKey)
		if err := next.removeVolume(old); err != nil {
			return nil, err
		}
		changes = append(changes, VolumeChange{Before: &old})
	}
	// addVolume collects the added volumes; the kept ones are merged in below.
	next.volumes, next.localVolumes = nil, nil
	for _, v := range ch.Volumes {
		if err := set.upsert(v.ID); err != nil {
			return nil, err
		}
		old, exists := findSorted(p.volumes, v.ID, volumeKey)
		if exists {
			// Invalid content has no record to compare; addVolume reports it.
			before, e1 := volumeRecord(sourceVolumeRecord, old)
			after, e2 := volumeRecord(sourceVolumeRecord, v)
			if e1 == nil && e2 == nil && before == after {
				continue
			}
		}
		if err := next.addVolume(v); err != nil {
			return nil, err
		}
		after := next.volumes[len(next.volumes)-1]
		change := VolumeChange{After: &after}
		if exists {
			if err := next.removeVolume(old); err != nil {
				return nil, err
			}
			set.drop[v.ID] = true
			change.Before = &old
		}
		changes = append(changes, change)
	}
	sort.Slice(changes, func(i, j int) bool { return volumeChangeID(changes[i]) < volumeChangeID(changes[j]) })
	local := next.localVolumes
	for _, v := range p.localVolumes {
		if !set.drop[v.ID] {
			local = append(local, v)
		}
	}
	sortResolvedVolumes(local)
	next.volumes, next.localVolumes = splice(p.volumes, next.volumes, set.drop, volumeKey), local
	return changes, nil
}

func volumeChangeID(c VolumeChange) string {
	if c.Before != nil {
		return c.Before.ID
	}
	return c.After.ID
}

func (next *PreparedScene) updateLinks(p *PreparedScene, ch Changes) ([]LinkChange, error) {
	if len(ch.Links)+len(ch.RemoveLinks) == 0 {
		return nil, nil
	}
	set, err := newChangeSet(ch.RemoveLinks, func(id string) bool { _, ok := findSorted(p.links, id, linkKey); return ok })
	if err != nil {
		return nil, err
	}
	next.linkKeys = make(map[uint32]string, len(p.linkKeys)+len(ch.Links))
	for key, id := range p.linkKeys {
		next.linkKeys[key] = id
	}
	var changes []LinkChange
	for id := range set.drop {
		old, _ := findSorted(p.links, id, linkKey)
		if err := next.removeLink(old); err != nil {
			return nil, err
		}
		changes = append(changes, LinkChange{Before: &old})
	}
	// Every replaced link gives up its runtime key before any link is added,
	// as a full preparation only ever sees the final set of links.
	type addition struct {
		link   Link
		before *Link
	}
	var additions []addition
	for _, l := range ch.Links {
		if err := set.upsert(l.ID); err != nil {
			return nil, err
		}
		old, exists := findSorted(p.links, l.ID, linkKey)
		if !exists {
			additions = append(additions, addition{link: l})
			continue
		}
		before, e1 := linkRecord(sourceLinkRecord, old)
		after, e2 := linkRecord(sourceLinkRecord, l)
		if e1 == nil && e2 == nil && before == after {
			continue
		}
		if err := next.removeLink(old); err != nil {
			return nil, err
		}
		set.drop[l.ID] = true
		additions = append(additions, addition{l, &old})
	}
	// addLink collects the added links; the kept ones are merged in below.
	next.links, next.localLinks = nil, nil
	for _, a := range additions {
		if err := next.addLink(a.link); err != nil {
			return nil, err
		}
		after := next.links[len(next.links)-1]
		changes = append(changes, LinkChange{Before: a.before, After: &after})
	}
	sort.Slice(changes, func(i, j int) bool { return linkChangeID(changes[i]) < linkChangeID(changes[j]) })
	local := next.localLinks
	for _, l := range p.localLinks {
		if !set.drop[l.ID] {
			local = append(local, l)
		}
	}
	sort.Slice(local, func(i, j int) bool { return local[i].ID < local[j].ID })
	next.links, next.localLinks = splice(p.links, next.links, set.drop, linkKey), local
	return changes, nil
}

func linkChangeID(c LinkChange) string {
	if c.Before != nil {
		return c.Before.ID
	}
	return c.After.ID
}

// Source returns the authored scene in ID order. It shares the prepared
// scene's immutable geometry arrays; Clone it before modifying an element.
func (p *PreparedScene) Source() Scene {
	var s Scene
	if p == nil {
		return s
	}
	if len(p.assets) != 0 {
		s.Assets = make([]Asset, len(p.assets))
		for i, a := range p.assets {
			s.Assets[i] = a.Asset
		}
	}
	if len(p.instances) != 0 {
		s.Instances = make([]Instance, len(p.instances))
		for i, instance := range p.instances {
			s.Instances[i] = instance.object
		}
	}
	s.Volumes = append([]Volume(nil), p.volumes...)
	s.Links = append([]Link(nil), p.links...)
	return s
}

// Instance returns the authored placement with this ID.
func (p *PreparedScene) Instance(id string) (Instance, bool) {
	if p == nil {
		return Instance{}, false
	}
	instance, ok := findSorted(p.instances, id, instanceKey)
	if !ok {
		return Instance{}, false
	}
	return instance.object, true
}

// Volume returns an independent copy of the authored volume with this ID.
func (p *PreparedScene) Volume(id string) (Volume, bool) {
	if p == nil {
		return Volume{}, false
	}
	v, ok := findSorted(p.volumes, id, volumeKey)
	v.Points = append([]Vec3(nil), v.Points...)
	return v, ok
}

// Link returns an independent copy of the authored link with this ID.
func (p *PreparedScene) Link(id string) (Link, bool) {
	if p == nil {
		return Link{}, false
	}
	l, ok := findSorted(p.links, id, linkKey)
	l.Profiles = append([]string(nil), l.Profiles...)
	return l, ok
}

// Fingerprint identifies the authored source, as Scene.Fingerprint does.
func (p *PreparedScene) Fingerprint() string {
	if p == nil {
		return ""
	}
	return p.source.String()
}

// ResolvedFingerprint identifies the resolved geometry and annotations. An
// adopted scene reports the adopted value updated by every change since.
func (p *PreparedScene) ResolvedFingerprint() string {
	if p == nil {
		return ""
	}
	return p.resolved.String()
}

// Verified resolves every placement and recomputes the resolved fingerprint
// from scratch. It returns p when the fingerprint is confirmed, or an otherwise
// identical scene carrying the recomputed one. Only an adopted scene, or one
// derived from it, can differ.
func (p *PreparedScene) Verified(ctx context.Context) (*PreparedScene, error) {
	if p == nil {
		return nil, errors.New("geom: nil prepared scene")
	}
	sum := newDigestSum(resolvedFingerprintTag)
	for _, instance := range p.instances {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		r := instance.resolve(p.origin, p.strict)
		if r.err != nil {
			return nil, r.err
		}
		if r.count != 0 {
			sum.add(objectRecord(instance.object.ID, r.count, r.signature))
		}
	}
	if err := addResolvedAnnotations(&sum, p.localVolumes, p.localLinks); err != nil {
		return nil, err
	}
	if sum == p.resolved {
		return p, nil
	}
	return &PreparedScene{origin: p.origin, strict: p.strict, assets: p.assets, instances: p.instances, volumes: p.volumes, links: p.links,
		localVolumes: p.localVolumes, localLinks: p.localLinks, linkKeys: p.linkKeys, source: p.source, resolved: sum, capacity: p.capacity}, nil
}

// all resolves every placement once and derives the whole-scene triangle
// numbering and diagnostics. A placement that fails to resolve, which only an
// adopted scene can hold, contributes nothing.
func (p *PreparedScene) all() {
	p.allOnce.Do(func() {
		p.first = make([]int, len(p.instances)+1)
		for i, instance := range p.instances {
			p.first[i+1] = p.first[i]
			if instance.object.Disabled {
				continue
			}
			r := instance.resolve(p.origin, p.strict)
			if r.err != nil {
				continue
			}
			p.first[i+1] += r.count
			if r.count == 0 {
				for n := range instance.asset.Triangles {
					p.diagnostics = append(p.diagnostics, Diagnostic{instance.object.ID, "resolve", "degenerate triangle omitted", n})
				}
			}
			for _, n := range r.omitted {
				p.diagnostics = append(p.diagnostics, Diagnostic{instance.object.ID, "resolve", "degenerate triangle omitted", n})
			}
		}
	})
}

// Diagnostics lists every omitted degenerate triangle in resolution order. A
// strict scene has none. Otherwise the first call resolves every placement that
// is not yet resolved, which for an adopted scene is the whole scene.
func (p *PreparedScene) Diagnostics() []Diagnostic {
	if p == nil || p.strict {
		return nil
	}
	p.all()
	return append([]Diagnostic(nil), p.diagnostics...)
}

// Metadata returns independently owned annotations, diagnostics and fingerprints.
// Triangles are accessed individually or through an index, never flattened here.
func (p *PreparedScene) Metadata() Resolved {
	if p == nil {
		return Resolved{}
	}
	s := (Scene{Volumes: p.localVolumes, Links: p.localLinks}).Clone()
	return Resolved{Volumes: s.Volumes, Links: s.Links, Diagnostics: p.Diagnostics(), Fingerprint: p.source.String(), ResolvedFingerprint: p.resolved.String()}
}

// Objects returns every placement with valid triangles in resolution order.
// The first call resolves every placement that is not yet resolved.
func (p *PreparedScene) Objects() []ResolvedObject {
	if p == nil {
		return nil
	}
	p.all()
	out := make([]ResolvedObject, 0, len(p.instances))
	for i, instance := range p.instances {
		if count := p.first[i+1] - p.first[i]; count != 0 {
			out = append(out, ResolvedObject{instance.object.ID, count, instance.result.bounds, instance.result.signature})
		}
	}
	return out
}

// TriangleCount returns the valid transformed triangle count. The first call
// resolves every placement that is not yet resolved.
func (p *PreparedScene) TriangleCount() int {
	if p == nil {
		return 0
	}
	p.all()
	return p.first[len(p.instances)]
}

// TriangleAt transforms one triangle by value in Resolve's deterministic order.
// Invalid indices return false. Returned data never aliases the prepared scene.
func (p *PreparedScene) TriangleAt(index int) (ResolvedTriangle, bool) {
	if p == nil || index < 0 || index >= p.TriangleCount() {
		return ResolvedTriangle{}, false
	}
	i := sort.Search(len(p.instances), func(i int) bool { return p.first[i+1] > index })
	instance := p.instances[i]
	ordinal := index - p.first[i]
	if omitted := instance.result.omitted; len(omitted) != 0 {
		rank := ordinal
		ordinal = sort.Search(len(instance.asset.Triangles), func(n int) bool {
			return n-sort.SearchInts(omitted, n+1) >= rank
		})
	}
	tr, _, _ := resolveTriangle(instance.asset.Asset, instance.object, p.origin, ordinal)
	return tr, true
}

// PreparedIndex is a small spatial index over one version's placements. It
// uses each asset's shared local index, owns no flattened transformed geometry
// and is safe for concurrent queries.
type PreparedIndex struct {
	source       *PreparedScene
	placements   *Index
	placementIDs []int
}

// Index returns this version's spatial acceleration, constructed on first use
// and then shared. Asset trees are built when a query first reaches the asset.
func (p *PreparedScene) Index() *PreparedIndex {
	if p == nil {
		return &PreparedIndex{}
	}
	p.indexOnce.Do(func() { p.index = p.NewIndex() })
	return p.index
}

// NewIndex constructs spatial acceleration for this immutable prepared scene.
// Prefer Index, which constructs it once. A placement that is not yet resolved
// is indexed by its transformed asset bounds, which enclose its triangles.
func (p *PreparedScene) NewIndex() *PreparedIndex {
	x := &PreparedIndex{source: p}
	if p == nil {
		return x
	}
	var placements []Bounds
	for i, instance := range p.instances {
		if instance.object.Disabled || len(instance.asset.Triangles) == 0 {
			continue
		}
		var box Bounds
		if r := &instance.result; instance.ready.Load() && r.err == nil {
			if r.count == 0 {
				continue
			}
			box = r.bounds
		} else {
			box = transformedBounds(instance.asset.bounds, instance.object.Transform, p.origin)
		}
		placements = append(placements, box)
		x.placementIDs = append(x.placementIDs, i)
	}
	x.placements = newBoundsIndex(placements)
	return x
}

// Visit calls visit for exactly the triangles whose transformed bounds intersect
// box, in Resolve's source order. The first callback error stops the query.
func (x *PreparedIndex) Visit(box Bounds, visit func(ResolvedTriangle) error) error {
	if x == nil || x.source == nil {
		return nil
	}
	p := x.source
	for _, id := range x.placements.Query(box) {
		instance := p.instances[x.placementIDs[id]]
		candidates := instance.asset.search().query(func(local Bounds) bool {
			return transformedBounds(local, instance.object.Transform, p.origin).Intersects(box)
		})
		for _, ordinal := range candidates {
			tr, valid, _ := resolveTriangle(instance.asset.Asset, instance.object, p.origin, ordinal)
			if valid && tr.Bounds.Intersects(box) {
				if err := visit(tr); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Outward-rounded interval operations conservatively enclose Transform.Point,
// including cancellation, reflection, shear and subtraction of the region origin.
// Inverse-transforming a query box can lose boundary triangles for ill-conditioned
// affine transforms, so traversal transforms local node bounds instead.
func transformedBounds(b Bounds, t Transform, origin Vec3) Bounds {
	lo := [3]float64{b.Min.X, b.Min.Y, b.Min.Z}
	hi := [3]float64{b.Max.X, b.Max.Y, b.Max.Z}
	offset := [3]float64{origin.X, origin.Y, origin.Z}
	var min, max [3]float64
	for row := 0; row < 3; row++ {
		lower, upper := 0.0, 0.0
		for col := 0; col < 3; col++ {
			a, z := lo[col], hi[col]
			scale := t[row*4+col]
			if scale < 0 {
				a, z = z, a
			}
			a = math.Nextafter(scale*a, math.Inf(-1))
			z = math.Nextafter(scale*z, math.Inf(1))
			if col == 0 {
				lower, upper = a, z
			} else {
				lower = math.Nextafter(lower+a, math.Inf(-1))
				upper = math.Nextafter(upper+z, math.Inf(1))
			}
		}
		lower = math.Nextafter(lower+t[row*4+3], math.Inf(-1))
		upper = math.Nextafter(upper+t[row*4+3], math.Inf(1))
		lower = math.Nextafter(lower-offset[row], math.Inf(-1))
		upper = math.Nextafter(upper-offset[row], math.Inf(1))
		if math.IsNaN(lower) || math.IsNaN(upper) {
			lower, upper = math.Inf(-1), math.Inf(1)
		}
		min[row], max[row] = lower, upper
	}
	return Bounds{Vec3{min[0], min[1], min[2]}, Vec3{max[0], max[1], max[2]}}
}
