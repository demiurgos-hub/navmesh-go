package geom

import "sort"

// placementOverlayLimit bounds the placements an index may hold outside its
// tree, counting those marked as gone. A change that would exceed it leaves the
// next version to build a new tree. It is a variable for tests only.
var placementOverlayLimit = 1024

// PreparedIndex is a small spatial index over one version's placements. It
// uses each asset's shared local index, owns no flattened transformed geometry
// and is safe for concurrent queries. It is immutable: the version after a
// change shares the tree and holds the changed placements beside it.
type PreparedIndex struct {
	origin Vec3
	base   *placementBase
	// gone has a bit for every tree entry that has left the scene since the
	// tree was built; nil while there is none. count is the number of set bits.
	gone  []uint64
	count int
	// added lists the placements that entered the scene since, in ID order.
	added []placement
}

// placementBase is a tree over the placements of the version it was built
// for, shared by every index derived from that one.
type placementBase struct {
	tree *Index
	// entries maps a tree entry to its placement, in ID order.
	entries []*preparedInstance
}

type placement struct {
	instance *preparedInstance
	box      Bounds
}

// indexed reports whether the placement can contribute triangles, and returns
// bounds that enclose all of them: the resolved bounds if it is resolved, the
// transformed asset bounds otherwise.
func (i *preparedInstance) indexed(origin Vec3) (Bounds, bool) {
	if i.object.Disabled || i.asset.count() == 0 {
		return Bounds{}, false
	}
	if r := &i.result; i.ready.Load() && r.err == nil {
		return r.bounds, r.count != 0
	}
	return transformedBounds(i.asset.bounds, i.object.Transform, origin), true
}

// Index returns this version's spatial acceleration. A version derived by
// Update from one whose index exists already has it, at a cost that follows the
// changed placements. Otherwise it is constructed on first use and then shared.
// Asset trees are built when a query first reaches the asset.
func (p *PreparedScene) Index() *PreparedIndex {
	if p == nil {
		return &PreparedIndex{}
	}
	p.indexOnce.Do(func() { p.built.Store(p.NewIndex()) })
	return p.built.Load()
}

// NewIndex constructs spatial acceleration for this immutable prepared scene
// from all of its placements. Prefer Index, which constructs it once or derives
// it. A placement that is not yet resolved is indexed by its transformed asset
// bounds, which enclose its triangles.
func (p *PreparedScene) NewIndex() *PreparedIndex {
	if p == nil {
		return &PreparedIndex{}
	}
	base := &placementBase{}
	var boxes []Bounds
	for _, instance := range p.instances {
		if box, ok := instance.indexed(p.origin); ok {
			boxes = append(boxes, box)
			base.entries = append(base.entries, instance)
		}
	}
	base.tree = newBoundsIndex(boxes)
	return &PreparedIndex{origin: p.origin, base: base}
}

// inheritIndex gives a version derived from previous the index that follows
// from previous's, if that one exists and the changes stay within the overlay.
func (p *PreparedScene) inheritIndex(previous *PreparedScene, changed []instanceChange) {
	if x := previous.built.Load().derive(changed); x != nil {
		p.indexOnce.Do(func() { p.built.Store(x) })
	}
}

// derive returns the index after the changes, whose new placements are already
// resolved where they can be. It returns nil when there is no index to derive
// from or the overlay would exceed its limit.
func (x *PreparedIndex) derive(changed []instanceChange) *PreparedIndex {
	if x == nil || x.base == nil {
		return nil
	}
	if len(changed) == 0 {
		return x
	}
	next := &PreparedIndex{origin: x.origin, base: x.base, gone: x.gone, count: x.count,
		added: append(make([]placement, 0, len(x.added)+len(changed)), x.added...)}
	ownsGone := false
	for _, c := range changed {
		id := changeID(c.old, c.new)
		at := sort.Search(len(next.added), func(i int) bool { return next.added[i].instance.object.ID >= id })
		if at < len(next.added) && next.added[at].instance.object.ID == id {
			next.added = append(next.added[:at], next.added[at+1:]...)
		} else if c.old != nil {
			entries := x.base.entries
			n := sort.Search(len(entries), func(i int) bool { return entries[i].object.ID >= id })
			if n < len(entries) && entries[n] == c.old && !next.isGone(n) {
				if !ownsGone {
					next.gone = append(make([]uint64, 0, (len(entries)+63)/64), next.gone...)[:(len(entries)+63)/64]
					ownsGone = true
				}
				next.gone[n>>6] |= 1 << (n & 63)
				next.count++
			}
		}
		if c.new != nil {
			if box, ok := c.new.indexed(x.origin); ok {
				next.added = append(next.added, placement{})
				copy(next.added[at+1:], next.added[at:])
				next.added[at] = placement{c.new, box}
			}
		}
		if len(next.added)+next.count > placementOverlayLimit {
			return nil
		}
	}
	return next
}

func (x *PreparedIndex) isGone(entry int) bool {
	return x.count != 0 && x.gone[entry>>6]&(1<<(entry&63)) != 0
}

// Visit calls visit for exactly the triangles whose transformed bounds intersect
// box, in Resolve's source order. The first callback error stops the query.
func (x *PreparedIndex) Visit(box Bounds, visit func(ResolvedTriangle) error) error {
	if x == nil || x.base == nil {
		return nil
	}
	// Both lists are in ID order, which is Resolve's order of placements.
	var added []*preparedInstance
	for i := range x.added {
		if x.added[i].box.Intersects(box) {
			added = append(added, x.added[i].instance)
		}
	}
	for _, entry := range x.base.tree.Query(box) {
		if x.isGone(entry) {
			continue
		}
		instance := x.base.entries[entry]
		for len(added) != 0 && added[0].object.ID < instance.object.ID {
			if err := x.visit(added[0], box, visit); err != nil {
				return err
			}
			added = added[1:]
		}
		if err := x.visit(instance, box, visit); err != nil {
			return err
		}
	}
	for _, instance := range added {
		if err := x.visit(instance, box, visit); err != nil {
			return err
		}
	}
	return nil
}

func (x *PreparedIndex) visit(instance *preparedInstance, box Bounds, visit func(ResolvedTriangle) error) error {
	candidates := instance.asset.search().query(func(local Bounds) bool {
		return transformedBounds(local, instance.object.Transform, x.origin).Intersects(box)
	})
	if instance.asset.grid != nil {
		return instance.asset.visitBlocks(candidates, instance.object, x.origin, box, visit)
	}
	for _, ordinal := range candidates {
		tr, valid, _ := resolveTriangle(instance.asset.Asset, instance.object, x.origin, ordinal)
		if valid && tr.Bounds.Intersects(box) {
			if err := visit(tr); err != nil {
				return err
			}
		}
	}
	return nil
}
