# Ownership and world updates

`geom.Scene` retains independent terrain/assets/instances. Removing a building
removes its contribution, not the underlying terrain. Exclusion volumes remove
standing space; they are extended downward by agent height before clearance
erosion. Radius erosion applies afterward. Nonwalkable triangles remain solid
raster input. Area painting cannot restore an excluded span.

Use a separate dataset for each physical clearance/slope/climb profile unless
the caller explicitly accepts another profile's conservative restrictions.
Avoidance radius and traversal costs do not change baked clearance.

`bake.PrepareSource` validates and copies authored geometry into an opaque
immutable handle bound to the exact origin bits and strictness policy. It retains
canonical assets and placements instead of a triangle copy for every placement.
One validation/hash pass preserves exact resolved fingerprints and diagnostics.
The first nonempty build constructs a placement index, and each asset's local
index is built the first time a tile reaches that asset; repeated `BuildTiles`
calls expand only selected tile geometry. Concurrent builds can share the handle. Configuration, precision, resource
limits and output validation still run for each build. Result diagnostics and
link metadata, including nested profile lists, are independent copies; later
mutation of either the original scene or returned output cannot change the handle.

`PreparedSource.Update` derives the source after a change without preparing the
scene again. Successive sources share every unchanged asset with its local
index and every unchanged placement with its resolved summary (triangle count,
bounds, digest), so only the changed elements are copied, validated, transformed
and hashed. Replacing an asset re-resolves the placements that use it. The
fingerprints are sums of per-element hashes, so they are updated from the
changed elements too. The result equals preparing the changed scene from
scratch: same fingerprints, diagnostics, rasterization order and tile bytes.

The placement index is derived as well, once a build has constructed one. A
derived index shares its predecessor's tree and lists beside it the placements
that entered the scene since and those that left it. Only a source whose
predecessor was never built from, or whose list would pass about a thousand
entries, constructs a tree of every placement again on its next build. An index
selects candidate placements in ID order and every triangle is still tested
exactly, so neither the shape of the tree nor the list can change a tile. A
tree keeps the placements removed since it was built alive until the next one
replaces it.

`bake.PrepareAdoptedSource` prepares the source of an already baked bundle from
that bundle's resolved fingerprint. It validates assets, references and
transforms and hashes the assets, but transforms no triangle: a placement is
resolved only when a change removes or replaces it, or when `TriangleCount`,
`TriangleAt`, `Objects` or a non-strict build's source diagnostics need the
whole scene. Until then the placement index uses conservative transformed asset
bounds, which cannot change a tile because every triangle is still tested
exactly. The fingerprint is taken on trust; `Verified` resolves everything and
recomputes it.

`dynamic.World` retains one prepared source for its current desired geometry;
an in-flight worker can retain an earlier coherent capture until it finishes.
`Apply` derives the next source from the changed elements, then publishes the
source and revision together. Failure or supersession leaves the prior capture
intact. The retained source is the canonical assets, their local indexes and
one small record per placement; it is also the authored desired state that
`Desired` and `Checkpoint` copy. Include those allocations and active build
captures in memory measurements. Prepared sources
retain no snapshots, and snapshots retain neither prepared sources nor indexes.

`dynamic.World.Apply` validates and copies desired state. Object revision zero
requests an automatic monotonic revision; an explicit stale revision is rejected.
Repeating the same object is idempotent. The union of old/new influence bounds
selects padded dirty tile columns, including vertical clearance for exclusions.
Repeated changes coalesce by tile identity. Dirty state is bounded by the fixed
region's maximum 65,536 columns. The library schedules no goroutines of its
own: `Apply`, `Prepare` and every query run on the caller.

A build with `bake.Config.Workers` above one is the exception the host asks
for. `BuildTiles` then bakes tiles on that many goroutines, and
`PrepareSourceConcurrent` (which `bake.BuildTiles` and `dynamic.New` use)
resolves placements on them. Every goroutine is joined before the call
returns, each owns its scratch buffers, and all of them only read the prepared
source, whose lazy asset indexes are built once under their own guards. Tiles
are written to their place in key order, so the bundle is byte-identical for
every count, and a failed build reports the first failing tile in key order as
the sequential build does. Only a cancellation can surface from another tile.
A panic in a build goroutine is raised again on the caller. The count is not
part of the settings fingerprint, a checkpoint or any other serialized form;
`dynamic.Restore` therefore bakes on the calling goroutine.

`Apply` validates and resolves only the changed elements and takes the changed
source bounds from their old and new resolved summaries, so its cost follows
the geometry of the changed objects. A change to a large asset, or the first
tile build that reaches a large asset and indexes it, still belongs on a host
coordinator/worker. That work occurs outside the publication lock, and a concurrent desired edit can return
`ErrSuperseded` for recapture/retry. Coordinate actual geometry activation with
acceptance/quarantine; do not remove a physical bridge before the host marks its
navigation unavailable. `World.Pending()` is the constant-time tick readiness
check; the detailed `Status()` deliberately copies dirty diagnostics. `World.Safety()`
captures committed and desired revisions with a change token. It caches immutable
quarantine information per token and checks locations, paths, full segments and
traversal bounds against padded dirty columns across every vertical layer.

