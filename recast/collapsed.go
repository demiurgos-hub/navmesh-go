package recast

// Three points of a contour can lie on one line, so a polygon mesh can hold
// polygons without area: a contour that touches itself or another one is
// triangulated across the contact, and removing a tile border vertex can leave
// only points of the border. Upstream Recast emits them too. They give an agent
// nothing to stand on, but their neighbors on both sides meet across them.

// ccw2 is twice the signed XZ area of three mesh vertices; it is negative for
// the clockwise winding of a valid polygon.
func (m *PolyMesh) ccw2(a, b, c uint16) int {
	u, v, w := m.Verts[int(a)*3:], m.Verts[int(b)*3:], m.Verts[int(c)*3:]
	return (int(v[0])-int(u[0]))*(int(w[2])-int(u[2])) - (int(w[0])-int(u[0]))*(int(v[2])-int(u[2]))
}

func (m *PolyMesh) sameXZ(a, b uint16) bool {
	u, v := m.Verts[int(a)*3:], m.Verts[int(b)*3:]
	return u[0] == v[0] && u[2] == v[2]
}

// strictlyBetween reports whether v lies inside the XZ segment from a to b.
func (m *PolyMesh) strictlyBetween(a, b, v uint16) bool {
	if m.ccw2(a, b, v) != 0 || m.sameXZ(a, v) || m.sameXZ(b, v) {
		return false
	}
	p, q, r := m.Verts[int(a)*3:], m.Verts[int(b)*3:], m.Verts[int(v)*3:]
	return min(int(p[0]), int(q[0])) <= int(r[0]) && int(r[0]) <= max(int(p[0]), int(q[0])) &&
		min(int(p[2]), int(q[2])) <= int(r[2]) && int(r[2]) <= max(int(p[2]), int(q[2]))
}

// collapsed reports whether every vertex of a polygon lies on one line. A
// polygon whose parts merely cancel out has zero signed area too, but is broken
// and left to the validation.
func (m *PolyMesh) collapsed(verts []uint16) bool {
	far := verts[0]
	for _, v := range verts {
		if !m.sameXZ(verts[0], v) {
			far = v
			break
		}
	}
	for _, v := range verts {
		if m.ccw2(verts[0], far, v) != 0 {
			return false
		}
	}
	return true
}

func (m *PolyMesh) polyVerts(i int) []uint16 {
	p := m.Polys[i*m.Nvp*2:]
	return p[:countPolyVerts(p, m.Nvp)]
}

// flatPolys counts the polygons that do not enclose an area clockwise.
func (m *PolyMesh) flatPolys() int {
	count := 0
	for i := 0; i < m.Npolys; i++ {
		p, area := m.polyVerts(i), 0
		for j := 2; j < len(p); j++ {
			area += m.ccw2(p[0], p[j-1], p[j])
		}
		if area >= 0 {
			count++
		}
	}
	return count
}

type loosePoly struct {
	verts []uint16
	reg   uint16
	area  uint8
}

