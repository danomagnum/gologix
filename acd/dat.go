package acd

import (
	"encoding/binary"
	"fmt"
)

// Record identifiers used in .Dat database files.
const (
	recFAFA uint16 = 0xFAFA
	recFDFD uint16 = 0xFDFD
	recFEFE uint16 = 0xFEFE
	recFBBF uint16 = 0xFBBF
)

// datRecord is one record of a .Dat database file.
type datRecord struct {
	ID uint16
	// Len is the record's stored length, including its 6 byte prefix.
	Len uint32
	// Buf is the record body: everything after the 6 byte prefix, except for
	// FEFE records where it is the inner buffer after a 16 byte sub header.
	Buf []byte
}

// parseDat splits a .Dat file into its records.
//
// Header: format u32, blank u32, file length u32, offset of the first record
// u32, blank u32, record count u32, then padding to the first record. Each
// record is a u16 identifier, a u32 length that counts the 6 bytes of this
// prefix, and the body.
func parseDat(data []byte) ([]datRecord, error) {
	if len(data) < 24 {
		return nil, fmt.Errorf("dat file too short (%d bytes)", len(data))
	}
	fileLen := binary.LittleEndian.Uint32(data[8:])
	first := binary.LittleEndian.Uint32(data[12:])
	if first < 24 || int(first) > len(data) {
		return nil, fmt.Errorf("dat first record offset %d out of range", first)
	}
	end := len(data)
	if int64(fileLen)+1 < int64(end) {
		end = int(fileLen) + 1
	}
	var recs []datRecord
	pos := int(first)
	for pos+6 <= end {
		id := binary.LittleEndian.Uint16(data[pos:])
		n := binary.LittleEndian.Uint32(data[pos+2:])
		switch id {
		case recFAFA, recFDFD, recFEFE, recFBBF:
		default:
			// Anything else is trailing padding or a layout we don't know;
			// keep what was read so far.
			return recs, nil
		}
		if n < 6 || pos+int(n) > len(data) {
			return recs, fmt.Errorf("dat record at %d has bad length %d", pos, n)
		}
		body := data[pos+6 : pos+int(n)]
		if id == recFEFE {
			if len(body) >= 16 {
				inner := binary.LittleEndian.Uint32(body)
				if 16+int(inner) <= len(body) {
					body = body[16 : 16+inner]
				} else {
					body = body[16:]
				}
			}
		}
		recs = append(recs, datRecord{ID: id, Len: n, Buf: body})
		pos += int(n)
	}
	return recs, nil
}

// little endian helpers that tolerate short buffers by returning 0.

func u16(b []byte, off int) uint16 {
	if off < 0 || off+2 > len(b) {
		return 0
	}
	return binary.LittleEndian.Uint16(b[off:])
}

func u32(b []byte, off int) uint32 {
	if off < 0 || off+4 > len(b) {
		return 0
	}
	return binary.LittleEndian.Uint32(b[off:])
}

func u64(b []byte, off int) uint64 {
	if off < 0 || off+8 > len(b) {
		return 0
	}
	return binary.LittleEndian.Uint64(b[off:])
}

func byteAt(b []byte, off int) byte {
	if off < 0 || off >= len(b) {
		return 0
	}
	return b[off]
}

func has(b []byte, off, n int) bool { return off >= 0 && off+n <= len(b) }
