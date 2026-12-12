package geom

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"math/bits"
	"sort"
)

// A fingerprint is the sum modulo 2^256 of the SHA-256 of a format tag and of
// one record per element, printed as 64 lowercase hex digits. Element IDs are
// unique, so the sum identifies the same content as a hash over the sorted
// elements, while a change only subtracts and adds the records it touches. The
// sum is not collision resistant against deliberately crafted elements; it
// identifies caches and checkpoints, not untrusted input.
//
// Source records (tag "navmesh-go source fingerprint v2\x00"):
//
//	asset    0x01, uint64 ID length, ID, asset digest
//	instance 0x02, uint64 ID length, ID, uint64 asset ID length, asset ID,
//	         uint64 revision, sixteen binary64 transform values, disabled byte
//	volume   0x03, canonical JSON
//	link     0x04, canonical JSON with sorted profiles
//
// An asset digest is SHA-256 over the uint64 vertex count, three binary64
// coordinates per vertex, the uint64 triangle count, then three uint32 indices
// and the area per triangle. Integers and floats are little-endian.
//
// Resolved records (tag "navmesh-go resolved fingerprint v3\x00"):
//
//	object 0x01, uint64 ID length, ID, uint64 triangle count, object digest
//	volume 0x02, canonical JSON of the enabled region-local volume
//	link   0x03, canonical JSON of the enabled region-local link
//
// Only objects with valid triangles have a record. An object digest is SHA-256
// over 81-byte triangle records: nine binary64 vertex coordinates, area, then
// the uint64 source triangle index.
const (
	sourceFingerprintTag   = "navmesh-go source fingerprint v2\x00"
	resolvedFingerprintTag = "navmesh-go resolved fingerprint v3\x00"
)

const (
	sourceAssetRecord    = 1
	sourceInstanceRecord = 2
	sourceVolumeRecord   = 3
	sourceLinkRecord     = 4

	resolvedObjectRecord = 1
	resolvedVolumeRecord = 2
	resolvedLinkRecord   = 3
)

// digestSum is a 256-bit accumulator in little-endian limbs.
type digestSum [4]uint64

func newDigestSum(tag string) digestSum {
	var s digestSum
	s.add(sha256.Sum256([]byte(tag)))
	return s
}

func (s *digestSum) add(h [32]byte) {
	var carry uint64
	for i := range s {
		s[i], carry = bits.Add64(s[i], binary.LittleEndian.Uint64(h[8*i:]), carry)
	}
}

func (s *digestSum) sub(h [32]byte) {
	var borrow uint64
	for i := range s {
		s[i], borrow = bits.Sub64(s[i], binary.LittleEndian.Uint64(h[8*i:]), borrow)
	}
}

func (s digestSum) String() string {
	var b [32]byte
	for i := range s {
		binary.BigEndian.PutUint64(b[8*i:], s[3-i])
	}
	return hex.EncodeToString(b[:])
}

func parseDigestSum(value string) (digestSum, error) {
	var s digestSum
	b, err := hex.DecodeString(value)
	if err != nil || len(b) != 32 || hex.EncodeToString(b) != value {
		return s, errors.New("geom: fingerprint must be 64 lowercase hex digits")
	}
	for i := range s {
		s[3-i] = binary.BigEndian.Uint64(b[8*i:])
	}
	return s, nil
}

