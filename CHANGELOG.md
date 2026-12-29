# Changelog

## [Unreleased]

### Fixed

- `Query.Project` could answer `Ambiguous` where two pieces of one floor meet at
  slightly different heights, most often at a tile border. Equally near surfaces
  are now ambiguous only if their heights differ by more than the profile's
  `MaxClimb`. Otherwise the highest is selected, whatever the order of the
  polygons. The fix works with existing meshes without rebaking.
- One polygon without area no longer fails a whole bake. Most came from a lane
  about one cell wide between a region's outline and a hole in it: simplified
  separately, the two walls could touch or cross. Such a tile now keeps more
  contour vertices there, so agents can still use the lane. Any polygon without
  area that remains is left out and its neighbors are joined to each other. A
  tile in which no polygon has an area is empty. Tiles without the fault are
  baked byte for byte as before, and broken polygons are still refused.
  `recast.BuildPolyMeshChecked` leaves such polygons out as well.

## [0.1.1] - 2026-12-17

### Added

- Bake and rebuild terrain from compact normalized heightfields with holes and either cell diagonal. Use keyed literals for `geom.Asset` when upgrading. It now has a `Heightfield` field.

### Fixed

- Surface movement to an exact point on a linked tile edge could jump back
  to a distant wall when adjacent tiles rounded the edge differently. The fix
  works with existing meshes without rebaking.

## [0.1.0] - 2026-12-11

- A source derived by `PreparedSource.Update` / `geom.PreparedScene.Update`
  derives its placement index from its predecessor's instead of building a
  tree over every placement on its first build. The derived index shares the
  tree and holds the changed placements beside it; a new tree is built only
  when the predecessor had none or more than about a thousand placements have
  changed since the last one. Tiles are byte-identical: the index only selects
  candidate placements, in ID order as before. `geom.PreparedScene.NewIndex`
  still builds an independent index from every placement.

- `Snapshot.RebuildColumns` costs what the replaced columns and their
  neighbours cost, plus one small table entry per tile, instead of assembling
  every tile again. The new snapshot shares each unchanged runtime tile with
  its base and relinks only the tiles around the replaced ones, on private
  copies of their link state. Unchanged tiles keep their polygon references; a
  reference into a replaced tile never resolves in the new snapshot. Of the
  merged bundle it checks the portable limits and the link metadata of tiles
  owning off-mesh connections, which is what tiles valid in the base can
  break. A rebuilt snapshot has the polygons, links and regions of one
  assembled from scratch; the order of links inside a polygon follows the
  order of changes, so a search may break an exact tie in cost differently.
  `detour.DtNavMesh` gains `Derive`, `Freeze`, `Frozen` and `OwnsTile`; a
  snapshot's mesh is frozen. `RemoveTile` now returns the end vertex of an
  off-mesh connection that landed in the removed tile to its authored position.
  `artifact` gains `Usage`, `TileUsage`, `Bundle.MetadataUsage` and
  `Bundle.ValidateTileLinks`.

- A snapshot's reference layout gives polygon indices every bit its tile slots
  leave, so a tile rebuilt later may hold more polygons than any tile did when
  the snapshot was assembled. Polygon reference values differ from earlier
  releases; they were never persistent.

- Region labelling has two levels: polygons are grouped per tile when the tile
  is built, and each snapshot joins those groups across tile borders. The
  per-snapshot pass no longer reads polygons, and `PathPossible` is unchanged.

- A build can use several processors. `bake.Config.Workers` is the number of
  goroutines `BuildTiles` bakes tiles on and `bake.PrepareSourceConcurrent` /
  `geom.Scene.PrepareConcurrent` resolve placements on; all are joined before
  the call returns. Bundles, fingerprints, diagnostics and the reported error
  are those of the sequential build, which zero or one still selects. The
  count is left out of the settings fingerprint and is never serialized.
  `dynamic.New` bakes on its configuration's count and `World.SetWorkers`
  changes it for later `Prepare` calls; `dynamic.Restore` bakes on the calling
  goroutine. `navmesh-bake` gains `-workers`, which defaults to every
  processor.

