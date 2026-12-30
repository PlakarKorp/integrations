package transfer

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
)

const (
	// sparseBlock is the size of a VHD block: a thin disk takes the room of
	// a whole one as soon as part of it is written.
	sparseBlock = 2 << 20
	// sectorSize is what offsets and lengths of chunks must be a multiple of.
	sectorSize = 512
)

// zeroedSRs are the types of SR where a new disk is known to read as zeros,
// and that are thin provisioned. On others a hole may show what an earlier
// disk, of any VM, left there.
var zeroedSRs = map[string]bool{"ext": true, "nfs": true, "smb": true}

// sparseReader encodes a disk for import_raw_vdi with chunked=true, without
// its blocks of zeros: chunks of offset uint64 and length uint32, little
// endian, then the data, until a header of zeros. That last header comes only
// once the disk was read to its end, and XAPI fails the upload without it.
type sparseReader struct {
	disk    io.Reader
	offset  uint64
	block   []byte
	zeros   []byte
	pending []byte // encoded, not read yet
	chunk   []byte // holds pending
	err     error
}

func newSparseReader(disk io.Reader) *sparseReader {
	return &sparseReader{disk: disk, block: make([]byte, sparseBlock), zeros: make([]byte, sparseBlock)}
}

func (r *sparseReader) Read(p []byte) (int, error) {
	for len(r.pending) == 0 {
		if r.err != nil {
			return 0, r.err
		}
		r.next()
	}
	n := copy(p, r.pending)
	r.pending = r.pending[n:]
	return n, nil
}

// next encodes the next block of the disk, or its end.
func (r *sparseReader) next() {
	n, err := io.ReadFull(r.disk, r.block)
	switch {
	case errors.Is(err, io.EOF):
		r.err = io.EOF
		r.encode(0, nil)
		return
	case err != nil && n == 0:
		// A read that got nothing is an error, even io.ErrUnexpectedEOF: only
		// after some data does that mean a short last block.
		r.err = err
		return
	case err != nil && !errors.Is(err, io.ErrUnexpectedEOF):
		r.err = err
		return
	}
	if block := r.block[:n]; !bytes.Equal(block, r.zeros[:n]) {
		r.encode(r.offset, block)
	}
	r.offset += uint64(n)
}

func (r *sparseReader) encode(offset uint64, data []byte) {
	r.chunk = binary.LittleEndian.AppendUint64(r.chunk[:0], offset)
	r.chunk = binary.LittleEndian.AppendUint32(r.chunk, uint32(len(data)))
	r.chunk = append(r.chunk, data...)
	r.pending = r.chunk
}
