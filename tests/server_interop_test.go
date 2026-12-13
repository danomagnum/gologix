package gologix_tests

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/danomagnum/gologix"
)

func startInteropServer(t *testing.T) (*gologix.Server, *gologix.Client) {
	t.Helper()
	provider := &gologix.MapTagProvider{}
	// symbol instances by name order: alpha=1, arr=2, beta=3, gamma=4
	for name, v := range map[string]int32{"alpha": 11, "beta": 22, "gamma": 33} {
		if err := provider.TagWrite(name, v); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	if err := provider.TagWrite("arr", []int32{1, 2, 3}); err != nil {
		t.Fatalf("seed arr: %v", err)
	}
	return startTestServer(t, provider)
}

// Issue #81: Read Tag addressed by Symbol Object instance.
func TestServerReadBySymbolInstance(t *testing.T) {
	_, client := startInteropServer(t)

	qty := []byte{1, 0}
	cases := []struct {
		path []byte
		want int32
	}{
		{[]byte{0x20, 0x6B, 0x24, 0x03}, 22},             // beta
		{[]byte{0x20, 0x6B, 0x25, 0x00, 0x04, 0x00}, 33}, // gamma, 16 bit instance
		{[]byte{0x20, 0x6B, 0x24, 0x02, 0x28, 0x01}, 2},  // arr[1]
	}
	for _, c := range cases {
		item, err := client.GenericCIPMessage(gologix.CIPService_Read, c.path, qty)
		if err != nil {
			t.Fatalf("path % X: %v", c.path, err)
		}
		var typ gologix.CIPType
		var pad byte
		var got int32
		if err := item.DeSerialize(&typ); err != nil {
			t.Fatal(err)
		}
		if err := item.DeSerialize(&pad); err != nil {
			t.Fatal(err)
		}
		if err := item.DeSerialize(&got); err != nil {
			t.Fatal(err)
		}
		if typ != gologix.CIPTypeDINT || got != c.want {
			t.Errorf("path % X: got %v %d, want DINT %d", c.path, typ, got, c.want)
		}
	}

	_, err := client.GenericCIPMessage(gologix.CIPService_Read, []byte{0x20, 0x6B, 0x24, 0x63}, qty)
	var cipErr gologix.CIPStatusError
	if !errors.As(err, &cipErr) || cipErr.Status != gologix.CIPStatus_PathDestinationUnknown {
		t.Errorf("unknown instance: err %v, want status 0x05", err)
	}
}

// Issue #79: every embedded request in a connected Multiple Service Packet gets a reply.
func TestServerMultiServiceRepliesToEveryService(t *testing.T) {
	_, client := startInteropServer(t)

	symList := []byte{byte(gologix.CIPService_GetInstanceAttributeList), 0x03, 0x20, 0x6B, 0x25, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00}
	unsupported := []byte{0x4E, 0x02, 0x20, 0x01, 0x24, 0x01}
	reqs := [][]byte{symList, unsupported}

	var data bytes.Buffer
	_ = binary.Write(&data, binary.LittleEndian, uint16(len(reqs)))
	off := 2 + 2*len(reqs)
	for _, r := range reqs {
		_ = binary.Write(&data, binary.LittleEndian, uint16(off))
		off += len(r)
	}
	for _, r := range reqs {
		data.Write(r)
	}

	item, err := client.GenericCIPMessage(gologix.CIPService_MultipleService, []byte{0x20, 0x02, 0x24, 0x01}, data.Bytes())
	if err != nil {
		t.Fatalf("multi service: %v", err)
	}
	body := item.Data[item.Pos:]
	if n := binary.LittleEndian.Uint16(body); n != 2 {
		t.Fatalf("reply count %d, want 2", n)
	}
	off0 := binary.LittleEndian.Uint16(body[2:])
	off1 := binary.LittleEndian.Uint16(body[4:])
	if int(off1)+4 > len(body) || off0 >= off1 {
		t.Fatalf("bad offsets %d %d for %d byte body", off0, off1, len(body))
	}

	r0 := body[off0:off1]
	if r0[0] != byte(gologix.CIPService_GetInstanceAttributeList.AsResponse()) || r0[2] != byte(gologix.CIPStatus_OK) {
		t.Errorf("symbol list reply header % X", r0[:4])
	}
	// first entry: instance 1, name "alpha"
	if !bytes.HasPrefix(r0[4:], []byte{1, 0, 0, 0, 5, 0, 'a', 'l', 'p', 'h', 'a'}) {
		t.Errorf("symbol list payload % X", r0[4:])
	}

	r1 := body[off1:]
	if !bytes.Equal(r1, []byte{0x4E | 0x80, 0, byte(gologix.CIPStatus_ServiceNotSupported), 0}) {
		t.Errorf("unsupported service reply % X", r1)
	}
}

// eipRequest sends one encapsulation command and returns the reply data after the 24 byte header.
func eipRequest(t *testing.T, conn net.Conn, cmd uint16, session uint32, data []byte) (uint32, []byte) {
	t.Helper()
	var req bytes.Buffer
	_ = binary.Write(&req, binary.LittleEndian, struct {
		Command, Length uint16
		Session, Status uint32
		Context         uint64
		Options         uint32
	}{cmd, uint16(len(data)), session, 0, 0, 0})
	req.Write(data)
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(req.Bytes()); err != nil {
		t.Fatalf("write: %v", err)
	}
	hdr := make([]byte, 24)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		t.Fatalf("read header (connection closed?): %v", err)
	}
	if status := binary.LittleEndian.Uint32(hdr[8:]); status != 0 {
		t.Fatalf("encapsulation status 0x%X", status)
	}
	reply := make([]byte, binary.LittleEndian.Uint16(hdr[2:]))
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("read reply: %v", err)
	}
	return binary.LittleEndian.Uint32(hdr[4:]), reply
}

