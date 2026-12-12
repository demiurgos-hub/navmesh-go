package geom

import (
	"fmt"
	"math"
	"sort"
)

// Diagonal selects the shared edge of the two triangles in a terrain cell.
type Diagonal uint8

const (
	// DiagonalBC connects (x+1,z) to (x,z+1).
	DiagonalBC Diagonal = iota
	// DiagonalAD connects (x,z) to (x+1,z+1).
	DiagonalAD
)

// Heightfield stores row-major normalized samples and one LSB-first surface
// bit per cell. A clear bit removes both triangles of the cell.
type Heightfield struct {
	Resolution uint32
	Size       [3]float32
	Samples    []float32
	Surface    []byte
	Area       uint8
	Diagonal   Diagonal
}

func (h *Heightfield) validate() error {
	n := uint64(h.Resolution)
	if n < 2 || n*n > math.MaxUint32 || n*n != uint64(len(h.Samples)) || h.Area > 63 || h.Diagonal > DiagonalAD {
		return fmt.Errorf("invalid heightfield dimensions, area or diagonal")
	}
	cells := (n - 1) * (n - 1)
	if cells > uint64(math.MaxInt)/2 || (cells+7)/8 != uint64(len(h.Surface)) || (cells%8 != 0 && h.Surface[len(h.Surface)-1]>>(cells%8) != 0) {
		return fmt.Errorf("invalid heightfield surface")
	}
	for _, s := range h.Size {
		if !(s > 0) || !finite(float64(s)) {
			return fmt.Errorf("invalid heightfield size")
		}
	}
	for _, s := range h.Samples {
		if !(s >= 0 && s <= 1) {
			return fmt.Errorf("invalid heightfield sample")
		}
	}
	return nil
}

func (h *Heightfield) solid(i int) bool { return h.Surface[i/8]&(1<<uint(i%8)) != 0 }
func (h *Heightfield) point(x, z int) Vec3 {
	n := int(h.Resolution)
	return Vec3{float64(x) * float64(h.Size[0]) / float64(n-1), float64(h.Samples[z*n+x]) * float64(h.Size[1]), float64(z) * float64(h.Size[2]) / float64(n-1)}
}

const blockSize = 16

// first holds the number of solid cells preceding each 16-cell row segment.
// This also gives dense source ordinals around holes without indexing triangles.
type gridIndex struct {
	width, columns, count int
	first                 []int
	blocks                []int
}

func prepareGrid(h *Heightfield) *gridIndex {
	w := int(h.Resolution) - 1
	cols := (w + blockSize - 1) / blockSize
	g := &gridIndex{width: w, columns: cols, first: make([]int, w*cols)}
	for z := 0; z < w; z++ {
		for x := 0; x < w; x++ {
			if x%blockSize == 0 {
				g.first[z*cols+x/blockSize] = g.count
			}
			if h.solid(z*w + x) {
				g.count++
			}
		}
	}
	return g
}

func (a *preparedAsset) count() int {
	if a.grid != nil {
		return 2 * a.grid.count
	}
	return len(a.Triangles)
}

func (a *preparedAsset) resolve(obj Instance, origin Vec3, ordinal int) (ResolvedTriangle, bool, error) {
	g := a.grid
	if g == nil {
		return resolveTriangle(a.Asset, obj, origin, ordinal)
	}
	cell := ordinal / 2
	if g.count != g.width*g.width {
		segment := sort.Search(len(g.first), func(i int) bool { return g.first[i] > cell }) - 1
		rank := cell - g.first[segment]
		cell = segment/g.columns*g.width + segment%g.columns*blockSize
		for ; ; cell++ {
			if a.Heightfield.solid(cell) {
				if rank == 0 {
					break
				}
				rank--
			}
		}
	}
	return a.Heightfield.resolveCell(obj, origin, cell%g.width, cell/g.width, ordinal)
}

func (h *Heightfield) resolveCell(obj Instance, origin Vec3, x, z, ordinal int) (ResolvedTriangle, bool, error) {
	var points [3]Vec3
	if h.Diagonal == DiagonalAD {
		points[0] = h.point(x, z)
		if ordinal%2 == 0 {
			points[1], points[2] = h.point(x, z+1), h.point(x+1, z+1)
		} else {
			points[1], points[2] = h.point(x+1, z+1), h.point(x+1, z)
		}
	} else {
		points[1] = h.point(x, z+1)
		if ordinal%2 == 0 {
			points[0], points[2] = h.point(x, z), h.point(x+1, z)
		} else {
			points[0], points[2] = h.point(x+1, z), h.point(x+1, z+1)
		}
	}
	return resolvePoints(points, h.Area, obj, origin, ordinal)
}

func (a *preparedAsset) blockTree() *Index {
	g, h := a.grid, a.Heightfield
	var boxes []Bounds
	for z := 0; z < g.width; z += blockSize {
		for x := 0; x < g.width; x += blockSize {
			x1, z1 := x+blockSize, z+blockSize
			if x1 > g.width {
				x1 = g.width
			}
			if z1 > g.width {
				z1 = g.width
			}
			b := Bounds{h.point(x, z), h.point(x1, z1)}
			present := false
			for j := z; j <= z1; j++ {
				for i := x; i <= x1; i++ {
					if i < x1 && j < z1 && h.solid(j*g.width+i) {
						present = true
					}
					y := h.point(i, j).Y
					b.Min.Y = lower(b.Min.Y, y)
					b.Max.Y = upper(b.Max.Y, y)
				}
			}
			if present {
				g.blocks = append(g.blocks, z/blockSize*g.columns+x/blockSize)
				boxes = append(boxes, b)
			}
		}
	}
	return newBoundsIndex(boxes)
}

// Traverse each band one row at a time, interleaving its blocks so Visit
// observes exactly the same order as a densely expanded mesh.
func (a *preparedAsset) visitBlocks(ids []int, obj Instance, origin Vec3, box Bounds, visit func(ResolvedTriangle) error) error {
	g, h := a.grid, a.Heightfield
	for len(ids) > 0 {
		band := g.blocks[ids[0]] / g.columns
		end := 1
		for end < len(ids) && g.blocks[ids[end]]/g.columns == band {
			end++
		}
		for z := band * blockSize; z < (band+1)*blockSize && z < g.width; z++ {
			for _, id := range ids[:end] {
				col := g.blocks[id] % g.columns
				ordinal := 2 * g.first[z*g.columns+col]
				for x := col * blockSize; x < (col+1)*blockSize && x < g.width; x++ {
					if !h.solid(z*g.width + x) {
						continue
					}
					for side := 0; side < 2; side++ {
						tr, valid, err := h.resolveCell(obj, origin, x, z, ordinal)
						ordinal++
						if err != nil {
							return err
						}
						if valid && tr.Bounds.Intersects(box) {
							if err := visit(tr); err != nil {
								return err
							}
						}
					}
				}
			}
		}
		ids = ids[end:]
	}
	return nil
}
