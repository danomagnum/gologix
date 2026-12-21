package acd

import (
	"bytes"
	"encoding/binary"
	"errors"
	"regexp"
	"strconv"
	"strings"
)

// compsRecord is one object in Comps.Dat. Every named thing in a project (the
// controller, collections, tags, programs, routines, data types, modules) is
// a comps record, linked to its owner through ParentID.
type compsRecord struct {
	ObjectID   uint32
	ParentID   uint32
	Name       string
	Seq        uint16
	RecordType uint16
	Record     []byte // the Rx payload after the comps header
	order      int    // position in Comps.Dat
}

// parseComps decodes a Comps.Dat record. ok is false for records that carry
// no object.
func parseComps(r datRecord) (c compsRecord, ok bool, err error) {
	raw := r.Buf
	if r.ID != recFAFA && r.ID != recFDFD {
		return c, false, nil
	}
	if len(raw) < 0x18 {
		return c, false, nil
	}

	// v20 and older files omit the four reserved bytes at 0x0C, so the
	// object id lands there and the rest of the header moves up by four.
	if u32(raw, 0x0C) != 0 {
		c.ObjectID = u32(raw, 0x0C)
		c.ParentID = u32(raw, 0x10)
		if c.ObjectID == 0xFFFFFFFF {
			return c, false, nil // tombstoned record
		}
		nameEnd := 0x90
		if nameEnd > len(raw) {
			nameEnd = len(raw)
		}
		c.Name = decodeUTF16Z(raw[0x14:nameEnd])
		if r.ID == recFAFA {
			c.Seq = u16(raw, 0x08)
		} else {
			c.Seq = u16(raw, 0x04)
		}
		c.RecordType = u16(raw, 0x0A)
		var start, end int
		if r.ID == recFAFA {
			start = 0x90
			end = int(u32(raw, 0))
			if c.Name == "Region Map" && end+4 <= len(raw) {
				end += 4
			} else if end+4 == len(raw) {
				end += 4
			}
		} else {
			start = 0x97
			end = int(r.Len) - 8
		}
		if end < start || end > len(raw) {
			return c, false, errors.New("invalid legacy comps record length")
		}
		c.Record = raw[start:end]
		return c, true, nil
	}

	c.Seq = u16(raw, 0x08)
	c.RecordType = u16(raw, 0x0A)
	c.ObjectID = u32(raw, 0x10)
	c.ParentID = u32(raw, 0x14)
	if r.ID == recFAFA {
		if len(raw) < 148 {
			return c, false, nil
		}
		c.Name = decodeUTF16Z(raw[0x18:148])
		// The stored length stops four bytes short of the last Rx
		// attribute's value; keep those bytes.
		end := int(u32(raw, 0))
		if end > len(raw) || end < 148 {
			end = len(raw)
		} else if end+4 <= len(raw) {
			end += 4
		}
		c.Record = raw[148:end]
	} else {
		if len(raw) < 155 {
			return c, false, nil
		}
		c.Name = decodeUTF16Z(raw[0x18 : 0x18+124])
		end := len(raw) - 2
		if end < 155 {
			end = 155
		}
		c.Record = raw[155:end]
	}
	return c, true, nil
}

// sbRegion is a logic text region from SbRegion.Dat: one ladder rung, keyed
// by the object id the region map uses.
type sbRegion struct {
	ID   uint32
	Text string
}

// parseSbRegion decodes an SbRegion.Dat record. Only "Rung NT" and
// "REGION NT" regions (neutral text ladder rungs) are returned.
//
// Layout: u32 length, u16 region marker, u32 identifier, 41 byte null padded
// language name, u32 buffer length, UTF-16LE text.
func parseSbRegion(r datRecord) (sbRegion, bool) {
	raw := r.Buf
	if r.ID != recFAFA || len(raw) < 55 {
		return sbRegion{}, false
	}
	lang := cString(raw[10:51])
	if lang != "Rung NT" && lang != "REGION NT" {
		return sbRegion{}, false
	}
	n := int(u32(raw, 51))
	if 55+n > len(raw) {
		n = len(raw) - 55
	}
	return sbRegion{ID: u32(raw, 6), Text: decodeUTF16(raw[55 : 55+n])}, true
}