The host calls `Prepare` off-thread. It captures source/settings revisions,
rebakes complete dirty columns and derives the next snapshot from the current
one with `Snapshot.RebuildColumns`. `Commit` checks the captured desired/base
revisions and publishes the prepared pointer under a short lock. Failure,
cancellation or supersession preserves the old snapshot and pending desired
state.

`Snapshot.RebuildColumns` accepts complete current metadata and caller-owned
replacement tiles for explicit whole columns. It copies replacement inputs,
removes every old layer in those columns and applies unloaded columns. Its cost
follows the replaced columns and their neighbours, plus one small table entry
per tile; it does not build, validate or relink an unchanged tile. World,
profile and settings must match the base.

The new snapshot shares every unchanged tile with its base as immutable data:
the construction arrays and the runtime tile's vertices, detail mesh, bounding
volume tree and encoded data. Link state is the exception. A tile next to a
replaced one is relinked, so the new snapshot holds private copies of that
tile's polygon array (it carries the first-link indices) and link array, and of
its vertices if it owns off-mesh connections, whose end vertex is snapped onto
the tile it lands in. No snapshot's runtime mesh changes after the snapshot is
returned: `detour.DtNavMesh.Freeze` makes `AddTile`, `RemoveTile`,
`ReplaceTile`, `SetPolyFlags`, `SetPolyArea` and `RestoreTileState` fail, and
`Derive`, which starts the next mesh, accepts only a frozen one. Never write a
runtime tile's arrays directly.

Unchanged tiles keep their slots and salts, so their polygon references mean
the same in both snapshots, although a `Surface` still belongs to one snapshot.
A replaced slot advances its salt: no reference into a replaced tile resolves
in the new snapshot. The reference layout (slot, polygon and salt bits) is
fixed when `NewSnapshot` assembles a mesh, with every bit the slots leave given
to polygon indices. A change the layout cannot address, such as more tiles
than its slots, makes `RebuildColumns` assemble every tile again as
`NewSnapshot` does; the result is the same, only slower for that change.

A rebuilt snapshot has the polygons, links and regions of a snapshot assembled
from scratch from its bundle. The order of links inside one polygon follows
the order of changes, so a search may break an exact tie in cost differently.

Of the merged bundle, `RebuildColumns` checks the portable byte/tile/element
limits, from totals kept per snapshot, and the link metadata of every tile that
owns an off-mesh connection; the update is validated like a bundle of its own.
`Snapshot.Bundle` still returns a fully independent deep copy. Keep the base
lease until rebuilding returns, and never expose construction arrays for mutation.
Direct callers supply trustworthy snapshot and tile revisions when geometry changes;
`dynamic.World` manages these identities for retained-source updates.

Readers acquire `World.Acquire()` leases and release them after their queries,
routes and handles are no longer needed. Each worker owns its own `Query` and
scratch; concurrent/reentrant use of one query is rejected. Filters are values
copied into query state. Queries invoke no gameplay callbacks. Snapshots are
immutable and can be read concurrently. Surface handles include snapshot
identity and cannot be persisted or silently used with another snapshot.

Each snapshot labels its connected regions during assembly, so `NewSnapshot`
and `RebuildColumns` pay for the labelling on the caller's thread and queries
never do. Labelling has two levels. A runtime tile's polygons are grouped into
components by the links inside the tile when the tile is built, and snapshots
share that grouping with the tile. Each snapshot then joins the components
across tile borders and authored links, without reading a polygon of a tile it
did not relink. The per-snapshot labels take four bytes per component, kept for
every retained generation and freed with it.

Query scratch grows lazily within configured limits. Full search pools are not
created by projection or ordinary local following. A host should discard the
job's search query after extracting owned results and create a separate query
for a following agent. Paths, corner/link copies, dependencies and `Move` visited
results never borrow scratch. `MoveWithoutVisited` omits only that owned output;
value and append accessors avoid temporary copies when converting paths.

`Snapshot.Topology()` retains only immutable dependency metadata and a small
private identity value, not its source snapshot or runtime mesh. Exact identity
allows checks against that same snapshot to skip redundant revision comparisons.
Equal world/revision numbers from another snapshot do not establish identity:
compatibility and dependency revisions still have to match. Caching topology or
safety metadata does not retain a managed generation or replace its lease.

Managed retention permits at most three generations including staging. If old
leases fill capacity, preparation returns `ErrBusy`; publication never waits for
readers. Hosts must cancel retired requests and release leases. Directly retaining
`World.Snapshot()` or a copied snapshot pointer bypasses retention accounting;
that convenience is for synchronous callers, not an unbounded worker queue.
Garbage collection provides memory safety, but it cannot enforce host budgets.

