package bake

import (
	"context"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/demiurgos-hub/navmesh-go/artifact"
	"github.com/demiurgos-hub/navmesh-go/geom"
)

// PreparedSource owns validated, instanced geometry for one exact origin and
// strictness policy. It is safe to share across concurrent builds; copies of the
// handle share the same immutable data and lazily constructed spatial index.
// Shared assets and their local indexes are retained once, while transformed
// triangles are materialized only for selected tiles. It retains no runtime snapshots.
// Update derives the source after a change without preparing the scene again.
// Its zero value is not a prepared source.
type PreparedSource struct{ data *preparedSourceData }

type preparedSourceData struct {
	origin   [3]uint64
	strict   bool
	geometry *geom.PreparedScene
	// source and resolved are the two fingerprints of geometry.
	source, resolved string
	// links are the authored links in ID order, disabled ones included.
	links        []geom.Link
	metadataOnce sync.Once
	volumes      []geom.Volume
	diagnostics  []geom.Diagnostic
	indexOnce    sync.Once
	index        *geom.PreparedIndex
}

// PrepareSource validates and privately copies a scene without building an
// index or navigation mesh. Later scene mutations cannot affect the result.
// Resolution is synchronous; large scenes should be prepared off the tick.
func PrepareSource(scene geom.Scene, origin geom.Vec3, strict bool) (*PreparedSource, error) {
	geometry, err := scene.Prepare(origin, strict)
	if err != nil {
		return nil, err
	}
	return newPreparedSource(geometry, origin, strict), nil
}

// PrepareAdoptedSource validates and privately copies the scene a bundle was
// baked from, given that bundle's resolved fingerprint, without resolving its
// placements; see geom.Scene.PrepareAdopted. The caller vouches that the
// fingerprint belongs to this scene, origin and strictness.
func PrepareAdoptedSource(scene geom.Scene, origin geom.Vec3, strict bool, resolvedFingerprint string) (*PreparedSource, error) {
	geometry, err := scene.PrepareAdopted(origin, strict, resolvedFingerprint)
	if err != nil {
		return nil, err
	}
	return newPreparedSource(geometry, origin, strict), nil
}

func newPreparedSource(geometry *geom.PreparedScene, origin geom.Vec3, strict bool) *PreparedSource {
	// World-space metadata includes disabled links; resolved links are local.
	return &PreparedSource{data: &preparedSourceData{origin: sourceOriginBits(origin), strict: strict, geometry: geometry,
		source: geometry.Fingerprint(), resolved: geometry.ResolvedFingerprint(), links: geometry.Source().Links}}
}

// Update returns the source after the changes and what they changed; s is
// unchanged and stays valid. Unchanged assets, their spatial indexes and
// unchanged placements are shared, so the cost follows the changed elements.
func (s *PreparedSource) Update(changes geom.Changes) (*PreparedSource, geom.UpdateSummary, error) {
	if s == nil || s.data == nil {
		return nil, geom.UpdateSummary{}, fmt.Errorf("bake: uninitialized prepared source")
	}
	geometry, summary, err := s.data.geometry.Update(changes)
	if err != nil {
		return nil, summary, err
	}
	next := &preparedSourceData{origin: s.data.origin, strict: s.data.strict, geometry: geometry,
		source: geometry.Fingerprint(), resolved: geometry.ResolvedFingerprint(), links: geometry.Source().Links}
	return &PreparedSource{data: next}, summary, nil
}

// Verified resolves every placement and recomputes the resolved fingerprint.
// It returns s when the fingerprint is confirmed, or an otherwise identical
// source carrying the recomputed one; only a source from PrepareAdoptedSource,
// or derived from one, can differ.
func (s *PreparedSource) Verified(ctx context.Context) (*PreparedSource, error) {
	if ctx == nil {
		return nil, fmt.Errorf("bake: nil context")
	}
	if s == nil || s.data == nil {
		return nil, fmt.Errorf("bake: uninitialized prepared source")
	}
	geometry, err := s.data.geometry.Verified(ctx)
	if err != nil {
		return nil, err
	}
	if geometry == s.data.geometry {
		return s, nil
	}
	next := &preparedSourceData{origin: s.data.origin, strict: s.data.strict, geometry: geometry,
		source: geometry.Fingerprint(), resolved: geometry.ResolvedFingerprint(), links: s.data.links}
	return &PreparedSource{data: next}, nil
}

// Scene returns the prepared scene for element lookups and source capture.
func (s *PreparedSource) Scene() *geom.PreparedScene {
	if s == nil || s.data == nil {
		return nil
	}
	return s.data.geometry
}

// Links returns independently owned authored links in ID order, including
// disabled ones, in world coordinates.
func (s *PreparedSource) Links() []geom.Link {
	if s == nil || s.data == nil {
		return nil
	}
	return copySourceLinks(s.data.links)
}

func sourceOriginBits(origin geom.Vec3) [3]uint64 {
	return [3]uint64{math.Float64bits(origin.X), math.Float64bits(origin.Y), math.Float64bits(origin.Z)}
}