// comment is a description string from Comments.Dat.
type comment struct {
	Seq        uint16
	RecordType uint16
	// Parent is the owning object's comment key: comment_id*0x10000+cip_type
	// of its Rx record.
	Parent uint32
	// ObjectID's meaning depends on the record: for rung comments it is the
	// one based rung number.
	ObjectID uint32
	// TagRef is the member or bit the comment applies to (".Member", ".3"),
	// empty for the object itself.
	TagRef string
	Text   string
	// RungContent is non zero for rung comments.
	RungContent uint32
	// MemberRef picks out a member or parameter description; zero for the
	// object's own description.
	MemberRef uint32
	// SubRef (bytes 14..18: u16 class, u16 instance) names the object
	// under the parent key that the comment belongs to: a program's tag or
	// routine, or a data type's member. Zero for the keyed object itself.
	SubRef   uint32
	revision bool
}

// parseComment decodes a Comments.Dat record.
//
// Layout: u32 length, then a 10 byte header (u16 seq, u16 type, u16 sub
// length, u32 parent key), then a body whose layout depends on the type.
func parseComment(r datRecord) (comment, bool) {
	raw := r.Buf
	if r.ID != recFAFA || len(raw) < 14 {
		return comment{}, false
	}
	c := comment{
		Seq:        u16(raw, 4),
		RecordType: u16(raw, 6),
		Parent:     u32(raw, 10),
		SubRef:     u32(raw, 14),
	}
	bodyLen := int(u32(raw, 0)) - 0x0A
	if bodyLen < 0 || 14+bodyLen > len(raw) {
		bodyLen = len(raw) - 14
	}
	body := raw[14 : 14+bodyLen]

	switch c.RecordType {
	case 0x01, 0x02:
		if len(body) < 30 {
			return c, false
		}
		c.MemberRef = u32(body, 0)
		c.RungContent = u32(body, 4)
		c.ObjectID = u32(body, 13)
		c.Text = cString(body[30:])
	case 0x06, 0x08:
		// FBD/SFC text box: UTF-16 "MD_<element id>", then 12 bytes, then
		// the text (as in the tag comment records below)
		if len(body) < 18 {
			return c, false
		}
		n, ok := utf16ZLen(body[16:])
		if !ok {
			return c, false
		}
		c.TagRef = decodeUTF16(body[16 : 16+n])
		if pos := 16 + n + 2 + 0x0C; pos <= len(body) {
			c.Text = strings.TrimRight(cString(body[pos:]), "\r\n")
		}
	case 0x03, 0x04, 0x0D, 0x0E:
		if len(body) < 18 {
			return c, false
		}
		c.ObjectID = u32(body, 8)
		n, ok := utf16ZLen(body[18:])
		if !ok {
			return c, false
		}
		c.TagRef = decodeUTF16(body[18 : 18+n])
		pos := 18 + n + 2 + 0x0C
		if pos > len(body) {
			return c, false
		}
		c.Text = cString(body[pos:])
	case 0x17, 0x19:
		if len(body) < 16 {
			return c, false
		}
		c.ObjectID = u32(body, 8)
		n, ok := utf16ZLen(body[16:])
		if !ok {
			return c, false
		}
		pos := 16 + n + 2 + 0x0C
		if pos > len(body) {
			return c, false
		}
		c.Text = cString(body[pos:])
	case 0x0C:
		// UDI metadata, e.g. an AOI's revision note: 16 bytes, a UTF-16
		// type name, null padding, then ASCII text.
		if len(body) < 20 {
			return c, false
		}
		n, ok := utf16ZLen(body[16:])
		if !ok || decodeUTF16(body[16:16+n]) != "UDI_HISTORY" {
			return c, false
		}
		pos := 16 + n + 2
		for pos < len(body) && body[pos] == 0 {
			pos++
		}
		c.Text = cString(body[pos:])
		if c.Text == "" {
			return c, false
		}
		c.revision = true
	default:
		return c, false
	}
	return c, true
}

// namelessRecord is an unnamed object from Nameless.Dat. Structured text
// lines and AOI metadata live here.
type namelessRecord struct {
	ObjectID uint32
	ParentID uint32
	Record   []byte
}

func parseNameless(r datRecord) (namelessRecord, bool) {
	if r.ID != recFAFA || len(r.Buf) < 0x10 {
		return namelessRecord{}, false
	}
	return namelessRecord{
		ObjectID: u32(r.Buf, 0x0C),
		ParentID: u32(r.Buf, 8),
		Record:   r.Buf,
	}, true
}

