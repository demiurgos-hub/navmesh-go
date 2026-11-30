package geom

import "sort"

// Index is an immutable AABB tree over resolved source triangles. Queries return
// original indices in source order, preserving deterministic rasterization.
type Index struct {
	bounds []Bounds
	order  []int
	nodes  []indexNode
	// pivot is the deterministic pivot sequence of one construction.
	pivot uint64
}
type indexNode struct {
	box                       Bounds
	left, right, start, count int
}

// NewIndex copies bounds and builds a deterministic median-split spatial index.
func NewIndex(triangles []ResolvedTriangle) *Index {
	bounds := make([]Bounds, len(triangles))
	for i, t := range triangles {
		bounds[i] = t.Bounds
	}
	return newBoundsIndex(bounds)
}

func newBoundsIndex(bounds []Bounds) *Index {
	x := &Index{bounds: bounds, order: make([]int, len(bounds)), pivot: 0x9e3779b97f4a7c15}
	for i := range x.order {
		x.order[i] = i
	}
	if len(bounds) > 0 {
		x.nodes = make([]indexNode, 0, len(bounds)/8+1)
		x.build(0, len(bounds))
	}
	return x
}

func (x *Index) build(start, end int) int {
	box := x.bounds[x.order[start]]
	for _, i := range x.order[start+1 : end] {
		box = box.Union(x.bounds[i])
	}
	node := len(x.nodes)
	x.nodes = append(x.nodes, indexNode{box: box, start: start, count: end - start, left: -1, right: -1})
	if end-start <= 16 {
		return node
	}
	dx, dy, dz := box.Max.X-box.Min.X, box.Max.Y-box.Min.Y, box.Max.Z-box.Min.Z
	axis := 0
	if dy > dx && dy > dz {
		axis = 1
	} else if dz > dx {
		axis = 2
	}
	mid := (start + end) / 2
	x.split(start, end, mid, axis)
	left, right := x.build(start, mid), x.build(mid, end)
	x.nodes[node].left = left
	x.nodes[node].right = right
	return node
}

func (x *Index) center(i, axis int) float64 {
	b := &x.bounds[i]
	if axis == 1 {
		return b.Min.Y + b.Max.Y
	}
	if axis == 2 {
		return b.Min.Z + b.Max.Z
	}
	return b.Min.X + b.Max.X
}

// before is the strict total order by center, then original index.
func (x *Index) before(i, j, axis int) bool {
	ci, cj := x.center(i, axis), x.center(j, axis)
	if ci == cj {
		return i < j
	}
	return ci < cj
}

// split reorders order[start:end] so that order[start:mid] holds exactly the
// mid-start entries that a full sort by center, then index, would place there.
// Selection makes each tree level linear; a sort per level made construction
// of large assets dominate source preparation. Pivots follow a fixed sequence,
// so construction is deterministic and structured input cannot degrade it.
func (x *Index) split(start, end, mid, axis int) {
	order := x.order
	lo, hi := start, end
	for hi-lo > 12 {
		x.pivot ^= x.pivot << 13
		x.pivot ^= x.pivot >> 7
		x.pivot ^= x.pivot << 17
		pivot := order[lo+int(x.pivot%uint64(hi-lo))]
		i, j := lo, hi-1
		for i <= j {
			for x.before(order[i], pivot, axis) {
				i++
			}
			for x.before(pivot, order[j], axis) {
				j--
			}
			if i <= j {
				order[i], order[j] = order[j], order[i]
				i++
				j--
			}
		}
		// order[lo:j+1] precedes order[i:hi]; anything between is the pivot.
		switch {
		case mid <= j:
			hi = j + 1
		case mid > i:
			lo = i
		default:
			return
		}
	}
	for i := lo + 1; i < hi; i++ {
		for j := i; j > lo && x.before(order[j], order[j-1], axis); j-- {
			order[j], order[j-1] = order[j-1], order[j]
		}
	}
}

// Query returns triangle indices whose bounds intersect the query box.
func (x *Index) Query(box Bounds) []int {
	return x.query(func(candidate Bounds) bool { return candidate.Intersects(box) })
}

func (x *Index) query(intersects func(Bounds) bool) []int {
	if x == nil || len(x.nodes) == 0 {
		return nil
	}
	var out []int
	stack := []int{0}
	for len(stack) > 0 {
		n := x.nodes[stack[len(stack)-1]]
		stack = stack[:len(stack)-1]
		if !intersects(n.box) {
			continue
		}
		if n.left >= 0 {
			stack = append(stack, n.left, n.right)
			continue
		}
		for _, i := range x.order[n.start : n.start+n.count] {
			if intersects(x.bounds[i]) {
				out = append(out, i)
			}
		}
	}
	sort.Ints(out)
	return out
}
