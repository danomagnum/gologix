package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/danomagnum/gologix/eip"
)

// ToMap decodes the raw data of the tag using the type description that came with the tag list.
//
// data is the tag's data as the controller sends it: what ConsumeRaw delivers, or what ReadSingle
// returns for a structure.  For an array tag it has to hold all of the elements.
//
// For a UDT the map has one entry per member:
//   - atomic members are the matching go type: BOOL is bool, DINT is int32, REAL is float32...
//   - string members (STRING, or any type with just a LEN and DATA) are string
//   - UDT members are another map[string]any
//   - arrays are slices of those: []int32, []bool, []string, []map[string]any...
//
// Hidden members, such as the ones Logix packs BOOLs into, are left out.
//
// A tag that isn't a single UDT has no member names, so the map has one entry: the value (or slice
// of values) under the tag's name.
func (t KnownTag) ToMap(data []byte) (map[string]any, error) {
	if t.UDT == nil && t.Info.Template_ID() != 0 {
		return nil, fmt.Errorf("tag %s has no type description", t.Name)
	}
	if t.UDT != nil && len(t.Array_Order) == 0 && !t.UDT.isString() {
		m, err := t.UDT.ToMap(data)
		if err != nil {
			return nil, fmt.Errorf("tag %s: %w", t.Name, err)
		}
		return m, nil
	}

	var v any
	var err error
	if len(t.Array_Order) == 0 {
		v, err = decodeOne(t.Info.Type, t.UDT, data)
	} else {
		v, err = decodeArray(t.Info.Type, t.UDT, data, t.elements())
	}
	if err != nil {
		return nil, fmt.Errorf("tag %s: %w", t.Name, err)
	}
	return map[string]any{t.Name: v}, nil
}

// ReadKnown reads a tag from the tag list and decodes it using its type description, for when there is
// no go type for it.  The map is the same as from KnownTag.ToMap.
//
//	err := client.ListAllTags(0)
//	...
//	m, err := client.ReadKnown(client.KnownTags["myudt"]) // the keys are lower case
//	...
//	speed := m["Speed"].(float32)
//
// Structures have to fit in a single reply.
func (client *Client) ReadKnown(tag KnownTag) (map[string]any, error) {
	return client.ReadKnownWithContext(context.Background(), tag)
}

// ReadKnownWithContext is ReadKnown with a caller-supplied context.
func (client *Client) ReadKnownWithContext(ctx context.Context, tag KnownTag) (map[string]any, error) {
	elements := tag.elements()
	if elements < 1 || elements > math.MaxUint16 {
		return nil, fmt.Errorf("can't read %d elements of tag %s", elements, tag.Name)
	}
	v, err := client.ReadSingleWithContext(ctx, tag.Name, eip.CIPTypeUnknown, uint16(elements))
	if err != nil {
		return nil, err
	}
	if data, ok := v.([]byte); ok { // a structure
		return tag.ToMap(data)
	}

	// Atomic values are already decoded, but not into the types ToMap promises for arrays.
	values, ok := v.([]any)
	if !ok {
		values = []any{v}
	}
	var data bytes.Buffer
	for _, v := range values {
		err = binary.Write(&data, binary.LittleEndian, v)
		if err != nil {
			return nil, fmt.Errorf("tag %s: %w", tag.Name, err)
		}
	}
	return tag.ToMap(data.Bytes())
}

// DataSize is how many bytes of data the whole tag has, including every element of an array.
// It is 0 if the type isn't known.
func (t KnownTag) DataSize() int {
	if t.UDT != nil {
		return int(t.UDT.Info.SizeBytes) * t.elements()
	}
	if t.Info.Template_ID() != 0 {
		return 0
	}
	return atomicSize(t.Info.Type) * t.elements()
}

func (t KnownTag) elements() int {
	n := 1
	for _, d := range t.Array_Order {
		n *= d
	}
	return n
}

// ToMap decodes the raw data of one structure of this type.  See KnownTag.ToMap for what is in the map.
func (u UDTDescriptor) ToMap(data []byte) (map[string]any, error) {
	if len(data) < int(u.Info.SizeBytes) {
		return nil, fmt.Errorf("type %s needs %d bytes of data but got %d", u.Name, u.Info.SizeBytes, len(data))
	}
	m := make(map[string]any, len(u.Members))
	for i := range u.Members {
		member := &u.Members[i]
		if member.hidden() {
			continue
		}
		v, err := member.decode(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", member.Name, err)
		}
		m[member.Name] = v
	}
	return m, nil
}

// hidden is whether the member is one the controller made up to hold BOOLs or padding.  Depending
// on the firmware those have a made up name or none at all.
func (u *UDTMemberDescriptor) hidden() bool {
	return u.Name == "" || strings.HasPrefix(u.Name, "ZZZZZZZZZZ") || strings.HasPrefix(u.Name, "__")
}

func (u *UDTMemberDescriptor) isArray() bool {
	return u.Info.Type&0x6000 != 0 // the number of dimensions
}

// decode gets the member's value from the data of the structure it is in.
func (u *UDTMemberDescriptor) decode(data []byte) (any, error) {
	if int64(u.Info.Offset) > int64(len(data)) {
		return nil, fmt.Errorf("offset %d is past the end of the data", u.Info.Offset)
	}
	data = data[u.Info.Offset:]
	if u.UDT == nil && u.Info.Type&0x8000 != 0 {
		return nil, errors.New("no type description")
	}
	typ := u.Info.CIPType()
	if u.isArray() {
		return decodeArray(typ, u.UDT, data, int(u.Info.Info))
	}
	if u.UDT == nil && typ == eip.CIPTypeBOOL {
		// Info is the bit number, which can be past the first byte.
		bit := int(u.Info.Info)
		if bit/8 >= len(data) {
			return nil, errShortData
		}
		return data[bit/8]>>(bit%8)&1 == 1, nil
	}
	return decodeOne(typ, u.UDT, data)
}

