package recast

// A distance-bounded wall chord can cross another contour edge in a narrow
// region. Retain raw samples until those new intersections disappear. Region
// portals are not refined here: independently changing their subdivisions would
// break adjacency to the neighboring contour. Existing shared endpoints remain
// valid for weakly simple contours; an already crossing raw edge is not repaired.
func refineCrossingWallEdges(points, simplified []int) []int {
	pn := len(points) / 4
	for {
		split := -1
		for i := 0; i < len(simplified)/4 && split < 0; i++ {
			ni := (i + 1) % (len(simplified) / 4)
			a, b := simplified[i*4:], simplified[ni*4:]
			for j := i + 1; j < len(simplified)/4; j++ {
				nj := (j + 1) % (len(simplified) / 4)
				if j == ni || nj == i {
					continue
				}
				c, d := simplified[j*4:], simplified[nj*4:]
				if vequalInt(a, c) || vequalInt(a, d) || vequalInt(b, c) || vequalInt(b, d) || !intersectInt(a, b, c, d) {
					continue
				}
				for _, edge := range []int{i, j} {
					start := simplified[edge*4+3]
					end := simplified[((edge+1)%(len(simplified)/4))*4+3]
					count := (end - start + pn) % pn
					if count > 1 && points[((start+1)%pn)*4+3]&contourRegMask == 0 {
						split = edge
						break
					}
				}
				if split >= 0 {
					break
				}
			}
		}
		if split < 0 {
			return simplified
		}
		start := simplified[split*4+3]
		end := simplified[((split+1)%(len(simplified)/4))*4+3]
		index := (start + ((end-start+pn)%pn)/2) % pn
		at := (split + 1) * 4
		simplified = append(simplified, 0, 0, 0, 0)
		copy(simplified[at+4:], simplified[at:len(simplified)-4])
		copy(simplified[at:at+3], points[index*4:index*4+3])
		simplified[at+3] = index
	}
}

// Simplification treats each contour alone, so the outline of a region and the
// outline of a hole in it can each move by the allowed error into the narrow
// lane between them until they touch or cross. Triangulation then bridges the
// lane with polygons that have no area, or fails. separateContours keeps raw
// samples of the wall edges involved until every lane has its width again.
// Verts still hold sample indices here. Region portals are not refined, for the
// reason given above, and walls whose raw samples meet stay in contact.
func separateContours(conts []Contour, maxError float32, maxEdgeLen, buildFlags int) {
	for changed := true; changed; {
		changed = false
		for i := range conts {
			for j := i + 1; j < len(conts); j++ {
				if conts[i].Reg != conts[j].Reg {
					continue
				}
				for {
					c := splitTouchingWallEdge(&conts[i], &conts[j])
					if c == nil {
						break
					}
					before := c.Nverts
					c.Verts = removeDegenerateSegments(limitContour(c.RVerts, c.Verts, maxError, maxEdgeLen, buildFlags))
					c.Nverts = len(c.Verts) / 4
					if c.Nverts <= before {
						break // The samples meet here: nothing is gained.
					}
					changed = true
				}
			}
		}
	}
}

// splitTouchingWallEdge finds an edge of a that meets an edge of b away from
// their ends, splits the one that strays further from its raw samples at its
// farthest sample, and returns the contour it changed, or nil.
func splitTouchingWallEdge(a, b *Contour) *Contour {
	for i := 0; i < len(a.Verts)/4; i++ {
		p, q := a.Verts[i*4:], a.Verts[nextIdx(i, len(a.Verts)/4)*4:]
		for j := 0; j < len(b.Verts)/4; j++ {
			r, s := b.Verts[j*4:], b.Verts[nextIdx(j, len(b.Verts)/4)*4:]
			if vequalInt(p, r) || vequalInt(p, s) || vequalInt(q, r) || vequalInt(q, s) || !intersectInt(p, q, r, s) {
				continue
			}
			c, edge := a, i
			sample, distance := farthestWallSample(a, i)
			if other, d := farthestWallSample(b, j); d > distance {
				c, edge, sample, distance = b, j, other, d
			}
			if distance == 0 {
				continue
			}
			at := (edge + 1) * 4
			verts := append([]int(nil), c.Verts[:at]...)
			verts = append(verts, c.RVerts[sample*4], c.RVerts[sample*4+1], c.RVerts[sample*4+2], sample)
			c.Verts = append(verts, c.Verts[at:]...)
			return c
		}
	}
	return nil
}

// farthestWallSample returns the raw sample farthest from a wall edge and its
// squared distance, which is zero for a region portal and for an edge that
// follows its samples exactly.
func farthestWallSample(c *Contour, edge int) (sample int, distance float32) {
	pn := len(c.RVerts) / 4
	p, q := c.Verts[edge*4:], c.Verts[nextIdx(edge, len(c.Verts)/4)*4:]
	first := (p[3] + 1) % pn
	if c.RVerts[first*4+3]&contourRegMask != 0 {
		return 0, 0
	}
	for i := first; i != q[3]; i = (i + 1) % pn {
		if d := distancePtSegInt(c.RVerts[i*4], c.RVerts[i*4+2], p[0], p[2], q[0], q[2]); d > distance {
			sample, distance = i, d
		}
	}
	return sample, distance
}
