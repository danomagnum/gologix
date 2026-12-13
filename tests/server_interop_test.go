package gologix_tests

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/danomagnum/gologix"
)

func startInteropServer(t *testing.T) (*gologix.Server, *gologix.Client) {
	t.Helper()
	provider := &gologix.MapTagProvider{}
	seedInteropTags(t, provider)
	return startTestServer(t, provider)
}

func seedInteropTags(t *testing.T, provider *gologix.MapTagProvider) {
	t.Helper()
	// tag list instances by name order: alpha=1, arr=2, beta=3, gamma=4
	for name, v := range map[string]int32{"alpha": 11, "beta": 22, "gamma": 33} {
		if err := provider.TagWrite(name, v); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	if err := provider.TagWrite("arr", []int32{1, 2, 3}); err != nil {
		t.Fatalf("seed arr: %v", err)
	}
}

func symbolPath(instance uint16, suffix ...byte) []byte {
	p := []byte{0x20, 0x6B, 0x25, 0x00, byte(instance), byte(instance >> 8)}
	if instance < 256 {
		p = []byte{0x20, 0x6B, 0x24, byte(instance)}
	}
	return append(p, suffix...)
}

// instancedProvider keeps its own instance IDs; "alpha" deliberately has none.
type instancedProvider struct {
	*gologix.MapTagProvider
	ids map[string]uint32
}

func (p instancedProvider) TagInstance(name string) (uint32, bool) {
	id, ok := p.ids[name]
	return id, ok
}

func (p instancedProvider) TagByInstance(instance uint32) (string, bool) {
	for name, id := range p.ids {
		if id == instance {
			return name, true
		}
	}
	return "", false
}

// sortedInstanceProvider numbers tags by name order, like the server's tag list does for plain providers.
type sortedInstanceProvider struct {
	*gologix.MapTagProvider
}

func (p sortedInstanceProvider) sortedNames() []string {
	tags := p.TagList()
	names := make([]string, len(tags))
	for i, tag := range tags {
		names[i] = tag.Name
	}
	sort.Strings(names)
	return names
}

func (p sortedInstanceProvider) TagInstance(name string) (uint32, bool) {
	for i, n := range p.sortedNames() {
		if n == name {
			return uint32(i + 1), true
		}
	}
	return 0, false
}

func (p sortedInstanceProvider) TagByInstance(instance uint32) (string, bool) {
	names := p.sortedNames()
	if instance == 0 || int(instance) > len(names) {
		return "", false
	}
	return names[instance-1], true
}

func readDINTByPath(client *gologix.Client, path []byte) (int32, error) {
	item, err := client.GenericCIPMessage(gologix.CIPService_Read, path, []byte{1, 0})
	if err != nil {
		return 0, err
	}
	var hdr struct {
		Type gologix.CIPType
		Pad  byte
		Val  int32
	}
	if err := item.DeSerialize(&hdr); err != nil {
		return 0, err
	}
	if hdr.Type != gologix.CIPTypeDINT {
		return 0, fmt.Errorf("got type %v, want DINT", hdr.Type)
	}
	return hdr.Val, nil
}

func writeDINTByPath(client *gologix.Client, path []byte, v int32) error {
	data := []byte{byte(gologix.CIPTypeDINT), 0, 1, 0, byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}
	_, err := client.GenericCIPMessage(gologix.CIPService_Write, path, data)
	return err
}

func isStatus(err error, status gologix.CIPStatus) bool {
	var cipErr gologix.CIPStatusError
	return errors.As(err, &cipErr) && cipErr.Status == status
}

// Issue #81: access by Symbol Object instance is refused unless the provider is Instanceable.
func TestServerReadBySymbolInstance(t *testing.T) {
	tests := []struct {
		name         string
		provider     func(*gologix.MapTagProvider) gologix.TagProvider
		instanceable bool
	}{
		{"MapTagProvider", func(p *gologix.MapTagProvider) gologix.TagProvider { return p }, false},
		{"sortedInstanceProvider", func(p *gologix.MapTagProvider) gologix.TagProvider { return sortedInstanceProvider{p} }, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base := &gologix.MapTagProvider{}
			seedInteropTags(t, base)
			_, client := startTestServer(t, tt.provider(base))

			if err := client.ListAllTags(0); err != nil {
				t.Fatalf("ListAllTags: %v", err)
			}
			// both providers number tags by name order
			for name, want := range map[string]uint16{"alpha": 1, "arr": 2, "beta": 3, "gamma": 4} {
				if got := uint16(client.KnownTags[name].Instance); got != want {
					t.Errorf("%s listed as instance %d, want %d", name, got, want)
				}
			}

			cases := []struct {
				path []byte
				want int32
			}{
				{symbolPath(3), 22},
				{[]byte{0x20, 0x6B, 0x25, 0x00, 0x04, 0x00}, 33}, // 16 bit instance segment
				{symbolPath(2, 0x28, 0x01), 2},
			}
			for _, c := range cases {
				got, err := readDINTByPath(client, c.path)
				switch {
				case !tt.instanceable && !isStatus(err, gologix.CIPStatus_PathDestinationUnknown):
					t.Errorf("read % X: err %v, want status 0x05", c.path, err)
				case tt.instanceable && (err != nil || got != c.want):
					t.Errorf("read % X: got %d, %v, want %d", c.path, got, err, c.want)
				}
			}

			err := writeDINTByPath(client, symbolPath(1), 99)
			var alpha int32
			if rerr := client.Read("alpha", &alpha); rerr != nil {
				t.Fatalf("read alpha by name: %v", rerr)
			}
			if tt.instanceable {
				if err != nil || alpha != 99 {
					t.Errorf("write by instance: %v, alpha now %d, want 99", err, alpha)
				}
			} else if !isStatus(err, gologix.CIPStatus_PathDestinationUnknown) || alpha != 11 {
				t.Errorf("write by instance: err %v, alpha now %d, want status 0x05 and 11", err, alpha)
			}

			if _, err := readDINTByPath(client, symbolPath(99)); !isStatus(err, gologix.CIPStatus_PathDestinationUnknown) {
				t.Errorf("unknown instance: err %v, want status 0x05", err)
			}
		})
	}
}

