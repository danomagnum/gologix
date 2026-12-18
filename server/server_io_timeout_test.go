package server

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/danomagnum/gologix/eip"
)

// countingIO is an IOHandler that counts how often the server sends input
// data, so a test can see whether an IO connection is still producing.
type countingIO struct{ reads atomic.Int64 }

func (c *countingIO) IORead() ([]byte, error)     { c.reads.Add(1); return []byte{1, 2, 3, 4}, nil }
func (c *countingIO) IOWrite([]eip.CIPItem) error { return nil }

func startIOServer(t *testing.T) (*Server, *countingIO, net.Conn, net.PacketConn) {
	t.Helper()
	tcpL, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udpL, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	h := &countingIO{}
	r := PathRouter{}
	r.Handle([]byte{0x34, 0x04}, h)
	srv := New(&r)
	go func() { _ = srv.Serve(tcpL, udpL) }()
	t.Cleanup(func() { tcpL.Close(); udpL.Close() })

	conn, err := net.Dial("tcp", tcpL.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	reg := new(bytes.Buffer)
	_ = binary.Write(reg, binary.LittleEndian, uint16(1)) // protocol version
	_ = binary.Write(reg, binary.LittleEndian, uint16(0)) // options
	eipRoundTrip(t, conn, eip.CIPCommandRegisterSession, reg.Bytes())
	return srv, h, conn, udpL
}

// eipRoundTrip sends one encapsulation request and returns the reply's data.
func eipRoundTrip(t *testing.T, conn net.Conn, cmd eip.CIPCommand, data []byte) []byte {
	t.Helper()
	req := new(bytes.Buffer)
	_ = binary.Write(req, binary.LittleEndian, cmd)
	_ = binary.Write(req, binary.LittleEndian, uint16(len(data)))
	req.Write(make([]byte, 20)) // session, status, context, options
	req.Write(data)
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write(req.Bytes()); err != nil {
		t.Fatal(err)
	}
	hdr := make([]byte, 24)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		t.Fatalf("reading reply header: %v", err)
	}
	reply := make([]byte, binary.LittleEndian.Uint16(hdr[2:]))
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("reading reply: %v", err)
	}
	return reply
}

type fwdOpenReq struct {
	otRPI, toRPI uint32 // microseconds
	multiplier   byte   // timeout multiplier code
	path         []byte // connection path
}

// forwardOpen sends a Class 1 Forward Open (8-bit class/instance segments,
// as a Logix controller sends it) and returns the CIP general status, the
// extended status if any, and the O->T connection ID the server chose.
func forwardOpen(t *testing.T, conn net.Conn, r fwdOpenReq) (status byte, ext uint16, ot uint32) {
	t.Helper()
	le := binary.LittleEndian
	fo := new(bytes.Buffer)
	fo.Write([]byte{byte(eip.CIPService_ForwardOpen), 2, 0x20, 0x06, 0x24, 0x01, 0x0A, 0x0E})
	_ = binary.Write(fo, le, uint32(0))      // O->T connection ID: server picks
	_ = binary.Write(fo, le, uint32(0x7777)) // T->O connection ID
	_ = binary.Write(fo, le, uint16(42))     // connection serial
	_ = binary.Write(fo, le, uint16(1))      // vendor
	_ = binary.Write(fo, le, uint32(99))     // originator serial
	fo.Write([]byte{r.multiplier, 0, 0, 0})
	_ = binary.Write(fo, le, r.otRPI)
	_ = binary.Write(fo, le, uint16(0x4000|10))
	_ = binary.Write(fo, le, r.toRPI)
	_ = binary.Write(fo, le, uint16(0x4000|6))
	fo.WriteByte(1) // Class 1, cyclic
	fo.WriteByte(byte(len(r.path) / 2))
	fo.Write(r.path)

	rr := new(bytes.Buffer)
	_ = binary.Write(rr, le, uint32(0)) // interface handle
	_ = binary.Write(rr, le, uint16(0)) // timeout
	_ = binary.Write(rr, le, uint16(2)) // item count
	_ = binary.Write(rr, le, uint16(eip.CIPItem_Null))
	_ = binary.Write(rr, le, uint16(0))
	_ = binary.Write(rr, le, uint16(eip.CIPItem_UnconnectedData))
	_ = binary.Write(rr, le, uint16(fo.Len()))
	rr.Write(fo.Bytes())

	reply := eipRoundTrip(t, conn, eip.CIPCommandSendRRData, rr.Bytes())
	body := reply[16:] // handle, timeout, count, null item, data item header
	if body[0] != byte(eip.CIPService_ForwardOpen.AsResponse()) {
		t.Fatalf("reply service %#x", body[0])
	}
	status = body[2]
	if status != 0 {
		if body[3] > 0 {
			ext = le.Uint16(body[4:])
		}
		return status, ext, 0
	}
	return 0, 0, le.Uint32(body[4:])
}