// rx is a decoded Rx record: the attribute list format comps payloads use.
type rx struct {
	Legacy        bool
	ParentID      uint32 // for legacy records, the data instance id
	UniqueID      uint32
	FormatVersion uint16
	CIPType       uint16
	CommentID     uint16
	// SubRef is the object's own class and instance (u16 each) when it
	// lives inside another object, as a program's tags and routines do:
	// CommentID and CIPType then name the program, and comments for the
	// object sit under the program's key with this SubRef.
	SubRef         uint32
	Main           []byte // 60 byte main record
	Attrs          map[uint32][]byte
	attrOrder      []uint32
	legacyRuntime  uint32
	legacyMetadata []byte
}

// commentKey is the Comments.Dat parent key for this object.
func (r *rx) commentKey() uint32 { return uint32(r.CommentID)*0x10000 + uint32(r.CIPType) }

func (r *rx) attr(id uint32) []byte { return r.Attrs[id] }

// attrU32 returns a 4 byte attribute's value.
func (r *rx) attrU32(id uint32) (uint32, bool) {
	v := r.Attrs[id]
	if len(v) < 4 {
		return 0, false
	}
	return binary.LittleEndian.Uint32(v), true
}

var errRx = errors.New("not an Rx record")

// parseRx decodes an Rx record.
//
// Modern layout: u32 parent, u32 unique id, u16 format, u16 CIP type, u16
// comment id, 60 byte main record, u32 length, u32 attribute count, then
// attributes of u32 id, u32 length and value. The final attribute's length
// counts four bytes more than it holds.
//
// The legacy (v20 and older) layout differs: u32 data instance, u32 unique
// id, u16 CIP type, u16 comment id, ... u32 length at 24, u32 count at 28,
// attributes from 32.
func parseRx(raw []byte) (*rx, error) {
	if l := int(u32(raw, 74)); len(raw) >= 82 && (l == len(raw)-74 || l == len(raw)-78) {
		return parseRxModern(raw)
	}
	if len(raw) >= 32 {
		if l := int(u32(raw, 24)); l == len(raw)-28 || l == len(raw)-24 {
			if r, err := parseRxLegacy(raw); err == nil {
				return r, nil
			}
		}
	}
	return parseRxModern(raw)
}

func parseRxModern(raw []byte) (*rx, error) {
	if len(raw) < 82 {
		return nil, errRx
	}
	r := &rx{
		ParentID:      u32(raw, 0),
		UniqueID:      u32(raw, 4),
		FormatVersion: u16(raw, 8),
		CIPType:       u16(raw, 10),
		CommentID:     u16(raw, 12),
		SubRef:        u32(raw, 14),
		Main:          raw[14:74],
		Attrs:         map[uint32][]byte{},
	}
	count := int(u32(raw, 78))
	pos := 82
	for i := 0; i < count; i++ {
		if pos+8 > len(raw) {
			if i == 0 {
				return nil, errRx
			}
			break
		}
		id := u32(raw, pos)
		n := int(u32(raw, pos+4))
		end := pos + 8 + n
		if i == count-1 && end > len(raw) && end-4 <= len(raw) {
			end -= 4
		}
		if n < 0 || end > len(raw) {
			if i < count-1 {
				return nil, errRx
			}
			break
		}
		r.Attrs[id] = raw[pos+8 : end]
		r.attrOrder = append(r.attrOrder, id)
		pos = end
	}
	return r, nil
}

func parseRxLegacy(raw []byte) (*rx, error) {
	r := &rx{
		Legacy:    true,
		ParentID:  u32(raw, 0),
		UniqueID:  u32(raw, 4),
		CIPType:   u16(raw, 8),
		CommentID: u16(raw, 10),
		Attrs:     map[uint32][]byte{},
	}
	if len(raw) >= 74 {
		r.Main = raw[14:74]
	}
	count := int(u32(raw, 28))
	padded := append(append([]byte{}, raw...), 0, 0, 0, 0)
	pos := 32
	for i := 0; i < count; i++ {
		last := i == count-1
		lim := len(raw)
		if last {
			lim += 4
		}
		if pos+8 > lim {
			return nil, errRx
		}
		id := u32(padded, pos)
		n := int(u32(padded, pos+4))
		end := pos + 8 + n
		if end > len(raw) {
			if last && end == len(raw)+4 {
				end = len(raw)
			} else {
				return nil, errRx
			}
		}
		if pos+8 > end {
			r.Attrs[id] = nil
		} else {
			r.Attrs[id] = raw[pos+8 : end]
		}
		r.attrOrder = append(r.attrOrder, id)
		pos = end
	}
	if pos != len(raw) {
		return nil, errRx
	}
	r.legacyRuntime = u32(raw, 16)
	r.legacyMetadata = r.Attrs[0x01]
	return r, nil
}

