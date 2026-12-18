package export

// A minimal OSM PBF writer: nodes only, written as DenseNodes in
// zlib-compressed blocks. Format: https://wiki.openstreetmap.org/wiki/PBF_Format

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"io"
	"math"

	"google.golang.org/protobuf/encoding/protowire"
)

const blockSize = 8000 // entities per block, as libosmium writes

// Tag is one key/value pair.
type Tag struct{ Key, Value string }

// Node is a node to write.
type Node struct {
	ID       int64
	Version  int32
	Lon, Lat float64
	Tags     []Tag
}

// PBFWriter writes nodes to an OSM PBF stream.
type PBFWriter struct {
	w       *bufio.Writer
	pending []Node
}

// NewPBFWriter writes the header block and returns a writer.
func NewPBFWriter(w io.Writer, program string, replicationTimestamp int64) (*PBFWriter, error) {
	pw := &PBFWriter{w: bufio.NewWriterSize(w, 1<<20)}
	var hb []byte
	hb = protowire.AppendTag(hb, 4, protowire.BytesType)
	hb = protowire.AppendString(hb, "OsmSchema-V0.6")
	hb = protowire.AppendTag(hb, 4, protowire.BytesType)
	hb = protowire.AppendString(hb, "DenseNodes")
	hb = protowire.AppendTag(hb, 16, protowire.BytesType)
	hb = protowire.AppendString(hb, program)
	if replicationTimestamp > 0 {
		hb = protowire.AppendTag(hb, 32, protowire.VarintType)
		hb = protowire.AppendVarint(hb, uint64(replicationTimestamp))
	}
	return pw, pw.writeBlob("OSMHeader", hb)
}

// Add queues a node; full blocks are written out.
func (pw *PBFWriter) Add(n Node) error {
	pw.pending = append(pw.pending, n)
	if len(pw.pending) >= blockSize {
		return pw.flushBlock()
	}
	return nil
}

// Close writes the last block and flushes. It does not close the underlying writer.
func (pw *PBFWriter) Close() error {
	if err := pw.flushBlock(); err != nil {
		return err
	}
	return pw.w.Flush()
}

func appendPackedSint(b []byte, field protowire.Number, vals []int64) []byte {
	var p []byte
	for _, v := range vals {
		p = protowire.AppendVarint(p, protowire.EncodeZigZag(v))
	}
	b = protowire.AppendTag(b, field, protowire.BytesType)
	return protowire.AppendBytes(b, p)
}

func appendPackedUint(b []byte, field protowire.Number, vals []uint64) []byte {
	var p []byte
	for _, v := range vals {
		p = protowire.AppendVarint(p, v)
	}
	b = protowire.AppendTag(b, field, protowire.BytesType)
	return protowire.AppendBytes(b, p)
}

func deltas(vals []int64) []int64 {
	out := make([]int64, len(vals))
	var prev int64
	for i, v := range vals {
		out[i] = v - prev
		prev = v
	}
	return out
}

func (pw *PBFWriter) flushBlock() error {
	if len(pw.pending) == 0 {
		return nil
	}
	nodes := pw.pending
	pw.pending = nil

	strs := []string{""} // index 0 is reserved
	index := map[string]uint64{"": 0}
	sid := func(s string) uint64 {
		if i, ok := index[s]; ok {
			return i
		}
		i := uint64(len(strs))
		strs = append(strs, s)
		index[s] = i
		return i
	}
	ids := make([]int64, len(nodes))
	lats := make([]int64, len(nodes))
	lons := make([]int64, len(nodes))
	versions := make([]uint64, len(nodes))
	zeros := make([]int64, len(nodes))
	var kv []uint64
	for i, n := range nodes {
		ids[i] = n.ID
		// granularity 100 nanodegrees = 1e-7 degrees, as OSM stores coordinates
		lats[i] = int64(math.Round(n.Lat * 1e7))
		lons[i] = int64(math.Round(n.Lon * 1e7))
		versions[i] = uint64(n.Version)
		for _, t := range n.Tags {
			kv = append(kv, sid(t.Key), sid(t.Value))
		}
		kv = append(kv, 0)
	}

	var info []byte
	info = appendPackedUint(info, 1, versions) // version
	info = appendPackedSint(info, 2, zeros)    // timestamp (delta)
	info = appendPackedSint(info, 3, zeros)    // changeset (delta)
	info = appendPackedSint(info, 4, zeros)    // uid (delta)
	info = appendPackedSint(info, 5, zeros)    // user_sid (delta)

	var dense []byte
	dense = appendPackedSint(dense, 1, deltas(ids))
	dense = protowire.AppendTag(dense, 5, protowire.BytesType)
	dense = protowire.AppendBytes(dense, info)
	dense = appendPackedSint(dense, 8, deltas(lats))
	dense = appendPackedSint(dense, 9, deltas(lons))
	dense = appendPackedUint(dense, 10, kv)

	var group []byte
	group = protowire.AppendTag(group, 2, protowire.BytesType)
	group = protowire.AppendBytes(group, dense)

	var st []byte
	for _, s := range strs {
		st = protowire.AppendTag(st, 1, protowire.BytesType)
		st = protowire.AppendString(st, s)
	}
	var block []byte
	block = protowire.AppendTag(block, 1, protowire.BytesType)
	block = protowire.AppendBytes(block, st)
	block = protowire.AppendTag(block, 2, protowire.BytesType)
	block = protowire.AppendBytes(block, group)
	return pw.writeBlob("OSMData", block)
}

func (pw *PBFWriter) writeBlob(kind string, raw []byte) error {
	var z bytes.Buffer
	zw := zlib.NewWriter(&z)
	if _, err := zw.Write(raw); err != nil {
		return err
	}
	if err := zw.Close(); err != nil {
		return err
	}
	var blob []byte
	blob = protowire.AppendTag(blob, 2, protowire.VarintType) // raw_size
	blob = protowire.AppendVarint(blob, uint64(len(raw)))
	blob = protowire.AppendTag(blob, 3, protowire.BytesType) // zlib_data
	blob = protowire.AppendBytes(blob, z.Bytes())

	var hdr []byte
	hdr = protowire.AppendTag(hdr, 1, protowire.BytesType)
	hdr = protowire.AppendString(hdr, kind)
	hdr = protowire.AppendTag(hdr, 3, protowire.VarintType) // datasize
	hdr = protowire.AppendVarint(hdr, uint64(len(blob)))

	var size [4]byte
	binary.BigEndian.PutUint32(size[:], uint32(len(hdr)))
	for _, b := range [][]byte{size[:], hdr, blob} {
		if _, err := pw.w.Write(b); err != nil {
			return err
		}
	}
	return nil
}