// assetDigest hashes an asset's geometry in bounded memory.
func assetDigest(a *Asset) [32]byte {
	h := sha256.New()
	buf := make([]byte, 0, 1<<15)
	flush := func(need int) {
		if len(buf)+need > cap(buf) {
			h.Write(buf)
			buf = buf[:0]
		}
	}
	if field := a.Heightfield; field != nil {
		// A mesh cannot have this many vertices. Keep the two encodings disjoint.
		buf = binary.LittleEndian.AppendUint64(buf, math.MaxUint64)
		buf = binary.LittleEndian.AppendUint32(buf, field.Resolution)
		buf = append(buf, field.Area, byte(field.Diagonal))
		for _, v := range field.Size {
			buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(v))
		}
		for _, v := range field.Samples {
			flush(4)
			buf = binary.LittleEndian.AppendUint32(buf, math.Float32bits(v))
		}
		h.Write(buf)
		h.Write(field.Surface)
		var digest [32]byte
		h.Sum(digest[:0])
		return digest
	}
	buf = binary.LittleEndian.AppendUint64(buf, uint64(len(a.Vertices)))
	for _, v := range a.Vertices {
		flush(24)
		buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(v.X))
		buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(v.Y))
		buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(v.Z))
	}
	flush(8)
	buf = binary.LittleEndian.AppendUint64(buf, uint64(len(a.Triangles)))
	for _, tr := range a.Triangles {
		flush(13)
		buf = binary.LittleEndian.AppendUint32(buf, tr.Indices[0])
		buf = binary.LittleEndian.AppendUint32(buf, tr.Indices[1])
		buf = binary.LittleEndian.AppendUint32(buf, tr.Indices[2])
		buf = append(buf, tr.Area)
	}
	h.Write(buf)
	var digest [32]byte
	h.Sum(digest[:0])
	return digest
}

func appendString(buf []byte, value string) []byte {
	buf = binary.LittleEndian.AppendUint64(buf, uint64(len(value)))
	return append(buf, value...)
}

func assetRecord(id string, digest [32]byte) [32]byte {
	buf := make([]byte, 0, 41+len(id))
	buf = appendString(append(buf, sourceAssetRecord), id)
	return sha256.Sum256(append(buf, digest[:]...))
}

func instanceRecord(o *Instance) [32]byte {
	buf := make([]byte, 0, 154+len(o.ID)+len(o.AssetID))
	buf = appendString(append(buf, sourceInstanceRecord), o.ID)
	buf = appendString(buf, o.AssetID)
	buf = binary.LittleEndian.AppendUint64(buf, o.Revision)
	for _, v := range o.Transform {
		buf = binary.LittleEndian.AppendUint64(buf, math.Float64bits(v))
	}
	if o.Disabled {
		buf = append(buf, 1)
	} else {
		buf = append(buf, 0)
	}
	return sha256.Sum256(buf)
}

func objectRecord(id string, count int, signature [32]byte) [32]byte {
	buf := make([]byte, 0, 49+len(id))
	buf = appendString(append(buf, resolvedObjectRecord), id)
	buf = binary.LittleEndian.AppendUint64(buf, uint64(count))
	return sha256.Sum256(append(buf, signature[:]...))
}

// volumeRecord and linkRecord hash canonical JSON, which rejects nonfinite
// values. Empty and absent arrays are the same content.
func volumeRecord(kind byte, v Volume) ([32]byte, error) {
	if len(v.Points) == 0 {
		v.Points = nil
	}
	return jsonRecord(kind, &v)
}

func linkRecord(kind byte, l Link) ([32]byte, error) {
	if len(l.Profiles) == 0 {
		l.Profiles = nil
	} else if !sort.StringsAreSorted(l.Profiles) {
		l.Profiles = append([]string(nil), l.Profiles...)
		sort.Strings(l.Profiles)
	}
	return jsonRecord(kind, &l)
}

func jsonRecord(kind byte, value any) ([32]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return [32]byte{}, err
	}
	h := sha256.New()
	h.Write([]byte{kind})
	h.Write(data)
	var record [32]byte
	h.Sum(record[:0])
	return record, nil
}

func fingerprintScene(s Scene) (string, error) {
	sum := newDigestSum(sourceFingerprintTag)
	for i := range s.Assets {
		sum.add(assetRecord(s.Assets[i].ID, assetDigest(&s.Assets[i])))
	}
	for i := range s.Instances {
		sum.add(instanceRecord(&s.Instances[i]))
	}
	for _, v := range s.Volumes {
		record, err := volumeRecord(sourceVolumeRecord, v)
		if err != nil {
			return "", err
		}
		sum.add(record)
	}
	for _, l := range s.Links {
		record, err := linkRecord(sourceLinkRecord, l)
		if err != nil {
			return "", err
		}
		sum.add(record)
	}
	return sum.String(), nil
}
