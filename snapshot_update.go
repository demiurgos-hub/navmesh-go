package navmesh

import (
	"errors"
	"math"
	"sort"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/detour"
)

// RebuildColumns builds the snapshot that follows this one from updated
// metadata and replacement tile columns. update must keep this snapshot's
// world, profile and settings, supply the complete current link metadata, and
// contain tiles only in replaceColumns. Column keys have layer zero; replacement
// removes every old layer before inserting update's tiles. unavailable removes
// complete columns, including replacements. An explicit empty tile represents
// loaded empty space. As with NewSnapshot, the caller supplies snapshot and tile
// revision identities; advance them when geometry changes so retained
// dependency checks remain valid.
//
// The cost follows the replaced columns and their neighbours, plus one small
// table entry per tile. Caller-owned update data is copied. The new snapshot
// shares the unchanged tiles with this one, construction and runtime arrays
// alike, as immutable data; only the replaced tiles are built, and only they
// and the tiles around them are relinked, on private copies of their link
// state. Unchanged tiles keep their polygon references; a reference into a
// replaced tile never resolves in the new snapshot. The order of links inside a
// polygon follows the order of changes, so a search may break an exact tie in
// cost differently than on a snapshot assembled from scratch.
//
// update is validated like a bundle of its own; of the merged bundle, the
// portable limits and the link metadata of every tile owning an off-mesh
// connection are checked, which is all that tiles valid in this snapshot can
// break. A change that does not fit this snapshot's reference layout, such as
// more tiles than its slots can address, assembles every tile again as
// NewSnapshot does. Failure leaves this snapshot and caller inputs unchanged.
// Retain the base lease for this call.
func (s *Snapshot) RebuildColumns(update artifact.Bundle, replaceColumns, unavailable []artifact.TileKey) (*Snapshot, error) {
	if s == nil {
		return nil, errors.New("navmesh: nil base snapshot")
	}
	base := s.bundle
	if update.WorldID != base.WorldID || update.Profile != base.Profile || update.Settings != base.Settings || update.SettingsFingerprint != base.SettingsFingerprint {
		return nil, errors.New("navmesh: incompatible construction update")
	}
	replace, err := s.columnSet(replaceColumns)
	if err != nil {
		return nil, err
	}
	unloaded, err := s.columnSet(unavailable)
	if err != nil {
		return nil, err
	}
	for _, tile := range update.Tiles {
		if !replace[artifact.TileKey{X: tile.Key.X, Z: tile.Key.Z}] {
			return nil, errors.New("navmesh: replacement tile outside selected columns")
		}
	}
	owned, err := update.Clone()
	if err != nil {
		return nil, err
	}
	change := snapshotChange{usage: s.usage, columns: s.columns}
	for column := range replace {
		change.removed = append(change.removed, column)
	}
	for column := range unloaded {
		if !replace[column] {
			change.removed = append(change.removed, column)
		}
	}
	sort.Slice(change.removed, func(i, j int) bool { return tileKeyLess(change.removed[i], change.removed[j]) })
	// Both tile lists are in key order, and so is their merge.
	added := owned.Tiles[:0]
	for _, tile := range owned.Tiles {
		if !unloaded[artifact.TileKey{X: tile.Key.X, Z: tile.Key.Z}] {
			added = append(added, tile)
		}
	}
	change.added = added
	tiles := make([]*artifact.Tile, 0, len(s.source)+len(added))
	next, gone := 0, 0
	for _, tile := range s.source {
		// The removed columns are in key order as well: walk them alongside.
		column := artifact.TileKey{X: tile.Key.X, Z: tile.Key.Z}
		for gone < len(change.removed) && tileKeyLess(change.removed[gone], column) {
			gone++
		}
		if gone < len(change.removed) && change.removed[gone] == column {
			change.dropped = append(change.dropped, tile.Key)
			change.usage = change.usage.Sub(artifact.TileUsage(*tile))
			if n := len(change.dropped); n == 1 || change.dropped[n-2].X != tile.Key.X || change.dropped[n-2].Z != tile.Key.Z {
				change.columns--
			}
			continue
		}
		for ; next < len(added) && tileKeyLess(added[next].Key, tile.Key); next++ {
			tiles = append(tiles, &added[next])
		}
		tiles = append(tiles, tile)
	}
	for ; next < len(added); next++ {
		tiles = append(tiles, &added[next])
	}
	for i := range added {
		change.usage = change.usage.Add(artifact.TileUsage(added[i]))
		if i == 0 || added[i-1].Key.X != added[i].Key.X || added[i-1].Key.Z != added[i].Key.Z {
			change.columns++
		}
	}
	if uint64(len(tiles)) > artifact.DefaultLimits().MaxTiles {
		return nil, errors.New("navmesh: merged tile limit exceeded")
	}
	merged := owned
	merged.Tiles = nil
	// The tiles that own off-mesh connections: kept ones, then replacements.
	var linked []artifact.Tile
	for _, key := range s.linked {
		column := artifact.TileKey{X: key.X, Z: key.Z}
		if replace[column] || unloaded[column] {
			continue
		}
		i := sort.Search(len(tiles), func(i int) bool { return !tileKeyLess(tiles[i].Key, key) })
		linked = append(linked, *tiles[i])
	}
	for i := range added {
		if !added[i].Empty && added[i].Parameters.OffMeshConCount > 0 {
			linked = append(linked, added[i])
		}
	}
	sort.Slice(linked, func(i, j int) bool { return tileKeyLess(linked[i].Key, linked[j].Key) })
	if err := merged.ValidateTileLinks(linked); err != nil {
		return nil, err
	}
	for i := range linked {
		change.linked = append(change.linked, linked[i].Key)
	}
	if err := merged.MetadataUsage().Add(change.usage).Within(artifact.DefaultLimits(), len(tiles)); err != nil {
		return nil, err
	}
	derived, err := s.derive(merged, tiles, &change)
	if err == errLayout {
		merged.Tiles = make([]artifact.Tile, len(tiles))
		for i, tile := range tiles {
			merged.Tiles[i] = *tile
		}
		return assembleSnapshot(merged)
	}
	return derived, err
}