var genericModulePath = []byte{0x34, 0x04, 0, 0, 0, 0, 0, 0, 0, 0, 0x20, 0x04, 0x24, 1, 0x2C, 150, 0x2C, 100}

func TestConnectionTimeoutFollowsMultiplier(t *testing.T) {
	cases := []struct {
		code byte
		want time.Duration
	}{{0, 40 * time.Millisecond}, {2, 160 * time.Millisecond}, {7, 5120 * time.Millisecond}, {200, 5120 * time.Millisecond}}
	for _, c := range cases {
		if got := connectionTimeout(10*time.Millisecond, c.code); got != c.want {
			t.Errorf("code %d: got %v, want %v", c.code, got, c.want)
		}
	}
}

func TestForwardOpenWithoutPathIsRefusedNotAPanic(t *testing.T) {
	_, _, conn, _ := startIOServer(t)
	status, ext, _ := forwardOpen(t, conn, fwdOpenReq{otRPI: 10000, toRPI: 10000, path: nil})
	if status != byte(eip.CIPStatus_ConnectionFailure) || ext != fwdOpenExtStatus_InvalidPathSegment {
		t.Fatalf("status %#x ext %#x", status, ext)
	}
	// The server is still up and the session still works.
	if status, _, _ := forwardOpen(t, conn, fwdOpenReq{otRPI: 10000, toRPI: 10000, multiplier: 7, path: genericModulePath}); status != 0 {
		t.Fatalf("valid forward open after a bad one: status %#x", status)
	}
}

func TestForwardOpenWithZeroRPIIsRefused(t *testing.T) {
	_, _, conn, _ := startIOServer(t)
	status, ext, _ := forwardOpen(t, conn, fwdOpenReq{otRPI: 10000, toRPI: 0, path: genericModulePath})
	if status != byte(eip.CIPStatus_ConnectionFailure) || ext != fwdOpenExtStatus_RPINotSupported {
		t.Fatalf("status %#x ext %#x", status, ext)
	}
}

// An originator that disappears without a forward close (power loss, cable
// pulled) must not leave the server sending IO forever.
func TestIOConnectionStopsWhenOriginatorGoesQuiet(t *testing.T) {
	srv, h, conn, _ := startIOServer(t)
	// 10 ms RPI, multiplier x4: timed out after 40 ms of silence.
	if status, _, _ := forwardOpen(t, conn, fwdOpenReq{otRPI: 10000, toRPI: 10000, path: genericModulePath}); status != 0 {
		t.Fatalf("forward open status %#x", status)
	}
	time.Sleep(200 * time.Millisecond)
	stopped := h.reads.Load()
	if stopped == 0 {
		t.Fatal("never sent any IO")
	}
	time.Sleep(100 * time.Millisecond)
	if got := h.reads.Load(); got != stopped {
		t.Fatalf("still sending IO after the timeout: %d -> %d reads", stopped, got)
	}
	srv.ConnMgr.Lock.RLock()
	n := len(srv.ConnMgr.Connections)
	srv.ConnMgr.Lock.RUnlock()
	if n != 0 {
		t.Fatalf("%d connections still registered", n)
	}
}

// O->T packets (data or heartbeats) keep the connection alive.
func TestIOConnectionStaysUpWhileOriginatorSends(t *testing.T) {
	_, h, conn, udpL := startIOServer(t)
	status, _, ot := forwardOpen(t, conn, fwdOpenReq{otRPI: 10000, toRPI: 10000, path: genericModulePath})
	if status != 0 {
		t.Fatalf("forward open status %#x", status)
	}
	plc, err := net.Dial("udp", udpL.LocalAddr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer plc.Close()
	le := binary.LittleEndian
	for seq := uint32(1); seq <= 30; seq++ { // 300 ms, well past the 40 ms timeout
		p := new(bytes.Buffer)
		_ = binary.Write(p, le, uint16(2))
		_ = binary.Write(p, le, uint16(eip.CIPItem_SequenceAddress))
		_ = binary.Write(p, le, uint16(8))
		_ = binary.Write(p, le, ot)
		_ = binary.Write(p, le, seq)
		_ = binary.Write(p, le, uint16(eip.CIPItem_ConnectedData))
		_ = binary.Write(p, le, uint16(6))
		_ = binary.Write(p, le, seq)       // sequence count
		_ = binary.Write(p, le, uint16(1)) // run/idle header: run
		if _, err := plc.Write(p.Bytes()); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	before := h.reads.Load()
	time.Sleep(25 * time.Millisecond) // inside the timeout
	if h.reads.Load() == before {
		t.Fatal("IO stopped although the originator kept sending")
	}
}
