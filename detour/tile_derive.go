package detour

import "unsafe"

// Freeze ends every change to the mesh: AddTile, RemoveTile, ReplaceTile,
// SetPolyFlags, SetPolyArea, RestoreTileState and Init fail afterwards. A frozen
// mesh may be read concurrently and may share its tile arrays with meshes
// derived from it. Writing a tile's arrays directly remains the caller's error.
func (m *DtNavMesh) Freeze() { m.m_frozen = true }

// Frozen reports whether Freeze was called.
func (m *DtNavMesh) Frozen() bool { return m != nil && m.m_frozen }

// Derive returns an unfrozen mesh holding the same tiles in the same slots with
// the same salts, so every polygon reference of m means the same in it. It
// copies the tile table and position lookup and shares each tile's arrays.
//
// The derived mesh copies a tile's polygon and link arrays, and its vertices if
// it owns off-mesh connections, before AddTile or RemoveTile first relinks that
// tile; other arrays are never written. m is therefore unchanged by anything
// done to the derived mesh, and stays readable while that happens.
//
// maxTiles is the wanted tile capacity; a smaller value keeps m's. Derive
// returns nil if m is not frozen or the capacity exceeds what m's reference
// layout can address: build a new mesh then.
func (m *DtNavMesh) Derive(maxTiles int) *DtNavMesh {
	if m == nil || !m.m_frozen || len(m.m_tiles) == 0 {
		return nil
	}
	old := len(m.m_tiles)
	if maxTiles < old {
		maxTiles = old
	}
	if uint64(maxTiles) > 1<<m.m_tileBits {
		return nil
	}
	d := &DtNavMesh{}
	*d = *m
	d.m_frozen = false
	d.m_tiles = make([]DtMeshTile, maxTiles)
	copy(d.m_tiles, m.m_tiles)
	d.m_maxTiles = int32(maxTiles)
	d.m_params.MaxTiles = uint32(maxTiles)
	d.m_owned = make([]bool, maxTiles)
	base := uintptr(unsafe.Pointer(&m.m_tiles[0]))
	moved := func(tile *DtMeshTile) *DtMeshTile {
		if tile == nil {
			return nil
		}
		return &d.m_tiles[(uintptr(unsafe.Pointer(tile))-base)/uintptr(sizeofMeshTile)]
	}
	for i := 0; i < old; i++ {
		d.m_tiles[i].Next = moved(d.m_tiles[i].Next)
	}
	d.m_posLookup = make([]*DtMeshTile, len(m.m_posLookup))
	for i, tile := range m.m_posLookup {
		d.m_posLookup[i] = moved(tile)
	}
	d.m_nextFree = moved(m.m_nextFree)
	// New slots follow the free ones m already had, lowest index first, as Init
	// orders them.
	tail := &d.m_nextFree
	for *tail != nil {
		tail = &(*tail).Next
	}
	for i := old; i < maxTiles; i++ {
		d.m_tiles[i].Salt = 1
		*tail = &d.m_tiles[i]
		tail = &d.m_tiles[i].Next
	}
	return d
}

// OwnsTile reports whether the mesh may write the link state of the tile in slot
// i: always for a mesh built by Init, and for a derived mesh once it added or
// relinked that tile. The slots a derived mesh owns are those whose links differ
// from its base.
func (m *DtNavMesh) OwnsTile(i int) bool {
	if m == nil || i < 0 || i >= len(m.m_tiles) {
		return false
	}
	return m.m_owned == nil || m.m_owned[i]
}

func (m *DtNavMesh) tileIndex(tile *DtMeshTile) int {
	return int((uintptr(unsafe.Pointer(tile)) - uintptr(unsafe.Pointer(&m.m_tiles[0]))) / uintptr(sizeofMeshTile))
}

// adopt records a tile whose arrays AddTile just decoded.
func (m *DtNavMesh) adopt(tile *DtMeshTile) {
	if m.m_owned != nil {
		m.m_owned[m.tileIndex(tile)] = true
	}
}

// own makes a shared tile's link state private before it is first written.
func (m *DtNavMesh) own(tile *DtMeshTile) {
	if m.m_owned == nil {
		return
	}
	i := m.tileIndex(tile)
	if m.m_owned[i] {
		return
	}
	m.m_owned[i] = true
	tile.Polys = append([]DtPoly(nil), tile.Polys...)
	tile.Links = append([]DtLink(nil), tile.Links...)
	if len(tile.OffMeshCons) != 0 {
		// Linking snaps a connection's end vertex onto the tile it lands in.
		tile.Verts = append([]float32(nil), tile.Verts...)
	}
}