func copySourceLinks(links []geom.Link) []geom.Link {
	owned := append([]geom.Link(nil), links...)
	for i := range owned {
		owned[i].Profiles = append([]string(nil), owned[i].Profiles...)
	}
	return owned
}

// SourceFingerprint identifies the validated authored source, or is empty for
// an uninitialized handle. It does not expose retained geometry.
func (s *PreparedSource) SourceFingerprint() string {
	if s == nil || s.data == nil {
		return ""
	}
	return s.data.source
}

// ResolvedFingerprint identifies the resolved geometry, or is empty for an
// uninitialized handle. Coordinates are relative to the prepared origin.
func (s *PreparedSource) ResolvedFingerprint() string {
	if s == nil || s.data == nil {
		return ""
	}
	return s.data.resolved
}

// Objects returns independently owned summaries of every placement with valid
// triangles, in resolution order, without expanding their triangles. Like
// TriangleCount and TriangleAt, its first call on an adopted source resolves
// every placement that no change has resolved yet.
func (s *PreparedSource) Objects() []geom.ResolvedObject {
	if s == nil || s.data == nil {
		return nil
	}
	return s.data.geometry.Objects()
}

// TriangleCount returns the number of resolved triangles.
func (s *PreparedSource) TriangleCount() int {
	if s == nil || s.data == nil {
		return 0
	}
	return s.data.geometry.TriangleCount()
}

// TriangleAt returns one resolved triangle entirely by value. No returned
// vertex or bounds can mutate the prepared source. Invalid indices return false.
func (s *PreparedSource) TriangleAt(index int) (geom.ResolvedTriangle, bool) {
	if s == nil || s.data == nil || index < 0 || index >= s.data.geometry.TriangleCount() {
		return geom.ResolvedTriangle{}, false
	}
	return s.data.geometry.TriangleAt(index)
}

// BuildTiles bakes selected columns from this immutable source; nil keys means
// the complete region. Origin must match bit-for-bit, including signed zero,
// and Strict must match. Every build still validates its configuration, limits,
// precision and output artifact. Results independently own all public arrays.
// The first nonempty build indexes the placements once, and a tile builds the
// local index of each asset it reaches the first time any build reaches it.
// Both are synchronous; cancellation is checked around the placement index.
func (s *PreparedSource) BuildTiles(ctx context.Context, c Config, keys []artifact.TileKey) (*Result, error) {
	if ctx == nil {
		return nil, fmt.Errorf("bake: nil context")
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s == nil || s.data == nil {
		return nil, fmt.Errorf("bake: uninitialized prepared source")
	}
	data := s.data
	if data.origin != sourceOriginBits(c.Settings.Origin) || data.strict != c.Strict {
		return nil, fmt.Errorf("bake: prepared source origin/strictness mismatch")
	}
	fingerprint, err := c.Fingerprint()
	if err != nil {
		return nil, err
	}
	if c.Revision == 0 {
		c.Revision = 1
	}
	regionKeys, err := TileKeys(c)
	if err != nil {
		return nil, err
	}
	validKeys := make(map[artifact.TileKey]bool, len(regionKeys))
	for _, key := range regionKeys {
		validKeys[key] = true
	}
	if keys == nil {
		keys = regionKeys
	}
	maxTiles := c.MaxTiles
	if maxTiles == 0 {
		maxTiles = 65536
	}
	if len(keys) > maxTiles {
		return nil, fmt.Errorf("bake: tile count exceeds %d", maxTiles)
	}
	seen := make(map[artifact.TileKey]bool, len(keys))
	for _, key := range keys {
		if !validKeys[key] || seen[key] {
			return nil, fmt.Errorf("bake: duplicate or out-of-region column %v", key)
		}
		seen[key] = true
	}
	// A strict source has no diagnostics. Otherwise this resolves every
	// placement of an adopted source once, to report all omitted triangles.
	data.metadataOnce.Do(func() {
		metadata := data.geometry.Metadata()
		data.volumes, data.diagnostics = metadata.Volumes, metadata.Diagnostics
	})
	if len(keys) > 0 {
		data.indexOnce.Do(func() { data.index = data.geometry.Index() })
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r := &Result{Bundle: artifact.Bundle{WorldID: c.WorldID, Revision: c.Revision, Profile: c.Profile, Settings: c.Settings,
		SourceFingerprint: data.source, ResolvedFingerprint: data.resolved,
		SettingsFingerprint: fingerprint, Links: copySourceLinks(data.links)}, Sources: append([]geom.Diagnostic(nil), data.diagnostics...)}
	for _, key := range keys {
		start := time.Now()
		t, d, e := buildTileGeometry(ctx, data.volumes, data.index.Visit, c, key, data.links)
		if e != nil {
			return nil, fmt.Errorf("bake: tile %v: %w", key, e)
		}
		d.Duration = time.Since(start)
		r.Bundle.Tiles = append(r.Bundle.Tiles, t)
		r.Diagnostics = append(r.Diagnostics, d)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := r.Bundle.Validate(); err != nil {
		return nil, err
	}
	return r, nil
}