// unconnectedRead sends Read Tag "alpha" in an Unconnected_Send with the given
// route and returns the embedded reply's service, reserved, status and ext status bytes.
func unconnectedRead(t *testing.T, conn net.Conn, session uint32, route []byte) []byte {
	t.Helper()
	embedded := []byte{byte(gologix.CIPService_Read), 0x04, 0x91, 0x05, 'a', 'l', 'p', 'h', 'a', 0x00, 0x01, 0x00}
	var ucmm bytes.Buffer
	ucmm.Write([]byte{0x52, 0x02, 0x20, 0x06, 0x24, 0x01, 0x05, 0x0A})
	_ = binary.Write(&ucmm, binary.LittleEndian, uint16(len(embedded)))
	ucmm.Write(embedded)
	ucmm.Write([]byte{byte(len(route) / 2), 0x00})
	ucmm.Write(route)

	var rr bytes.Buffer
	_ = binary.Write(&rr, binary.LittleEndian, struct {
		Interface         uint32
		Timeout, Count    uint16
		NullType, NullLen uint16
		DataType, DataLen uint16
	}{0, 10, 2, 0x0000, 0, 0x00B2, uint16(ucmm.Len())})
	rr.Write(ucmm.Bytes())

	_, reply := eipRequest(t, conn, 0x6F, session, rr.Bytes())
	// interface(4) timeout(2) count(2) null item(4) data item header(4)
	if len(reply) < 20 {
		t.Fatalf("short reply % X", reply)
	}
	return reply[16:20]
}

// Issue #80: an unconnected Read Tag with an unknown route answers 0x05 and keeps the session.
// Gologix client only supports connected reads, so this test uses a fixed raw EIP request.
func TestServerUnconnectedReadUnknownRoute(t *testing.T) {
	_, client := startInteropServer(t)

	addr := net.JoinHostPort(client.Controller.IpAddress, strconv.Itoa(int(client.Controller.Port)))
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	defer conn.Close()
	session, _ := eipRequest(t, conn, 0x65, 0, []byte{1, 0, 0, 0}) // RegisterSession

	got := unconnectedRead(t, conn, session, []byte{0x01, 0x07})
	want := []byte{byte(gologix.CIPService_Read.AsResponse()), 0, byte(gologix.CIPStatus_PathDestinationUnknown), 0}
	if !bytes.Equal(got, want) {
		t.Errorf("unknown route reply % X, want % X", got, want)
	}

	got = unconnectedRead(t, conn, session, []byte{0x01, 0x00})
	if got[2] != byte(gologix.CIPStatus_OK) {
		t.Errorf("follow-up read on the same session: reply % X", got)
	}
}
