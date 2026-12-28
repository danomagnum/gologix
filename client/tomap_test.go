package client

import (
	"encoding/binary"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/danomagnum/gologix/eip"
)

func member(name string, typ, info uint16, offset uint32, udt *UDTDescriptor) UDTMemberDescriptor {
	return UDTMemberDescriptor{Name: name, Info: msgMemberInfo{Info: info, Type: typ, Offset: offset}, UDT: udt}
}

func udt(name string, size uint32, members ...UDTMemberDescriptor) *UDTDescriptor {
	return &UDTDescriptor{Name: name, Info: msgGetTemplateAttrListResponse{SizeBytes: size}, Members: members}
}

// The layouts the controllers report for these.
var (
	testStatusV20 = udt("CONNECTION_STATUS_STRUCT", 4,
		member("RunMode", 0xC1, 0, 0, nil),
		member("ConnectionFaulted", 0xC1, 1, 0, nil),
		member("", 0xC2, 0, 1, nil),
		member("", 0xC3, 0, 2, nil))
	testString = udt("STRING", 88,
		member("LEN", 0xC4, 0, 0, nil),
		member("DATA", 0x20C2, 82, 4, nil))
)

func TestKnownTagToMapNested(t *testing.T) {
	inner := udt("Inner", 8,
		member("ZZZZZZZZZZInner0", 0xC2, 0, 0, nil),
		member("Flag", 0xC1, 3, 0, nil),
		member("Speed", 0xCA, 0, 4, nil))
	outer := udt("Outer", 136,
		member("Status", 0x8F76, 0, 0, testStatusV20),
		member("Name", 0x8FCE, 0, 4, testString),
		member("Parts", 0xA123, 2, 92, inner),
		member("Bits", 0x20D3, 1, 108, nil),
		member("Counts", 0x20C3, 3, 112, nil),
		member("Late", 0xC1, 9, 120, nil), // builtin types have BOOLs past the first byte
		member("Big", 0xC5, 0, 128, nil))
	tag := KnownTag{Name: "Test", Info: TagInfo{Type: 0x23, TypeInfo: 0x81}, UDT: outer}

	data := make([]byte, 136)
	le := binary.LittleEndian
	data[0] = 1
	le.PutUint32(data[4:], 5)
	copy(data[8:], "hello, not this")
	data[92] = 8
	le.PutUint32(data[96:], math.Float32bits(1.5))
	le.PutUint32(data[104:], math.Float32bits(-2))
	le.PutUint32(data[108:], 1<<31|1)
	le.PutUint16(data[112:], 1)
	le.PutUint16(data[114:], 0xFFFF)
	le.PutUint16(data[116:], 3)
	data[121] = 2
	le.PutUint64(data[128:], 1<<40)

	bits := make([]bool, 32)
	bits[0], bits[31] = true, true
	want := map[string]any{
		"Status": map[string]any{"RunMode": true, "ConnectionFaulted": false},
		"Name":   "hello",
		"Parts": []map[string]any{
			{"Flag": true, "Speed": float32(1.5)},
			{"Flag": false, "Speed": float32(-2)},
		},
		"Bits":   bits,
		"Counts": []int16{1, -1, 3},
		"Late":   true,
		"Big":    int64(1 << 40),
	}
	got, err := tag.ToMap(data)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if n := tag.DataSize(); n != 136 {
		t.Errorf("DataSize() = %d, want 136", n)
	}

	for n := range data {
		if _, err := tag.ToMap(data[:n]); err == nil {
			t.Errorf("no error for %d of 136 bytes", n)
		}
	}
}