func TestServerReadBySymbolInstanceInstanceable(t *testing.T) {
	provider := instancedProvider{
		MapTagProvider: &gologix.MapTagProvider{},
		ids:            map[string]uint32{"beta": 100, "gamma": 200, "arr": 300},
	}
	seedInteropTags(t, provider.MapTagProvider)
	var _ gologix.Instanceable = provider
	_, client := startTestServer(t, provider)

	if err := client.ListAllTags(0); err != nil {
		t.Fatalf("ListAllTags: %v", err)
	}
	if _, ok := client.KnownTags["alpha"]; ok {
		t.Errorf("tag without an instance ID was listed")
	}
	for name, id := range provider.ids {
		if kt := client.KnownTags[name]; uint32(kt.Instance) != id {
			t.Errorf("%s listed as instance %d, want %d", name, kt.Instance, id)
		}
	}

	cases := []struct {
		path []byte
		want int32
	}{
		{symbolPath(100), 22},
		{symbolPath(200), 33},
		{symbolPath(300, 0x28, 0x01), 2}, // 16 bit instance + element
	}
	for _, c := range cases {
		if got, err := readDINTByPath(client, c.path); err != nil || got != c.want {
			t.Errorf("path % X: got %d, %v, want %d", c.path, got, err, c.want)
		}
	}

	if _, err := readDINTByPath(client, symbolPath(1)); !isStatus(err, gologix.CIPStatus_PathDestinationUnknown) {
		t.Errorf("unknown instance: err %v, want status 0x05", err)
	}
}