var errShortData = errors.New("not enough data")

// decodeOne decodes a single value from the start of data.  udt is nil for atomic types.
func decodeOne(typ eip.CIPType, udt *UDTDescriptor, data []byte) (any, error) {
	if udt != nil {
		if udt.isString() {
			return udt.decodeString(data)
		}
		return udt.ToMap(data)
	}
	if typ == eip.CIPTypeBOOL {
		if len(data) == 0 {
			return nil, errShortData
		}
		return data[0]&1 == 1, nil
	}
	size := atomicSize(typ)
	if size == 0 {
		return nil, fmt.Errorf("unsupported type 0x%02X", byte(typ))
	}
	if len(data) < size {
		return nil, errShortData
	}
	return eip.ReadValue(typ, bytes.NewReader(data[:size]))
}

// decodeArray decodes n values from the start of data into a slice of the matching go type.
func decodeArray(typ eip.CIPType, udt *UDTDescriptor, data []byte, n int) (any, error) {
	if udt != nil {
		size := int(udt.Info.SizeBytes)
		if size == 0 {
			return nil, fmt.Errorf("type %s has no size", udt.Name)
		}
		if len(data)/size < n {
			return nil, errShortData
		}
		if udt.isString() {
			return decodeEach(n, func(i int) (string, error) { return udt.decodeString(data[i*size:]) })
		}
		return decodeEach(n, func(i int) (map[string]any, error) { return udt.ToMap(data[i*size:]) })
	}

	size := atomicSize(typ)
	if size == 0 {
		return nil, fmt.Errorf("unsupported type 0x%02X", byte(typ))
	}
	if len(data)/size < n {
		return nil, errShortData
	}
	data = data[:n*size]
	switch typ {
	case eip.CIPTypeDWORD:
		// This is how the controller describes a BOOL array: 32 of them to a DWORD.
		bits := make([]bool, n*32)
		for i := range bits {
			bits[i] = data[i/8]>>(i%8)&1 == 1
		}
		return bits, nil
	case eip.CIPTypeBOOL:
		return decodeSlice[bool](data, n)
	case eip.CIPTypeSINT:
		return decodeSlice[int8](data, n)
	case eip.CIPTypeINT:
		return decodeSlice[int16](data, n)
	case eip.CIPTypeDINT:
		return decodeSlice[int32](data, n)
	case eip.CIPTypeLINT:
		return decodeSlice[int64](data, n)
	case eip.CIPTypeUSINT, eip.CIPTypeBYTE:
		return decodeSlice[uint8](data, n)
	case eip.CIPTypeUINT, eip.CIPTypeWORD:
		return decodeSlice[uint16](data, n)
	case eip.CIPTypeUDINT:
		return decodeSlice[uint32](data, n)
	case eip.CIPTypeULINT, eip.CIPTypeLWORD:
		return decodeSlice[uint64](data, n)
	case eip.CIPTypeREAL:
		return decodeSlice[float32](data, n)
	case eip.CIPTypeLREAL:
		return decodeSlice[float64](data, n)
	}
	return nil, fmt.Errorf("unsupported type 0x%02X", byte(typ))
}

func decodeSlice[T any](data []byte, n int) ([]T, error) {
	v := make([]T, n)
	err := binary.Read(bytes.NewReader(data), binary.LittleEndian, v)
	return v, err
}

func decodeEach[T any](n int, decode func(i int) (T, error)) ([]T, error) {
	v := make([]T, n)
	for i := range v {
		var err error
		v[i], err = decode(i)
		if err != nil {
			return nil, fmt.Errorf("element %d: %w", i, err)
		}
	}
	return v, nil
}

// atomicSize is the size of the types ToMap can decode, or 0 for any other type.
func atomicSize(typ eip.CIPType) int {
	switch typ {
	case eip.CIPTypeBOOL, eip.CIPTypeSINT, eip.CIPTypeUSINT, eip.CIPTypeBYTE:
		return 1
	case eip.CIPTypeINT, eip.CIPTypeUINT, eip.CIPTypeWORD:
		return 2
	case eip.CIPTypeDINT, eip.CIPTypeUDINT, eip.CIPTypeDWORD, eip.CIPTypeREAL:
		return 4
	case eip.CIPTypeLINT, eip.CIPTypeULINT, eip.CIPTypeLWORD, eip.CIPTypeLREAL:
		return 8
	}
	return 0
}

// isString is whether this is STRING or a user defined string type: a DINT LEN and a SINT array DATA.
func (u *UDTDescriptor) isString() bool {
	if len(u.Members) != 2 {
		return false
	}
	length, data := &u.Members[0], &u.Members[1]
	return length.Name == "LEN" && length.Info.Type == uint16(eip.CIPTypeDINT) &&
		data.Name == "DATA" && data.isArray() && data.Info.CIPType() == eip.CIPTypeSINT
}

func (u *UDTDescriptor) decodeString(data []byte) (string, error) {
	start, size := int(u.Members[1].Info.Offset), int(u.Members[1].Info.Info)
	if len(data) < int(u.Info.SizeBytes) || len(data) < start+size || len(data) < 4 {
		return "", errShortData
	}
	n := int32(binary.LittleEndian.Uint32(data))
	// The program can put anything in LEN.
	n = max(0, min(n, int32(size)))
	return string(data[start : start+int(n)]), nil
}