func TestKnownTagToMapNotAUDT(t *testing.T) {
	status := []byte{1, 0, 0, 0, 2, 0, 0, 0}
	str := make([]byte, 88)
	str[0], str[4], str[5] = 2, 'h', 'i'
	overlong := make([]byte, 88)
	overlong[0] = 200
	negative := make([]byte, 88)
	negative[3] = 0x80
	tests := []struct {
		name string
		tag  KnownTag
		data []byte
		want any
	}{
		{"dint", KnownTag{Info: TagInfo{Type: eip.CIPTypeDINT}}, []byte{0xFE, 0xFF, 0xFF, 0xFF}, int32(-2)},
		{"ulint", KnownTag{Info: TagInfo{Type: eip.CIPTypeULINT}}, []byte{1, 0, 0, 0, 0, 0, 0, 0x80}, uint64(1<<63 | 1)},
		{"bool as 0xFF", KnownTag{Info: TagInfo{Type: eip.CIPTypeBOOL}}, []byte{0xFF}, true},
		{"2D array", KnownTag{Info: TagInfo{Type: eip.CIPTypeSINT, TypeInfo: 0x40}, Array_Order: []int{2, 2}}, []byte{1, 2, 3, 0xFF}, []int8{1, 2, 3, -1}},
		{"UDT array", KnownTag{Info: TagInfo{Type: 0x76, TypeInfo: 0xAF}, Array_Order: []int{2}, UDT: testStatusV20}, status, []map[string]any{
			{"RunMode": true, "ConnectionFaulted": false}, {"RunMode": false, "ConnectionFaulted": true}}},
		{"string", KnownTag{Info: TagInfo{Type: 0xCE, TypeInfo: 0x8F}, UDT: testString}, str, "hi"},
		{"string with a bad LEN", KnownTag{Info: TagInfo{Type: 0xCE, TypeInfo: 0x8F}, UDT: testString}, overlong, strings.Repeat("\x00", 82)},
		{"string with a negative LEN", KnownTag{Info: TagInfo{Type: 0xCE, TypeInfo: 0x8F}, UDT: testString}, negative, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.tag.Name = "Test"
			got, err := tt.tag.ToMap(tt.data)
			if err != nil {
				t.Fatal(err)
			}
			if want := map[string]any{"Test": tt.want}; !reflect.DeepEqual(got, want) {
				t.Errorf("got %#v, want %#v", got, want)
			}
			if n := tt.tag.DataSize(); n != len(tt.data) {
				t.Errorf("DataSize() = %d, want %d", n, len(tt.data))
			}
			if _, err := tt.tag.ToMap(tt.data[:len(tt.data)-1]); err == nil {
				t.Error("no error for short data")
			}
		})
	}
}

func TestKnownTagToMapWithoutDescription(t *testing.T) {
	tag := KnownTag{Name: "Test", Info: TagInfo{Type: 0x76, TypeInfo: 0x8F}}
	if _, err := tag.ToMap(make([]byte, 100)); err == nil {
		t.Error("no error for a UDT tag without its type")
	}
	tag.UDT = udt("Outer", 4, member("Inner", 0x8123, 0, 0, nil))
	if _, err := tag.ToMap(make([]byte, 100)); err == nil {
		t.Error("no error for a UDT member without its type")
	}
}

func TestReadKnown(t *testing.T) {
	inner := udt("Pair", 8, member("A", 0xC4, 0, 0, nil), member("B", 0xCA, 0, 4, nil))
	pair := []byte{0x34, 0x12, 7, 0, 0, 0, 0, 0, 0xC0, 0x3F} // the first two are the structure handle
	tests := []struct {
		name     string
		tag      KnownTag
		typ      eip.CIPType
		data     []byte
		elements uint16
		want     map[string]any
	}{
		{"UDT", KnownTag{Info: TagInfo{Type: 0x23, TypeInfo: 0x81}, UDT: inner}, eip.CIPTypeStruct, pair, 1,
			map[string]any{"A": int32(7), "B": float32(1.5)}},
		{"UDT array", KnownTag{Info: TagInfo{Type: 0x23, TypeInfo: 0xA1}, UDT: inner, Array_Order: []int{1}}, eip.CIPTypeStruct, pair, 1,
			map[string]any{"Test": []map[string]any{{"A": int32(7), "B": float32(1.5)}}}},
		{"atomic", KnownTag{Info: TagInfo{Type: eip.CIPTypeINT}}, eip.CIPTypeINT, []byte{0xFF, 0xFF}, 1,
			map[string]any{"Test": int16(-1)}},
		{"ULINT", KnownTag{Info: TagInfo{Type: eip.CIPTypeULINT}}, eip.CIPTypeULINT, []byte{1, 0, 0, 0, 0, 0, 0, 0x80}, 1,
			map[string]any{"Test": uint64(1<<63 | 1)}},
		{"atomic array", KnownTag{Info: TagInfo{Type: eip.CIPTypeSINT}, Array_Order: []int{3, 2}}, eip.CIPTypeSINT, []byte{1, 2, 3, 4, 5, 0xFF}, 6,
			map[string]any{"Test": []int8{1, 2, 3, 4, 5, -1}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client, fs := newFakeCIPClient(t)
			tt.tag.Name = "Test"
			type result struct {
				m   map[string]any
				err error
			}
			done := make(chan result, 1)
			go func() {
				m, err := client.ReadKnown(tt.tag)
				done <- result{m, err}
			}()
			req := fs.awaitRequest(time.Second)
			if req.elements != tt.elements {
				t.Errorf("asked for %d elements, want %d", req.elements, tt.elements)
			}
			fs.replyConnectedRead(eip.CIPService_Read, req.seq, 0, tt.typ, tt.data)
			r := <-done
			if r.err != nil {
				t.Fatal(r.err)
			}
			if !reflect.DeepEqual(r.m, tt.want) {
				t.Errorf("got %#v, want %#v", r.m, tt.want)
			}
		})
	}

	client, _ := newFakeCIPClient(t)
	if _, err := client.ReadKnown(KnownTag{Name: "Big", Info: TagInfo{Type: eip.CIPTypeDINT}, Array_Order: []int{70000}}); err == nil {
		t.Error("no error for more elements than fit in a request")
	}
}
