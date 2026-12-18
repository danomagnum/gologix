package server

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/danomagnum/gologix/eip"
)

// End-to-end server tests live in tests/server_browse_test.go; these cover
// unexported reply builders directly.

func TestGetAttrSingleReplyIsRawAttributeData(t *testing.T) {
	srv := New(&PathRouter{})
	h := &serverTCPHandler{server: srv}

	request := func(path ...byte) *eip.CIPItem {
		item := eip.NewItem(eip.CIPItem_UnconnectedData, nil)
		if err := item.Serialize(byte(len(path) / 2)); err != nil {
			t.Fatal(err)
		}
		if err := item.Serialize(path); err != nil {
			t.Fatal(err)
		}
		item.Reset()
		return &item
	}

	// 16 bit instance segment: class 1, instance 1, attribute 7.
	payload, status, err := h.getAttrSingleReply(request(0x20, 0x01, 0x25, 0x00, 0x01, 0x00, 0x30, 0x07), nil)
	if err != nil || status != eip.CIPStatus_OK {
		t.Fatalf("status 0x%X err %v", status, err)
	}
	name := srv.Attributes[7].(string)
	if !bytes.Equal(payload, append([]byte{byte(len(name))}, name...)) {
		t.Errorf("payload %v, want SHORT_STRING %q", payload, name)
	}

	_, status, _ = h.getAttrSingleReply(request(0x20, 0x01, 0x24, 0x01), nil)
	if status != eip.CIPStatus_PathSegmentError {
		t.Errorf("missing attribute segment status 0x%X, want 0x%X", status, eip.CIPStatus_PathSegmentError)
	}
}

func TestBuildSymbolListHonorsRequestedAttributes(t *testing.T) {
	tags := []ServerTagInfo{{Name: "b", Type: eip.CIPTypeREAL}, {Name: "a", Type: eip.CIPTypeDINT, Dimensions: []int{4}}}

	// pycomm3's request: name, type, address, object address, software control, dimensions, external access.
	attrs := []uint16{1, 2, 3, 5, 6, 8, 10}
	payload, status := buildSymbolObjectInstanceListResponse(tags, nil, 2, attrs, symbolListMaxPayload)
	if status != eip.CIPStatus_OK {
		t.Fatalf("status 0x%X", status)
	}
	var want bytes.Buffer
	_ = binary.Write(&want, binary.LittleEndian, uint32(2)) // "b" sorts second
	_ = binary.Write(&want, binary.LittleEndian, uint16(1))
	want.WriteString("b")
	_ = binary.Write(&want, binary.LittleEndian, uint16(eip.CIPTypeREAL))
	_ = binary.Write(&want, binary.LittleEndian, [3]uint32{})
	_ = binary.Write(&want, binary.LittleEndian, [3]uint32{})
	want.WriteByte(0)
	if !bytes.Equal(payload, want.Bytes()) {
		t.Errorf("payload\n% X\nwant\n% X", payload, want.Bytes())
	}

	payload, _ = buildSymbolObjectInstanceListResponse(tags, nil, 1, []uint16{2}, symbolListMaxPayload)
	if typ := binary.LittleEndian.Uint16(payload[4:]); typ != uint16(eip.CIPTypeDINT)|1<<13 {
		t.Errorf("array symbol type 0x%04X, want one dimension flagged", typ)
	}

	if _, status := buildSymbolObjectInstanceListResponse(tags, nil, 1, []uint16{1, 99}, symbolListMaxPayload); status != eip.CIPStatus_AttributeNotSupported {
		t.Errorf("unknown attribute status 0x%X", status)
	}
}