// tagMain is the tag view of an Rx main record.
type tagMain struct {
	Dims          [3]uint32
	DataType      uint32 // comps object id of the data type
	Radix         uint16
	ExternalAcc   uint16
	DataTable     uint32
	CIPDataType   uint16
	RuntimeType   uint32 // legacy only
	legacyHasMeta bool
}

func (r *rx) tagMain() tagMain {
	if r.Legacy {
		m := tagMain{RuntimeType: r.legacyRuntime, DataType: r.legacyRuntime, CIPDataType: uint16(r.legacyRuntime)}
		md := r.legacyMetadata
		if len(md) >= 0x220 {
			m.legacyHasMeta = true
			m.RuntimeType = uint32(u16(md, 0x100))
			m.DataType = m.RuntimeType
			m.CIPDataType = uint16(m.RuntimeType)
			m.DataTable = u32(md, 0x102)
			m.Radix = uint16(md[0x20F] >> 4)
			m.Dims = [3]uint32{u32(md, 0x212), u32(md, 0x216), u32(md, 0x21A)}
			m.ExternalAcc = u16(md, 0x21E)
		}
		return m
	}
	b := r.Main
	return tagMain{
		Dims:        [3]uint32{u32(b, 0x0C), u32(b, 0x10), u32(b, 0x14)},
		DataType:    u32(b, 0x1C),
		Radix:       u16(b, 0x20),
		ExternalAcc: u16(b, 0x22),
		DataTable:   u32(b, 0x24),
		CIPDataType: u16(b, 0x34),
	}
}

// legacyLogicalName is the name stored in a legacy record's metadata.
func (r *rx) legacyLogicalName() string {
	md := r.Attrs[0x01]
	if len(md) < 2 {
		return ""
	}
	n := int(u16(md, 0))
	if n > len(md)-2 {
		return ""
	}
	return string(md[2 : 2+n])
}

var (
	reAtRef  = regexp.MustCompile(`@([0-9A-Fa-f]+)@`)
	reAmpRef = regexp.MustCompile(`&([0-9a-fA-F]{8}):`)
)

// resolveRefs replaces @hexid@ and &hexid: object references in logic text
// with the referenced objects' names.
func resolveRefs(s string, name func(uint32) (string, bool)) string {
	if strings.IndexByte(s, '@') >= 0 {
		s = reAtRef.ReplaceAllStringFunc(s, func(m string) string {
			id, err := strconv.ParseUint(m[1:len(m)-1], 16, 32)
			if err != nil {
				return m
			}
			if n, ok := name(uint32(id)); ok {
				return n
			}
			return m
		})
	}
	if strings.IndexByte(s, '&') >= 0 {
		s = reAmpRef.ReplaceAllStringFunc(s, func(m string) string {
			id, err := strconv.ParseUint(m[1:9], 16, 32)
			if err != nil {
				return m
			}
			if n, ok := name(uint32(id)); ok {
				return n + ":"
			}
			return m
		})
	}
	return s
}

// fffeffString decodes a string stored as FF FE FF, a one byte length in
// UTF-16 code units, and UTF-16LE text. It returns the string and the offset
// after it.
func fffeffString(b []byte, off int) (string, int) {
	if off+4 > len(b) || b[off] != 0xFF || b[off+1] != 0xFE || b[off+2] != 0xFF {
		return "", off
	}
	n := int(b[off+3])
	end := off + 4 + n*2
	if end > len(b) {
		end = len(b)
	}
	return decodeUTF16(b[off+4 : end]), off + 4 + n*2
}

// findFFFEFF finds and decodes the first FF FE FF string in b.
func findFFFEFF(b []byte) (string, bool) {
	i := bytes.Index(b, []byte{0xFF, 0xFE, 0xFF})
	if i < 0 || i+4 > len(b) {
		return "", false
	}
	n := int(b[i+3])
	if i+4+n*2 > len(b) {
		return "", false
	}
	return decodeUTF16(b[i+4 : i+4+n*2]), true
}