// dropCollapsedPolys leaves out every polygon without area and joins what it
// separated. It runs before adjacency is calculated, which then finds the
// neighbors on both sides, the tile's portals and the walls by themselves. That
// needs both sides to have the same edges: a neighbor along the longer side of
// a dropped polygon is cut in two where a vertex of that polygon divides its
// edge. The surface covered does not change. It returns the number left out; a
// mesh without such polygons is not touched.
func dropCollapsedPolys(m *PolyMesh) int {
	dropped := 0
	for i := 0; i < m.Npolys; i++ {
		if m.collapsed(m.polyVerts(i)) {
			dropped++
		}
	}
	if dropped == 0 {
		return 0
	}
	polys := make([]loosePoly, m.Npolys)
	for i := range polys {
		polys[i] = loosePoly{append([]uint16(nil), m.polyVerts(i)...), m.Regs[i], m.Areas[i]}
	}
	for i := 0; i < len(polys); i++ {
		if !m.collapsed(polys[i].verts) {
			continue
		}
		flat := polys[i].verts
		polys = append(polys[:i], polys[i+1:]...)
		i--
		m.weld(polys, flat)
		for j, a := range flat {
			b := flat[(j+1)%len(flat)]
			for {
				// The nearest vertex first, so that the rest of the edge remains.
				next, found := b, false
				for _, v := range flat {
					if m.strictlyBetween(a, next, v) {
						next, found = v, true
					}
				}
				if !found {
					break
				}
				polys = m.cutEdges(polys, a, b, next)
				a = next
			}
		}
	}

	m.Npolys = len(polys)
	m.MaxPolys = max(m.MaxPolys, m.Npolys)
	m.Polys = make([]uint16, m.MaxPolys*m.Nvp*2)
	for i := range m.Polys {
		m.Polys[i] = meshNullIdx
	}
	m.Regs = make([]uint16, m.MaxPolys)
	m.Areas = make([]uint8, m.MaxPolys)
	for i, p := range polys {
		copy(m.Polys[i*m.Nvp*2:], p.verts)
		m.Regs[i], m.Areas[i] = p.reg, p.area
	}
	return dropped
}

// weld gives vertices of a dropped polygon that share an XZ position one index.
// Contours that meet in a point can disagree about its height there, and the
// neighbors of the polygon must agree on it to be joined.
func (m *PolyMesh) weld(polys []loosePoly, flat []uint16) {
	for i, from := range flat {
		for _, to := range flat[:i] {
			if from == to || !m.sameXZ(from, to) {
				continue
			}
			for _, p := range polys {
				if indexOf(p.verts, from) >= 0 && indexOf(p.verts, to) >= 0 && !m.collapsed(p.verts) {
					return
				}
			}
			for _, p := range polys {
				replaceIndex(p.verts, from, to)
			}
			replaceIndex(flat, from, to)
			break
		}
	}
}

func indexOf(verts []uint16, v uint16) int {
	for i := range verts {
		if verts[i] == v {
			return i
		}
	}
	return -1
}

func replaceIndex(verts []uint16, from, to uint16) {
	for i := range verts {
		if verts[i] == from {
			verts[i] = to
		}
	}
}

// cutEdges divides the edge between a and b at v in every polygon that has it.
// One without area, still to be dropped, takes v as another vertex. Any other is
// cut in two from v, because a vertex in the middle of a straight edge would not
// survive the rounding of tile coordinates as a convex corner.
func (m *PolyMesh) cutEdges(polys []loosePoly, a, b, v uint16) []loosePoly {
	for i, n := 0, len(polys); i < n; i++ {
		verts := polys[i].verts
		edge := -1
		for j := range verts {
			c, d := verts[j], verts[(j+1)%len(verts)]
			if c == a && d == b || c == b && d == a {
				edge = j
				break
			}
		}
		if edge < 0 {
			continue
		}
		// Rotate the polygon so that it starts at v, in the middle of the edge.
		around := append([]uint16{v}, verts[edge+1:]...)
		around = append(around, verts[:edge+1]...)
		if m.collapsed(verts) {
			polys[i].verts = around
			continue
		}
		// Of the possible cuts, take the one whose smaller part is largest.
		best, bestArea := 0, 0
		for j := 2; j < len(around)-1; j++ {
			first, second := 0, 0
			for k := 1; k < len(around)-1; k++ {
				if area := -m.ccw2(v, around[k], around[k+1]); k < j {
					first += area
				} else {
					second += area
				}
			}
			if smaller := min(first, second); smaller > bestArea {
				best, bestArea = j, smaller
			}
		}
		if best == 0 {
			continue // It is not convex: the validation refuses it.
		}
		polys[i].verts = append([]uint16(nil), around[:best+1]...)
		polys = append(polys, loosePoly{append([]uint16{v}, around[best:]...), polys[i].reg, polys[i].area})
	}
	return polys
}
