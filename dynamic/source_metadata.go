package dynamic

import (
	"math"

	"github.com/demiurgos-hub/navmesh-go/geom"
)

// changedSourceBounds returns the world-space boxes whose columns one source
// update invalidates. Objects compare resolved vertex/area/order identity, so
// revision-only instance updates and unused asset edits dirty nothing; every
// listed volume or link changed its authored content, revision included.
func changedSourceBounds(summary geom.UpdateSummary, origin geom.Vec3, region geom.Bounds, agentHeight float64) []geom.Bounds {
	var boxes []geom.Bounds
	for _, object := range summary.Objects {
		if object.Before != nil && object.After != nil && object.Before.Signature == object.After.Signature {
			continue
		}
		if object.Before != nil {
			boxes = append(boxes, sourceWorldBounds(object.Before.Bounds, origin))
		}
		if object.After != nil {
			boxes = append(boxes, sourceWorldBounds(object.After.Bounds, origin))
		}
	}
	for _, change := range summary.Volumes {
		for _, volume := range []*geom.Volume{change.Before, change.After} {
			if volume == nil {
				continue
			}
			bounds := volume.Bounds
			if volume.Exclude {
				bounds.Min.Y -= agentHeight
			}
			boxes = append(boxes, bounds)
		}
	}
	for _, change := range summary.Links {
		for _, link := range []*geom.Link{change.Before, change.After} {
			if link != nil {
				boxes = append(boxes, sourceLinkBounds(*link, region))
			}
		}
	}
	return boxes
}

func sourceLinkBounds(link geom.Link, region geom.Bounds) geom.Bounds {
	// Link ownership and endpoint influence are column-based. Detour can
	// attach an endpoint outside the source Y range within climb tolerance;
	// every metadata change must therefore cover the region's full height.
	lower := func(value float64) float64 {
		if value < 0 && link.Radius > math.MaxFloat64+value {
			return -math.MaxFloat64
		}
		return value - link.Radius
	}
	upper := func(value float64) float64 {
		if value > 0 && link.Radius > math.MaxFloat64-value {
			return math.MaxFloat64
		}
		return value + link.Radius
	}
	return geom.Bounds{
		Min: geom.Vec3{X: lower(math.Min(link.Start.X, link.End.X)), Y: region.Min.Y, Z: lower(math.Min(link.Start.Z, link.End.Z))},
		Max: geom.Vec3{X: upper(math.Max(link.Start.X, link.End.X)), Y: region.Max.Y, Z: upper(math.Max(link.Start.Z, link.End.Z))},
	}
}

func sourceWorldBounds(b geom.Bounds, origin geom.Vec3) geom.Bounds {
	if origin == (geom.Vec3{}) {
		return b
	}
	// Outward rounding retains coverage when translating region-local bounds
	// back into world coordinates for source-border tile intersection tests.
	b.Min = geom.Vec3{X: math.Nextafter(b.Min.X+origin.X, math.Inf(-1)), Y: math.Nextafter(b.Min.Y+origin.Y, math.Inf(-1)), Z: math.Nextafter(b.Min.Z+origin.Z, math.Inf(-1))}
	b.Max = geom.Vec3{X: math.Nextafter(b.Max.X+origin.X, math.Inf(1)), Y: math.Nextafter(b.Max.Y+origin.Y, math.Inf(1)), Z: math.Nextafter(b.Max.Z+origin.Z, math.Inf(1))}
	return b
}