// snapshotChange is what RebuildColumns worked out while merging the bundles.
type snapshotChange struct {
	removed []artifact.TileKey // replaced and unloaded columns, in key order
	dropped []artifact.TileKey // the base tiles in those columns
	added   []artifact.Tile    // the tiles that replace them, in key order
	usage   artifact.Usage
	columns int
	linked  []artifact.TileKey
}

// errLayout reports a change that the base mesh's references cannot address.
var errLayout = errors.New("navmesh: change exceeds the reference layout")

// derive builds the snapshot of validated merged metadata and tiles on a mesh
// derived from this one. It writes nothing this snapshot holds.
func (s *Snapshot) derive(b artifact.Bundle, tiles []*artifact.Tile, change *snapshotChange) (*Snapshot, error) {
	if b.Revision == 0 {
		b.Revision = 1
	}
	mesh := s.mesh.Derive(len(tiles))
	if mesh == nil {
		return nil, errLayout
	}
	slots := int(mesh.GetMaxTiles())
	next := &Snapshot{identity: &snapshotIdentity{}, mesh: mesh, bundle: b, source: tiles, links: linkMap(b.Links), usage: change.usage, columns: change.columns, linked: change.linked,
		tiles: make(map[artifact.TileKey]uint64, len(tiles)), dependencies: make([]surfaceTileDependency, slots), local: make([]*tileRegions, slots)}
	copy(next.dependencies, s.dependencies)
	copy(next.local, s.local)
	for key, revision := range s.tiles {
		next.tiles[key] = revision
	}
	for _, key := range change.dropped {
		delete(next.tiles, key)
	}
	var layers [32]*detour.DtMeshTile
	for _, column := range change.removed {
		for _, tile := range layers[:mesh.GetTilesAt(column.X, column.Z, layers[:], len(layers))] {
			ref := mesh.GetTileRef(tile)
			slot := mesh.DecodePolyIdTile(detour.DtPolyRef(ref))
			if detour.DtStatusFailed(mesh.RemoveTile(ref, nil, nil)) {
				return nil, errors.New("navmesh: replaced tile is missing from the runtime mesh")
			}
			next.dependencies[slot], next.local[slot] = surfaceTileDependency{}, nil
		}
	}
	for i := range change.added {
		tile := &change.added[i]
		next.tiles[tile.Key] = tile.Revision
		if tile.Empty {
			continue
		}
		if uint32(tile.Parameters.PolyCount+tile.Parameters.OffMeshConCount) > mesh.GetParams().MaxPolys {
			return nil, errLayout
		}
		if err := next.addTile(tile); err != nil {
			return nil, err
		}
	}
	next.incomplete = next.columns != gridColumns(b.Settings)
	next.index()
	return next, nil
}

func tileKeyLess(a, b artifact.TileKey) bool {
	if a.X != b.X {
		return a.X < b.X
	}
	if a.Z != b.Z {
		return a.Z < b.Z
	}
	return a.Layer < b.Layer
}

func (s *Snapshot) columnSet(keys []artifact.TileKey) (map[artifact.TileKey]bool, error) {
	if uint64(len(keys)) > artifact.DefaultLimits().MaxTiles {
		return nil, errors.New("navmesh: too many update columns")
	}
	settings := s.bundle.Settings
	width := settings.CellSize * float64(settings.TileSize)
	x0 := math.Floor((settings.Bounds.Min.X - settings.Origin.X) / width)
	x1 := math.Ceil((settings.Bounds.Max.X - settings.Origin.X) / width)
	z0 := math.Floor((settings.Bounds.Min.Z - settings.Origin.Z) / width)
	z1 := math.Ceil((settings.Bounds.Max.Z - settings.Origin.Z) / width)
	set := make(map[artifact.TileKey]bool, len(keys))
	for _, key := range keys {
		if key.Layer != 0 || float64(key.X) < x0 || float64(key.X) >= x1 || float64(key.Z) < z0 || float64(key.Z) >= z1 || set[key] {
			return nil, errors.New("navmesh: duplicate or invalid update column")
		}
		set[key] = true
	}
	return set, nil
}
