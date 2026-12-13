# navmesh-go

We created navmesh-go for [Golem Engine](https://golemengine.dev/) so multiplayer game servers can find paths through changing 3D worlds.

Build a navigation mesh from 3D geometry, find paths across walkable surfaces,
and rebuild just the affected tiles when your world changes. Both the builder
and the runtime are pure Go, with no game engine, cgo, or third-party modules required.

[Try the demo](#try-the-bridge-demo) · [Install](#install) · [Go reference](https://pkg.go.dev/github.com/demiurgos-hub/navmesh-go) · [Integration guide](docs/GUIDE.md) · [Release notes](CHANGELOG.md)

![A route crosses a bridge. Removing the bridge leaves the ground underneath walkable.](docs/bridge.svg)

## Try the bridge demo

With Go 1.20 or newer on amd64, run this from any directory. The
[example](examples/headless/main.go) builds its own scene.

```sh
go run github.com/demiurgos-hub/navmesh-go/examples/headless@v0.1.0
```

The demo finds a route across a bridge and moves an agent to the middle.
It then removes the bridge and checks that the ground below is still walkable.
The last step saves and restores the updated world.

Look for these fields in the JSON output.

```json
{
  "CommittedRevision": 2,
  "RestoredRevision": 2,
  "RemovedBridge": true,
  "RetainedGround": true
}
```

## Install

Run this in your Go module.

```sh
go get github.com/demiurgos-hub/navmesh-go@v0.1.0
```

The root package is named `navmesh`. Start with the
[integration guide](docs/GUIDE.md#library-lifecycle) to build your first scene.

| Task | Where to start |
| --- | --- |
| Define geometry and agent size | [`geom`](geom) |
| Turn triangles into walkable surfaces | [`bake`](bake) |
| Save a mesh and load it on a server | [`artifact`](artifact) and the [file format](docs/FORMAT.md) |
| Find a nearby surface, plan a route, or move along it | [`navmesh`](https://pkg.go.dev/github.com/demiurgos-hub/navmesh-go#Query) |
| Rebuild changed tiles while queries continue | [`dynamic`](dynamic) and the [snapshot guide](docs/OWNERSHIP.md) |

## Limits in v0.1.0

- **Target amd64.** Native Linux/arm64 is unsupported because floating-point
  differences can affect links and paths.
- Plan for a separate mesh when agents need different clearance. Your
  application handles steering, physics, and actions such as jumping.
- The API is early. Test path quality, memory use, and update times on your
  own maps. The [validation results](docs/QUALIFICATION.md) cover specific workloads.

## Credits and licenses

navmesh-go builds on [Recast Navigation and Detour](THIRD_PARTY_NOTICES.md#recast-navigation-and-detour)
and the Go ports by [o0olele](THIRD_PARTY_NOTICES.md#initial-source-import)
and [actfuns](THIRD_PARTY_NOTICES.md#recast-go-translation).
See the [MIT license](LICENSE), [Recast license](recast/LICENSE), and
[third-party notices](THIRD_PARTY_NOTICES.md).
