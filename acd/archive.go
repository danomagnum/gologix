// Package acd reads Rockwell Studio 5000 / RSLogix 5000 project files (.ACD).
//
// An ACD file is an archive. Its members include version text files, gzip
// compressed XML, and proprietary binary databases (Comps.Dat, SbRegion.Dat,
// Comments.Dat, Nameless.Dat). This package unpacks the archive, decodes those
// databases, and builds a project.Project holding the controller's tags, data
// types, programs, routines (ladder rungs and structured text), tasks,
// add-on instructions and modules.
//
// The binary layouts were reverse engineered by the acd-tools Python project
// (https://github.com/hutcheb/acd, Apache License 2.0); this is a Go port of
// its reading side. Like that project it is read-only and best effort: fields
// it cannot decode are left empty and reported in Project.Warnings rather than
// failing the whole load.
package acd

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf16"
)

// ArchiveFile is one member of an ACD archive.
type ArchiveFile struct {
	Name   string
	Offset uint32
	Length uint32
}

// Archive is an opened ACD file's member directory along with its raw bytes.
type Archive struct {
	data  []byte
	Files []ArchiveFile
}

const archiveDirEntrySize = 528

// ErrNotACD is returned when a file does not look like an ACD archive.
var ErrNotACD = errors.New("file isn't a Rockwell ACD file")

// OpenArchive reads an ACD file from disk.
func OpenArchive(path string) (*Archive, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseArchive(data)
}

// ParseArchive parses an ACD archive held in memory.
//
// Layout: the members are stored back to back; the last 8 bytes of the file
// are the member count and an unknown word; just before them is a directory
// of fixed 528 byte entries, each a null terminated UTF-16LE file name padded
// to 520 bytes followed by the member's length and offset.
func ParseArchive(data []byte) (*Archive, error) {
	if len(data) < 10 || data[0] != 0x0d || data[1] != 0x0a {
		return nil, ErrNotACD
	}
	count := binary.LittleEndian.Uint32(data[len(data)-8:])
	dirStart := int64(len(data)) - 8 - int64(count)*archiveDirEntrySize
	if count == 0 || dirStart < 0 {
		return nil, fmt.Errorf("%w: bad directory (count %d)", ErrNotACD, count)
	}
	a := &Archive{data: data}
	for i := int64(0); i < int64(count); i++ {
		ent := data[dirStart+i*archiveDirEntrySize : dirStart+(i+1)*archiveDirEntrySize]
		name := decodeUTF16Z(ent[:520])
		length := binary.LittleEndian.Uint32(ent[520:])
		offset := binary.LittleEndian.Uint32(ent[524:])
		if uint64(offset)+uint64(length) > uint64(len(data)) {
			return nil, fmt.Errorf("%w: member %q runs past end of file", ErrNotACD, name)
		}
		a.Files = append(a.Files, ArchiveFile{Name: name, Offset: offset, Length: length})
	}
	return a, nil
}

// Raw returns the stored bytes of a member, without decompression.
func (a *Archive) Raw(name string) ([]byte, bool) {
	for _, f := range a.Files {
		if equalFold(f.Name, name) {
			return a.data[f.Offset : f.Offset+f.Length], true
		}
	}
	return nil, false
}

// File returns a member's contents, gunzipping it if it is gzip compressed.
func (a *Archive) File(name string) ([]byte, error) {
	raw, ok := a.Raw(name)
	if !ok {
		return nil, fmt.Errorf("archive has no member %q", name)
	}
	if len(raw) >= 2 && raw[0] == 0x1f && raw[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("gunzip %s: %w", name, err)
		}
		defer zr.Close()
		return io.ReadAll(zr)
	}
	return raw, nil
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

// decodeUTF16Z decodes UTF-16LE up to the first null code unit.
func decodeUTF16Z(b []byte) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u := binary.LittleEndian.Uint16(b[i:])
		if u == 0 {
			break
		}
		units = append(units, u)
	}
	return string(utf16.Decode(units))
}

// decodeUTF16 decodes UTF-16LE and strips trailing nulls.
func decodeUTF16(b []byte) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, binary.LittleEndian.Uint16(b[i:]))
	}
	for len(units) > 0 && units[len(units)-1] == 0 {
		units = units[:len(units)-1]
	}
	return string(utf16.Decode(units))
}

// utf16ZLen returns the byte length of a null terminated UTF-16LE string at
// the start of b, not counting the terminator, and whether one was found.
func utf16ZLen(b []byte) (int, bool) {
	for i := 0; i+1 < len(b); i += 2 {
		if b[i] == 0 && b[i+1] == 0 {
			return i, true
		}
	}
	return len(b) &^ 1, false
}

// cString returns the bytes of b up to the first zero byte.
func cString(b []byte) string {
	if i := bytes.IndexByte(b, 0); i >= 0 {
		return string(b[:i])
	}
	return string(b)
}