- A source change now costs time in proportion to the objects it touches
  instead of to the scene. `bake.PreparedSource.Update` and
  `geom.PreparedScene.Update` derive the next source from the previous one,
  sharing every unchanged asset, its local spatial index and every unchanged
  placement; `dynamic.World.Apply` uses them and validates, transforms and
  hashes only the changed elements. Asset indexes are built the first time a
  tile reaches the asset rather than all at once on the first build of every
  new source, and their construction selects medians instead of sorting each
  level. Baked tiles are byte-identical.

- Source and resolved fingerprints are sums modulo 2^256 of one hash per asset,
  object, volume and link (see `docs/FORMAT.md`), so a change updates them from
  the changed elements. Their values differ from earlier releases: rebake
  persisted bundles, and note that `dynamic` checkpoints written earlier fail
  their source fingerprint check on restore. The sums identify caches and
  checkpoints; they are not collision resistant against crafted input.

- `dynamic.Adopt` no longer resolves the adopted source at all, and
  `World.ResolveSource` is removed. The bundle's resolved fingerprint is
  trusted, and later changes resolve only the placements they touch.
  `World.VerifySource` is the opt-in check: it resolves every placement and, if
  the recomputed fingerprint differs from the bundle's, dirties every column so
  the next `Prepare` rebakes from source. `bake.PrepareAdoptedSource`,
  `geom.Scene.PrepareAdopted` and `Verified` expose the same steps. A source
  that is not strict still resolves every placement on its first build, to
  report all omitted triangles.

- `dynamic.Changes` is now an alias of `geom.Changes`. `dynamic.World.Desired`
  and checkpoints list source elements in ID order.

- `Surface.PathPossible` reports in constant time, without allocating, whether
  any route can join two surfaces of one snapshot, as A* `IsPathPossible` does.
  Snapshot assembly labels connected regions through every Detour link,
  including tile portals and attached authored links, treating links as two-way
  and ignoring filters: `Unreachable` proves `FindPath` cannot complete,
  `Complete` only that it may. Regions touching unloaded columns report
  `Unloaded` when they differ. Labels add about four bytes per polygon.

- `dynamic.Adopt` publishes a previously baked bundle for the exact source scene
  and configuration without baking or resolving it. It verifies source and
  settings fingerprints, identity, revision and complete column coverage, then
  accepts the same live `Apply`/`Prepare`/`Commit` updates as `dynamic.New`.

- Object digests in resolved fingerprints hash fixed binary triangle records
  instead of canonical JSON. `bake.PreparedSource.Objects` exposes each
  placement's bounds and triangle digest without expanding its triangles.

- Contour triangulation checks both endpoint interior cones before clipping an
  ear, preserving obstacle holes at duplicated bridge vertices instead of
  leaving a reversed final triangle.

- Narrow walkable contours retain raw wall samples when simplified chords cross
  or touch another edge. Refinement preserves the configured distance/edge limits
  and shared region portals instead of emitting invalid reversed polygons.

- Tile creation validation reports the invalid section and polygon/edge indices,
  preserving the same strict geometry and bounds checks.

- Added explicit binary32 clearance-ratio arithmetic for float-authored
  navigation settings. Height/radius ceil and climb floor share one conversion
  across validation, tile padding and baking. Binary64 remains the default with
  unchanged fingerprints and artifact bytes; binary32 artifacts use a required
  feature bit so older readers reject the new policy explicitly.

- Prepared navigation sources keep canonical assets and placement bounds rather
  than fully expanded per-instance triangles. Tile builds share local asset
  indexes and materialize only selected geometry, preserving exact fingerprints,
  rasterization order, transforms, diagnostics and independently owned results.
  Added `geom.Scene.Prepare` for reusable immutable instanced source queries.

- Added `geom.Scene.Validate` for full source/transform validation without
  retaining expanded triangles or computing discarded geometry fingerprints.
  It shares admission rules with `Resolve`, including strict degeneracy and
  enabled metadata overflow checks.

- Added coherent cached regional safety captures, conservative full-height dirty
  columns, unchanged-polygon support rebasing and managed retention diagnostics.
- Changed columns remain quarantined across leased retired generations, allowing
  hosts to budget rebases while distant old-view agents continue moving safely.
