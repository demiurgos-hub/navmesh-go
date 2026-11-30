package geom

import (
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"math"
)

const resolvedTriangleRecord = 81

// appendTriangleRecord appends one triangle's fixed binary record. Fixed
// records keep hashing far cheaper than reflective encoding.
func appendTriangleRecord(records []byte, triangle *ResolvedTriangle) []byte {
	for _, p := range triangle.Vertices {
		records = binary.LittleEndian.AppendUint64(records, math.Float64bits(p.X))
		records = binary.LittleEndian.AppendUint64(records, math.Float64bits(p.Y))
		records = binary.LittleEndian.AppendUint64(records, math.Float64bits(p.Z))
	}
	records = append(records, triangle.Area)
	return binary.LittleEndian.AppendUint64(records, uint64(triangle.SourceTriangle))
}

// resolvedDigest computes the resolved fingerprint from triangles in Resolve's
// order, where each object's triangles are contiguous. Allocation is bounded by
// the object count, not the triangle count.
type resolvedDigest struct {
	sum     digestSum
	object  hash.Hash
	id      string
	count   int
	open    bool
	records []byte
}

func newResolvedDigest() *resolvedDigest {
	return &resolvedDigest{sum: newDigestSum(resolvedFingerprintTag), object: sha256.New(), records: make([]byte, 0, 64*resolvedTriangleRecord)}
}

func (d *resolvedDigest) triangle(triangle *ResolvedTriangle) {
	if !d.open || triangle.ObjectID != d.id {
		d.closeObject()
		d.id, d.count, d.open = triangle.ObjectID, 0, true
	}
	d.count++
	if len(d.records)+resolvedTriangleRecord > cap(d.records) {
		d.flush()
	}
	d.records = appendTriangleRecord(d.records, triangle)
}

func (d *resolvedDigest) flush() {
	d.object.Write(d.records)
	d.records = d.records[:0]
}

func (d *resolvedDigest) closeObject() {
	if !d.open {
		return
	}
	d.flush()
	var signature [32]byte
	d.object.Sum(signature[:0])
	d.object.Reset()
	d.sum.add(objectRecord(d.id, d.count, signature))
	d.open = false
}

func (d *resolvedDigest) finish(volumes []Volume, links []Link) (string, error) {
	d.closeObject()
	if err := addResolvedAnnotations(&d.sum, volumes, links); err != nil {
		return "", err
	}
	return d.sum.String(), nil
}

func addResolvedAnnotations(sum *digestSum, volumes []Volume, links []Link) error {
	for _, v := range volumes {
		record, err := volumeRecord(resolvedVolumeRecord, v)
		if err != nil {
			return err
		}
		sum.add(record)
	}
	for _, l := range links {
		record, err := linkRecord(resolvedLinkRecord, l)
		if err != nil {
			return err
		}
		sum.add(record)
	}
	return nil
}

func fingerprintResolved(r Resolved) (string, error) {
	d := newResolvedDigest()
	for i := range r.Triangles {
		d.triangle(&r.Triangles[i])
	}
	return d.finish(r.Volumes, r.Links)
}