// Issue #79: every embedded request in a connected Multiple Service Packet gets a reply.
func TestServerMultiServiceRepliesToEveryService(t *testing.T) {
	_, client := startInteropServer(t)

	// libplctag's @tags request: symbol type, element size, dimensions, name.
	symList := []byte{byte(gologix.CIPService_GetInstanceAttributeList), 0x03, 0x20, 0x6B, 0x25, 0x00, 0x00, 0x00,
		0x04, 0x00, 0x02, 0x00, 0x07, 0x00, 0x08, 0x00, 0x01, 0x00}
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
	// first entry: instance 1, DINT, 4 bytes, no dimensions, "alpha"
	var first bytes.Buffer
	_ = binary.Write(&first, binary.LittleEndian, struct {
		Instance uint32
		Type     uint16
		Size     uint16
		Dims     [3]uint32
		NameLen  uint16
	}{1, uint16(gologix.CIPTypeDINT), 4, [3]uint32{}, 5})
	first.WriteString("alpha")
	if !bytes.HasPrefix(r0[4:], first.Bytes()) {
		t.Errorf("symbol list payload\n% X\nwant prefix\n% X", r0[4:], first.Bytes())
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

// unconnectedSend sends an embedded request in an Unconnected_Send with the
// given route and returns the embedded reply, starting at its service byte.
func unconnectedSend(t *testing.T, conn net.Conn, session uint32, embedded, route []byte) []byte {
	t.Helper()
	var ucmm bytes.Buffer
	ucmm.Write([]byte{0x52, 0x02, 0x20, 0x06, 0x24, 0x01, 0x05, 0x0A})
	_ = binary.Write(&ucmm, binary.LittleEndian, uint16(len(embedded)))
	ucmm.Write(embedded)
	ucmm.Write([]byte{byte(len(route) / 2), 0x00})
	ucmm.Write(route)
	return sendRRData(t, conn, session, ucmm.Bytes())
}

// sendRRData sends one unconnected CIP request and returns the reply, starting at its service byte.
func sendRRData(t *testing.T, conn net.Conn, session uint32, cip []byte) []byte {
	t.Helper()
	var rr bytes.Buffer
	_ = binary.Write(&rr, binary.LittleEndian, struct {
		Interface         uint32
		Timeout, Count    uint16
		NullType, NullLen uint16
		DataType, DataLen uint16
	}{0, 10, 2, 0x0000, 0, 0x00B2, uint16(len(cip))})
	rr.Write(cip)

	_, reply := eipRequest(t, conn, 0x6F, session, rr.Bytes())
	// interface(4) timeout(2) count(2) null item(4) data item header(4)
	if len(reply) < 20 {
		t.Fatalf("short reply % X", reply)
	}
	return reply[16:]
}

// rawSession opens a plain TCP connection to the client's server and registers a session.
func rawSession(t *testing.T, client *gologix.Client) (net.Conn, uint32) {
	t.Helper()
	addr := net.JoinHostPort(client.Controller.IpAddress, strconv.Itoa(int(client.Controller.Port)))
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	session, _ := eipRequest(t, conn, 0x65, 0, []byte{1, 0, 0, 0}) // RegisterSession
	return conn, session
}

// A cyclic IO Forward Open to a path with no IO handler is refused with a CIP error and the session stays usable.
func TestServerForwardOpenIOWithoutHandler(t *testing.T) {
	_, client := startInteropServer(t) // tag provider only, at 1,0
	conn, session := rawSession(t, client)

	var fo bytes.Buffer
	fo.Write([]byte{byte(gologix.CIPService_ForwardOpen), 0x02, 0x20, 0x06, 0x24, 0x01, 0x0A, 0x0E})
	_ = binary.Write(&fo, binary.LittleEndian, struct {
		OTConnID, TOConnID uint32
		Serial, Vendor     uint16
		OrigSerial         uint32
		Multiplier         uint32
		OTRPI              uint32
		OTParams           uint16
		TORPI              uint32
		TOParams           uint16
		Trigger            byte
		PathSize           byte
	}{0, 0, 0x1234, 0x9999, 0x11223344, 0, 100000, 0x4800, 100000, 0x4800, 0x01, 2})
	fo.Write([]byte{0x01, 0x00, 0x20, 0x04}) // port 1 slot 0, assembly class

	got := sendRRData(t, conn, session, fo.Bytes())
	want := []byte{
		byte(gologix.CIPService_ForwardOpen.AsResponse()), 0, byte(gologix.CIPStatus_ConnectionFailure), 1,
		0x15, 0x03, // extended status 0x0315
		0x34, 0x12, 0x99, 0x99, 0x44, 0x33, 0x22, 0x11, 0, 0,
	}
	if !bytes.Equal(got, want) {
		t.Errorf("forward open reply\n% X\nwant\n% X", got, want)
	}

	read := []byte{byte(gologix.CIPService_Read), 0x04, 0x91, 0x05, 'a', 'l', 'p', 'h', 'a', 0x00, 0x01, 0x00}
	if got := unconnectedSend(t, conn, session, read, []byte{0x01, 0x00}); got[2] != byte(gologix.CIPStatus_OK) {
		t.Errorf("read after refused forward open: % X", got)
	}
}

// Issue #80: an unconnected Read/Write Tag with an unknown route answers 0x05 and keeps the session.
// Gologix client only supports connected reads, so this test uses a fixed raw EIP request.
func TestServerUnconnectedReadUnknownRoute(t *testing.T) {
	_, client := startInteropServer(t)
	conn, session := rawSession(t, client)

	tagPath := []byte{0x04, 0x91, 0x05, 'a', 'l', 'p', 'h', 'a', 0x00}
	read := append([]byte{byte(gologix.CIPService_Read)}, tagPath...)
	read = append(read, 0x01, 0x00)
	write := append([]byte{byte(gologix.CIPService_Write)}, tagPath...)
	write = append(write, byte(gologix.CIPTypeDINT), 0x00, 0x01, 0x00, 99, 0, 0, 0)

	cases := []struct {
		name     string
		svc      gologix.CIPService
		embedded []byte
		route    []byte
	}{
		{"read, empty route", gologix.CIPService_Read, read, nil},
		{"read, unknown slot", gologix.CIPService_Read, read, []byte{0x01, 0x07}},
		{"write, empty route", gologix.CIPService_Write, write, nil},
		{"write, unknown slot", gologix.CIPService_Write, write, []byte{0x01, 0x07}},
	}
	for _, c := range cases {
		got := unconnectedSend(t, conn, session, c.embedded, c.route)
		want := []byte{byte(c.svc.AsResponse()), 0, byte(gologix.CIPStatus_PathDestinationUnknown), 0}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: reply % X, want % X", c.name, got, want)
		}
	}

	// same session still works, and the refused writes didn't land
	got := unconnectedSend(t, conn, session, read, []byte{0x01, 0x00})
	want := []byte{byte(gologix.CIPService_Read.AsResponse()), 0, byte(gologix.CIPStatus_OK), 0, byte(gologix.CIPTypeDINT), 0, 11, 0, 0, 0}
	if !bytes.Equal(got, want) {
		t.Errorf("follow-up read on the same session: reply % X, want % X", got, want)
	}
}