- Generation-scoped safety lets current views resume independently of unrelated
  retired leases. Captures and topology identities retain lightweight immutable
  metadata without extending runtime snapshot lifetimes.
  Scoped checks recognize exact current/leased snapshot identities, including
  separate no-op publications at one revision, and reject matching foreign data.
- Added strict whole-corridor transfer with `RebaseUnchangedPath`. Unchanged
  paths preserve corner order, endpoints and limiting status without repair;
  changed dependencies are rejected so hosts can select repair or replanning.
- Query scratch and search pools grow lazily within configured limits. Projection,
  movement without visited output and raycast reuse temporary storage; returned
  paths, corners, links and visited lists keep independent ownership. Strictly
  interior movement within one ground polygon needs no traversal scratch.
  Projection candidates grow on demand, and path extraction reserves at most
  the visited-node count within the configured corridor limit.
- Added `MoveWithoutVisited` and value/append path accessors for hosts that do not
  need visited-surface output or intermediate corner copies.
- Added deterministic terrain, multilevel and construction qualification worlds
  with ordinary-Git configuration fixtures and a standalone generator.
- Added a separate static capacity corridor with long, bidirectionally reachable
  routes for both clearance profiles. Multilevel floors use exterior ramps and
  overlapping landings, with baked connectivity regressions for every level.
- Corrected Recast border-vertex removal loops that skipped their first polygon
  edge and could index an empty vertex slot on repeated terrain features.
- Watershed regions now use the blurred distance field, matching the pinned C++
  implementation on the expanded terrain corpus.
- Projection ambiguity compares distances in consistent units, so adjacent
  terrain polygons do not incorrectly appear to be competing floors.
- Detail-height sampling uses stable triangle coordinates and a selected-polygon
  edge fallback, avoiding movement failures on thin terrain triangles. Edge
  rounding has a numeric margin capped by polygon size and agent radius; it
  does not change gameplay support tolerances or choose another floor.
- Artifact cloning and retained-source hashing preserve canonical bytes and
  ownership without whole-bundle serialization buffers. Search nodes grow in
  stable bounded blocks; node-pool memory accounting reports allocated storage.
- Column rebuilds share private immutable construction arrays for untouched
  tiles while assembling independent runtime meshes. Replacement inputs are
  copied and the complete merged bundle retains normal validation and limits.
- Added opaque `bake.PreparedSource` reuse for repeated builds. Dynamic worlds
  retain validated geometry and a lazy spatial index per desired source capture,
  avoiding repeated resolution while preserving independently owned outputs.
  This trades retained source/index memory for less repeated build work without
  retaining runtime snapshots.
- Checked path corners preserve authored off-mesh transitions even when their
  endpoints share horizontal coordinates, so hosts still run traversal policy.
- Link metadata edits invalidate all affected columns even when attached
  endpoints sit outside the authored source height range within climb tolerance.

- Added the complete pure-Go Recast stage pipeline, monotone/watershed/layer
  partitioning, detail meshes, heightfield layers and checked tile orchestration.
- Added generic transformed source geometry, profiles, portable versioned
  artifacts, a pure-Go baking command, checked runtime queries/corridor repair,
  immutable snapshots and retained-source dynamic rebuilds/checkpoints.
- Added stable traversal-link identities and attachment diagnostics, JSON/SVG
  debug captures and the headless source-to-restart example.
- Hardened malformed tile/layer loading, counts and buffer boundaries, FastLZ,
  crowd request handles, tile-cache retry/boundary behavior, polygon adjacency,
  raycast work limits and memory accounting. Invalid inputs now fail explicitly;
  callers relying on unchecked translated APIs must handle these failures.
- Added regressions, fuzz targets, a pinned optional C++ comparison executable,
  pure-Go dependency auditing and separate race/oracle CI lanes.
- Bounded detail sampling work, supported zero-distance base triangulation,
  rejected invalid tile-grid settings before allocation, and aligned checkpoint
  encoding limits with decoding. Streaming restoration preserves saved revisions.

### Known limitations

- Native linux/arm64 is not supported. Go fuses floating-point multiply-adds
  on arm64, so geometry rounds differently than on amd64, and the test suite
  fails there: off-mesh link endpoints can stay unattached and some region and
  path results differ. Build for amd64. Qualification scope is described in
  `docs/QUALIFICATION.md`.