Geometry updates have desired state before committed navigation exists. The
host must quarantine affected routes/support while pending. Golem's regional
adapter pauses agents whose support or remaining corridor intersects quarantine;
unaffected agents continue. Failure or cancellation does not clear quarantine.
The runtime checks motor/traversal segments and collision readback too. Backends
without regional safety retain conservative profile-wide pauses. An old leased
snapshot remains queryable for completion/cancellation; it is not permission to
traverse removed world geometry.

Use bounded horizontal and separate up/down projection limits. A valid floor
hint preserves continuity; equally near surfaces farther apart in height than the
profile's `MaxClimb` return ambiguity, and closer ones count as one floor. A
partial path keeps its start-side prefix and has a separate limiting reason.
The endpoint is clamped to reachable space. Movement returns actual detail
height and a surface normal; it is not a swept collision motor. Raycasts test
walkability on the starting floor, not three-dimensional visibility.

`Query.RepairPath` remaps unchanged tile revisions, trims invalid suffixes and
joins small local movement. It requests replanning by returning stale when local
repair cannot establish continuity. The host increments destination generations,
rejects late results, handles braking/turning/stalls, and reconciles navigation
against actual body movement.

Rebasing transfers unchanged support by tile revision and polygon identity, never
by blindly selecting a nearby floor. Keep the old lease alive while creating the
latest view and transferring its location and route; release it only after the
whole transfer succeeds. Hosts must budget transfers fairly and skip intermediate
generations so paused agents cannot hold retired snapshots indefinitely. Use
`World.RetentionStats()` to observe managed leases and generations.

Choose the transfer operation according to the host's steering state.
`Query.RebaseUnchangedPath` requires the entire retained corridor to remain
unchanged and filter-eligible, including its suffix. It preserves the original
corners, endpoint and limiting status without repairing or trimming, so the host
keeps its corner cursor and any outstanding need to repair after lateral motion.
Changed dependencies return `Stale`. `Query.RebasePath` transfers exact support
and then performs corridor repair; a changed suffix can produce a partial route
whose endpoint is not the original destination. Neither operation selects another
support floor. A nil path transfers support only. Strict transfer returns a new
path bound to the target snapshot; it may share private immutable corner/tile
arrays, but does not retain the old snapshot. Public copied results remain owned
by their caller and independent of later queries.

Managed safety retains the union of changed columns since each still-leased old
generation. Unaffected old views can continue local movement outside that union
while Golem's separate rebase budget drains them. Local quarantine can therefore
outlast publication: `Safety.HasQuarantine()` may be true when desired and
committed revisions match. Releasing the last relevant old lease changes the
safety token; it never clears unrelated pending or unloaded columns. Changed
support must release its old view even if its agent is waiting in quarantine.

`Safety.ForRevision` selects a cached immutable scope for a managed generation.
It includes pending/unloaded columns and changes published since that generation,
so latest-view agents need not wait for unrelated old leases. Unknown revisions
return nil; each scope accepts locations and paths only from its own generation.
Scopes have distinct tokens and preserve full segment/bounds protection. The
global capture keeps the conservative union for callers without scoped selection.
These bounded cached scopes contain metadata, never runtime snapshots or leases;
the host must retain the selected lease and recapture after changes or callbacks.
Scoped handle checks require exact captured snapshot identity; matching artifact
metadata alone does not qualify. Repeated publication at one revision can contain
several current/leased identities, all bounded by managed retention. Releasing the
last old lease changes the capture token even when no quarantine columns were
added. Exact identity permits checking captured handles against the scope's full
change history without repeatedly comparing every dependency to the latest mesh.

`Snapshot.LinkStates()` reports attached endpoints and stable link revisions.
Detour attaches links inside the owner tile and immediate neighbors; distant
endpoints may remain unavailable. Hosts must inspect diagnostics and revalidate
availability/eligibility at begin and landing. Gameplay owns traversal actions,
interruption and cancellation. Disabling an optional link does not block an
ordinary doorway connection; that needs an exclusion or geometry edit.
Link metadata changes quarantine their endpoint/radius influence columns across
the entire region height. Endpoints can attach within climb tolerance outside
the authored source Y bounds, so their authored height cannot exclude a column
from invalidation.

The authoritative dynamic implementation always rebuilds from retained source.
The low-level cache is an explicit optimization with narrower geometry/height
semantics. Its safe loaders and failure handling do not establish blocker parity
for every profile. Do not automatically select it for production updates until
clearance, overlaps, height fidelity and capacity are qualified for that world.

For investigation, `debugger.Capture` creates copied geometry/link/route/update
data. `WriteJSON` records it; `WriteSVG` gives top and side views to reveal floor
selection. Bake diagnostics include source identity, stage errors, stage counts
and tile duration. Preserve failed input/configuration fingerprints alongside
host update/request generations when reporting a failure.
