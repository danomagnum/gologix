package consumer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/danomagnum/gologix/lgxtypes"

	"github.com/danomagnum/gologix/client"
	"github.com/danomagnum/gologix/eip"
	"github.com/danomagnum/gologix/server"
)

type consumeTestUDT struct {
	A int32
	B float32
	C bool
	D int16
}

// startLoopbackServer serves srv on ephemeral loopback ports and returns them.
func startLoopbackServer(t *testing.T) (*server.Server, *net.TCPAddr, *net.UDPAddr) {
	t.Helper()
	srv := server.New(server.NewRouter())
	srv.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(tcp, udp)
	t.Cleanup(func() { srv.Close() })
	return srv, tcp.Addr().(*net.TCPAddr), udp.LocalAddr().(*net.UDPAddr)
}

type consumeFixture struct {
	consumer    *server.Server
	consumerUDP *net.UDPAddr
	producer    *server.Server
	producerUDP *net.UDPConn // stands in for the producing controller's port 2222
	client      *client.Client
	opts        ConsumeOptions
}

func newConsumeFixture(t *testing.T) *consumeFixture {
	t.Helper()
	f := &consumeFixture{}
	f.consumer, _, f.consumerUDP = startLoopbackServer(t)

	var prodTCP *net.TCPAddr
	f.producer, prodTCP, _ = startLoopbackServer(t)

	var err error
	f.producerUDP, err = net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.producerUDP.Close() })

	f.client = client.New(prodTCP.String())
	f.client.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	f.client.SocketTimeout = 2 * time.Second
	err = f.client.Connect()
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { f.client.Disconnect() })

	f.opts = ConsumeOptions{producerUDPAddr: f.producerUDP.LocalAddr().String()}
	return f
}

// produce sends one packet of produced data to the consumer, as the producing controller would.
func (f *consumeFixture) produce(t *testing.T, toID uint32, cipSeq uint16, data []byte) {
	t.Helper()
	b := binary.LittleEndian.AppendUint16(nil, 2)
	b = binary.LittleEndian.AppendUint16(b, uint16(eip.CIPItem_SequenceAddress))
	b = binary.LittleEndian.AppendUint16(b, 8)
	b = binary.LittleEndian.AppendUint32(b, toID)
	b = binary.LittleEndian.AppendUint32(b, uint32(cipSeq))
	b = binary.LittleEndian.AppendUint16(b, uint16(eip.CIPItem_ConnectedData))
	b = binary.LittleEndian.AppendUint16(b, uint16(len(data)+2))
	b = binary.LittleEndian.AppendUint16(b, cipSeq)
	b = append(b, data...)
	_, err := f.producerUDP.WriteToUDP(b, f.consumerUDP)
	if err != nil {
		t.Fatal(err)
	}
}

func packUDT(t *testing.T, v consumeTestUDT) []byte {
	t.Helper()
	buf := bytes.Buffer{}
	_, err := eip.Pack(&buf, v)
	if err != nil {
		t.Fatal(err)
	}
	for buf.Len()%4 != 0 {
		buf.WriteByte(0)
	}
	return buf.Bytes()
}

func recvValue[T any](t *testing.T, sub *Subscription[T]) T {
	t.Helper()
	select {
	case v, ok := <-sub.C:
		if !ok {
			t.Fatalf("subscription closed: %v", sub.Err())
		}
		return v
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for a consumed value")
	}
	panic("unreachable")
}

func waitClosed[T any](t *testing.T, sub *Subscription[T]) {
	t.Helper()
	select {
	case <-sub.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("subscription didn't end")
	}
	for range sub.C {
	}
}

func producerHasConnection(srv *server.Server, serial uint16) bool {
	srv.ConnMgr.Lock.RLock()
	defer srv.ConnMgr.Lock.RUnlock()
	for _, c := range srv.ConnMgr.Connections {
		if c.ID == serial {
			return true
		}
	}
	return false
}

func TestConsumeReceivesNewData(t *testing.T) {
	f := newConsumeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sub, err := Consume[consumeTestUDT](ctx, f.client, f.consumer, "Produced", f.opts)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	if !producerHasConnection(f.producer, sub.serial) {
		t.Fatal("producer has no connection for the consume's forward open")
	}

	v1 := consumeTestUDT{A: 42, B: 1.5, C: true, D: -7}
	f.produce(t, sub.toID, 1, packUDT(t, v1))
	if got := recvValue(t, sub); got != v1 {
		t.Fatalf("got %+v, want %+v", got, v1)
	}

	// same sequence count = no new data, even if the bytes differ.
	f.produce(t, sub.toID, 1, packUDT(t, consumeTestUDT{A: 99}))
	select {
	case v := <-sub.C:
		t.Fatalf("got %+v for a repeated sequence count", v)
	case <-time.After(100 * time.Millisecond):
	}

	v2 := consumeTestUDT{A: 43, B: -2.25, C: false, D: 300}
	f.produce(t, sub.toID, 2, packUDT(t, v2))
	if got := recvValue(t, sub); got != v2 {
		t.Fatalf("got %+v, want %+v", got, v2)
	}

	// wrong-size packets are dropped.
	f.produce(t, sub.toID, 3, []byte{1, 2, 3})
	select {
	case v := <-sub.C:
		t.Fatalf("got %+v from a short packet", v)
	case <-time.After(100 * time.Millisecond):
	}
	if sub.Err() != nil {
		t.Fatalf("Err() = %v while running", sub.Err())
	}
}

func TestConsumeSendsHeartbeats(t *testing.T) {
	f := newConsumeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	opts := f.opts
	opts.HeartbeatRPI = 20 * time.Millisecond
	sub, err := ConsumeRaw(ctx, f.client, f.consumer, "Produced", 8, opts)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}

	buf := make([]byte, 100)
	for i := 0; i < 3; i++ {
		f.producerUDP.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, from, err := f.producerUDP.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("no heartbeat: %v", err)
		}
		if from.Port != f.consumerUDP.Port {
			t.Fatalf("heartbeat came from port %d, want the server's UDP port %d", from.Port, f.consumerUDP.Port)
		}
		want := consumeHeartbeat(sub.otID, uint32(i))
		if !bytes.Equal(buf[:n], want) {
			t.Fatalf("heartbeat %d = % x, want % x", i, buf[:n], want)
		}
	}
}

func TestConsumeCancel(t *testing.T) {
	f := newConsumeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())

	sub, err := ConsumeRaw(ctx, f.client, f.consumer, "Produced", 8, f.opts)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	cancel()
	waitClosed(t, sub)

	if !errors.Is(sub.Err(), context.Canceled) {
		t.Fatalf("Err() = %v, want context.Canceled", sub.Err())
	}
	if producerHasConnection(f.producer, sub.serial) {
		t.Fatal("producer still has the connection: no forward close")
	}
	if f.consumer.LookupConsumer(sub.toID) != nil {
		t.Fatal("server still routes packets to the cancelled consume")
	}
}

func TestConsumeTimeout(t *testing.T) {
	f := newConsumeFixture(t)
	opts := f.opts
	opts.Timeout = 150 * time.Millisecond

	sub, err := ConsumeRaw(context.Background(), f.client, f.consumer, "Produced", 8, opts)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}

	// data keeps it alive...
	for i := 0; i < 4; i++ {
		f.produce(t, sub.toID, uint16(i), make([]byte, 8))
		time.Sleep(75 * time.Millisecond)
	}
	if sub.Err() != nil {
		t.Fatalf("ended while data was arriving: %v", sub.Err())
	}

	// ...and silence ends it.
	waitClosed(t, sub)
	if !errors.Is(sub.Err(), ErrConsumeTimeout) {
		t.Fatalf("Err() = %v, want ErrConsumeTimeout", sub.Err())
	}
}

func TestConsumeServerClose(t *testing.T) {
	f := newConsumeFixture(t)
	sub, err := ConsumeRaw(context.Background(), f.client, f.consumer, "Produced", 8, f.opts)
	if err != nil {
		t.Fatalf("consume: %v", err)
	}
	f.consumer.Close()
	waitClosed(t, sub)
	if !errors.Is(sub.Err(), server.ErrServerClosed) {
		t.Fatalf("Err() = %v, want ErrServerClosed", sub.Err())
	}
}

func TestConsumeWaitsForServer(t *testing.T) {
	srv := server.New(server.NewRouter())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := ConsumeRaw(ctx, client.New("127.0.0.1"), srv, "Produced", 8, ConsumeOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded from waiting on a server that isn't serving", err)
	}

	srv.Close()
	_, err = ConsumeRaw(context.Background(), client.New("127.0.0.1"), srv, "Produced", 8, ConsumeOptions{})
	if !errors.Is(err, server.ErrServerClosed) {
		t.Fatalf("err = %v, want ErrServerClosed", err)
	}
}

// The forward open for tag HGC1 from Consume.pcapng, sent by a controller consuming a
// 468 byte produced tag from slot 1 at a 2ms RPI. Starts after the 24 byte encapsulation header.
// It names the tag alone in the connection path, the form for a tag without a CONNECTION_STATUS.
const capturedConsumeForwardOpen = "000000000000030000000000b2003c005402200624010a05000000000e004dc20e00c80397b8d9390000000040420f000248d0070000d649810901013404000000000000000091044847433101801000000208ae000000000000000000000000"

// The same request in the IO class form, for a tag starting with a CONNECTION_STATUS: the tag name is
// wrapped in class 0x69 instance 1 (20 69 24 01) and connection point 1 (2c 01).
// So the item length is 0x42 instead of 0x3c and the path size is 12 words instead of 9.
const ioClassConsumeForwardOpen = "000000000000030000000000b200" +
	"4200" + // unconnected data item length (capture: 3c00)
	"5402200624010a05000000000e004dc20e00c80397b8d9390000000040420f000248d0070000d64981" +
	"0c" + // connection path size in words (capture: 09)
	"0101" + // route: backplane, slot 1
	"34040000000000000000" + // electronic key
	"20692401" + // class 0x69 instance 1 (not in capture)
	"910448474331" + // "HGC1"
	"2c01" + // connection point 1 (not in capture)
	"01801000000208ae000000000000000000000000" // sockaddr item: port 2222

func TestConsumeForwardOpenBytes(t *testing.T) {
	for _, tc := range []struct {
		name    string
		ioClass bool
		want    string
	}{
		{"IO class path", true, ioClassConsumeForwardOpen},
		{"tag name path matches capture", false, capturedConsumeForwardOpen},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := client.New("192.168.20.21")
			client.VendorId = 0x03c8
			client.SerialNumber = 0x39d9b897
			path, err := eip.ParsePath("1,1")
			if err != nil {
				t.Fatal(err)
			}

			connPath, err := consumeConnectionPath(path, "HGC1", tc.ioClass)
			if err != nil {
				t.Fatal(err)
			}
			opts := ConsumeOptions{RPI: 2 * time.Millisecond, Size: 468}.withDefaults()
			fwd, err := newConsumeForwardOpen(client, 0xc24d000e, 0x000e, connPath, opts)
			if err != nil {
				t.Fatal(err)
			}
			items := []eip.CIPItem{
				{Header: eip.CIPItemHeader{ID: eip.CIPItem_Null}},
				fwd,
				newSockAddrItem(eip.CIPItem_SockAddrInfo_TO, eipUDPPort),
			}
			got, err := eip.SerializeItems(items)
			if err != nil {
				t.Fatal(err)
			}
			want, _ := hex.DecodeString(tc.want)
			if !bytes.Equal(*got, want) {
				t.Fatalf("forward open differs\n got % x\nwant % x", *got, want)
			}
		})
	}
}

func TestConsumeCodecSizes(t *testing.T) {
	check := func(name string, got int, err error, want int) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != want {
			t.Fatalf("%s: size %d, want %d", name, got, want)
		}
	}
	n, _, err := consumeCodec[int32]()
	check("DINT", n, err, 4)
	n, _, err = consumeCodec[[10]float32]()
	check("REAL[10]", n, err, 40)
	n, _, err = consumeCodec[consumeTestUDT]()
	check("UDT", n, err, 12) // 4 + 4 + 1 (bool) + 1 pad + 2, already a multiple of 4
	n, _, err = consumeCodec[struct {
		A int64
		B int8
	}]()
	check("UDT with LINT", n, err, 16) // padded to 8 byte alignment
	n, _, err = consumeCodec[[2]consumeTestUDT]()
	check("UDT[2]", n, err, 24) // each element is a whole 12 byte UDT
	n, _, err = consumeCodec[[3]struct{ A, B, C int8 }]()
	check("UDT of 3 SINTs [3]", n, err, 12) // each element padded from 3 to 4 bytes

	_, _, err = consumeCodec[[]int32]()
	if err == nil {
		t.Fatal("slice should be rejected: it has no fixed size")
	}
}

// a produced UDT that starts with CONNECTION_STATUS, like the test PLCs' TestProduce.
type consumeTestStatusUDT struct {
	Status lgxtypes.CONNECTION_STATUS
	D0     int32
	D1     int32
}

func TestConsumeCodecConnectionStatus(t *testing.T) {
	size, decode, err := consumeCodec[consumeTestStatusUDT]()
	if err != nil {
		t.Fatal(err)
	}
	if size != 12 {
		t.Fatalf("size %d, want 12", size)
	}

	cases := []struct {
		status       uint32
		run, faulted bool
	}{
		{0, false, false},
		{1, true, false},
		{2, false, true},
		{3, true, true},
		{0xFFFFFFFC, false, false}, // other bits of the hidden member are ignored
	}
	for _, c := range cases {
		b := binary.LittleEndian.AppendUint32(nil, c.status)
		b = binary.LittleEndian.AppendUint32(b, uint32(1234))
		b = binary.LittleEndian.AppendUint32(b, uint32(0xFFFFFB2E)) // -1234
		v, err := decode(b)
		if err != nil {
			t.Fatal(err)
		}
		want := consumeTestStatusUDT{lgxtypes.CONNECTION_STATUS{RunMode: c.run, ConnectionFaulted: c.faulted}, 1234, -1234}
		if v != want {
			t.Errorf("status 0x%08X: got %+v, want %+v", c.status, v, want)
		}

		// and it packs back to the same flag bits.
		buf := bytes.Buffer{}
		if _, err := eip.Pack(&buf, want); err != nil {
			t.Fatal(err)
		}
		if got := binary.LittleEndian.Uint32(buf.Bytes()); got != c.status&3 {
			t.Errorf("status 0x%08X packed to 0x%08X, want 0x%08X", c.status, got, c.status&3)
		}
	}
}

// fakeProducer is a minimal EtherNet/IP target for testing how Consume opens its connection.
// It answers RegisterSession, Forward Open, and Forward Close, and rejects consume forward opens
// whose connection path reject says to, the way a controller does when it doesn't like the path.
type fakeProducer struct {
	reject func(path []byte) bool

	mu     sync.Mutex
	opens  [][]byte // connection paths of every consume forward open, in order
	closes [][]byte // connection paths of every forward close
}

func startFakeProducer(t *testing.T, reject func(path []byte) bool) (*fakeProducer, string) {
	t.Helper()
	p := &fakeProducer{reject: reject}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go p.serve(conn)
		}
	}()
	return p, l.Addr().String()
}

func (p *fakeProducer) serve(conn net.Conn) {
	defer conn.Close()
	for {
		var hdr eip.EIPHeader
		if binary.Read(conn, binary.LittleEndian, &hdr) != nil {
			return
		}
		body := make([]byte, hdr.Length)
		if _, err := io.ReadFull(conn, body); err != nil {
			return
		}
		var reply []byte
		switch hdr.Command {
		case eip.CIPCommandRegisterSession:
			hdr.SessionHandle = 0x1234
			reply = body
		case eip.CIPCommandSendRRData:
			reply = p.rrData(body)
		default:
			return
		}
		hdr.Length = uint16(len(reply))
		hdr.Status = 0
		binary.Write(conn, binary.LittleEndian, hdr)
		conn.Write(reply)
	}
}

// rrData answers an unconnected request. body is the interface handle, timeout, and items.
func (p *fakeProducer) rrData(body []byte) []byte {
	items, err := eip.ReadItems(bytes.NewReader(body[6:]))
	if err != nil || len(items) < 2 {
		return nil
	}
	req := items[1].Data
	svc := eip.CIPService(req[0])
	msg := req[2+int(req[1])*2:] // skip the connection manager path

	ok := func(payload []byte) []byte { return fakeRRReply(svc, 0, 0, payload) }
	switch svc {
	case eip.CIPService_ForwardOpen, eip.CIPService_LargeForwardOpen:
		// priority, ticks, O->T ID, T->O ID, serial, vendor, originator serial, multiplier, O->T RPI
		const fixed = 1 + 1 + 4 + 4 + 2 + 2 + 4 + 4 + 4
		paramSize := 2
		if svc == eip.CIPService_LargeForwardOpen {
			paramSize = 4
		}
		trigger := msg[fixed+paramSize+4+paramSize]
		pathLen := int(msg[fixed+paramSize+4+paramSize+1]) * 2
		pathStart := fixed + paramSize + 4 + paramSize + 2
		path := append([]byte(nil), msg[pathStart:pathStart+pathLen]...)

		serial := msg[10:20] // serial, vendor, originator serial: echoed in the reply
		if trigger == 0x81 {
			p.mu.Lock()
			p.opens = append(p.opens, path)
			p.mu.Unlock()
			if p.reject != nil && p.reject(path) {
				// connection failure, extended status 0x0814, as a v35 CompactLogix answers
				return fakeRRReply(svc, eip.CIPStatus_ConnectionFailure, 0x0814, append(append([]byte(nil), serial...), 0, 0))
			}
		}
		r := binary.LittleEndian.AppendUint32(nil, 0x0B0B0B0B)   // O->T ID
		r = append(r, msg[6:10]...)                              // T->O ID as requested
		r = append(r, serial...)                                 // serial, vendor, originator serial
		r = append(r, msg[fixed-4:fixed]...)                     // O->T API = RPI
		r = append(r, msg[fixed+paramSize:fixed+paramSize+4]...) // T->O API = RPI
		r = append(r, 0, 0)                                      // application reply size, reserved
		return ok(r)

	case eip.CIPService_ForwardClose:
		pathLen := int(msg[10]) * 2
		p.mu.Lock()
		p.closes = append(p.closes, append([]byte(nil), msg[12:12+pathLen]...))
		p.mu.Unlock()
		return ok(append(append([]byte(nil), msg[2:10]...), 0, 0))
	}
	return fakeRRReply(svc, eip.CIPStatus_ServiceNotSupported, 0, nil)
}

func fakeRRReply(svc eip.CIPService, status eip.CIPStatus, ext uint16, payload []byte) []byte {
	data := []byte{byte(svc.AsResponse()), 0, byte(status), 0}
	if ext != 0 {
		data[3] = 1
		data = binary.LittleEndian.AppendUint16(data, ext)
	}
	data = append(data, payload...)

	b := make([]byte, 6) // interface handle and timeout
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint16(b, uint16(eip.CIPItem_Null))
	b = binary.LittleEndian.AppendUint16(b, 0)
	b = binary.LittleEndian.AppendUint16(b, uint16(eip.CIPItem_UnconnectedData))
	b = binary.LittleEndian.AppendUint16(b, uint16(len(data)))
	return append(b, data...)
}

func (p *fakeProducer) paths() (opens, closes [][]byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][]byte(nil), p.opens...), append([][]byte(nil), p.closes...)
}

func hasIOClass(path []byte) bool { return bytes.Contains(path, []byte{0x20, 0x69, 0x24, 0x01}) }

// fakeConsumeSetup connects a client to a fake producer, ready to consume from it.
func fakeConsumeSetup(t *testing.T, reject func([]byte) bool) (*fakeProducer, *server.Server, *client.Client, ConsumeOptions) {
	t.Helper()
	srv, _, _ := startLoopbackServer(t)
	prod, addr := startFakeProducer(t, reject)
	heartbeats, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { heartbeats.Close() })

	client := client.New(addr)
	client.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	client.SocketTimeout = 2 * time.Second
	if err := client.Connect(); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { client.Disconnect() })
	return prod, srv, client, ConsumeOptions{producerUDPAddr: heartbeats.LocalAddr().String()}
}

// checkOpenedWith checks the fake producer saw exactly one forward open, whether it named the tag
// through the IO class, and a forward close with the same path.
func checkOpenedWith(t *testing.T, prod *fakeProducer, ioClass bool) {
	t.Helper()
	opens, closes := prod.paths()
	if len(opens) != 1 || hasIOClass(opens[0]) != ioClass {
		t.Fatalf("forward opens % x, want one with ioClass=%v", opens, ioClass)
	}
	if len(closes) != 1 || !bytes.Equal(closes[0], opens[0]) {
		t.Fatalf("forward close path % x, want the path that opened: % x", closes, opens[0])
	}
}

type consumeTestPlainUDT struct {
	D0, D1 int32
	F0, F1 float32
}

// A tag starting with CONNECTION_STATUS is named through the IO class; any other tag by name alone.
// That's what both test PLCs accept, rejecting the other form with 0x0814.
func TestConsumePathFollowsConnectionStatus(t *testing.T) {
	t.Run("status", func(t *testing.T) {
		prod, srv, client, opts := fakeConsumeSetup(t, func(p []byte) bool { return !hasIOClass(p) })
		ctx, cancel := context.WithCancel(context.Background())
		sub, err := Consume[consumeTestStatusUDT](ctx, client, srv, "Produced", opts)
		if err != nil {
			t.Fatalf("consume: %v", err)
		}
		cancel()
		waitClosed(t, sub)
		checkOpenedWith(t, prod, true)
	})
	t.Run("no status", func(t *testing.T) {
		prod, srv, client, opts := fakeConsumeSetup(t, hasIOClass)
		ctx, cancel := context.WithCancel(context.Background())
		sub, err := Consume[consumeTestPlainUDT](ctx, client, srv, "Produced", opts)
		if err != nil {
			t.Fatalf("consume: %v", err)
		}
		cancel()
		waitClosed(t, sub)
		checkOpenedWith(t, prod, false)
	})
	t.Run("status as int32 with flag", func(t *testing.T) {
		prod, srv, client, opts := fakeConsumeSetup(t, func(p []byte) bool { return !hasIOClass(p) })
		opts.ConnectionStatus = true
		ctx, cancel := context.WithCancel(context.Background())
		sub, err := Consume[struct{ Status, D0, D1 int32 }](ctx, client, srv, "Produced", opts)
		if err != nil {
			t.Fatalf("consume: %v", err)
		}
		cancel()
		waitClosed(t, sub)
		checkOpenedWith(t, prod, true)
	})
	for _, status := range []bool{true, false} {
		t.Run(fmt.Sprintf("raw status=%v", status), func(t *testing.T) {
			prod, srv, client, opts := fakeConsumeSetup(t, nil)
			opts.ConnectionStatus = status
			ctx, cancel := context.WithCancel(context.Background())
			sub, err := ConsumeRaw(ctx, client, srv, "Produced", 8, opts)
			if err != nil {
				t.Fatalf("consume: %v", err)
			}
			cancel()
			waitClosed(t, sub)
			checkOpenedWith(t, prod, status)
		})
	}
}

func TestStartsWithConnectionStatus(t *testing.T) {
	cases := []struct {
		v    any
		want bool
	}{
		{consumeTestStatusUDT{}, true},
		{consumeTestPlainUDT{}, false},
		{struct {
			A int32
			S lgxtypes.CONNECTION_STATUS
		}{}, false}, // only the first member counts
		{struct{}{}, false},
		{int32(0), false},
		{[2]consumeTestStatusUDT{}, false},
	}
	for _, c := range cases {
		if got := startsWithConnectionStatus(reflect.TypeOf(c.v)); got != c.want {
			t.Errorf("%T: got %v, want %v", c.v, got, c.want)
		}
	}
}

// A rejected forward open isn't retried, and the error says what's likely wrong.
func TestConsumeWrongPathRejected(t *testing.T) {
	prod, srv, client, opts := fakeConsumeSetup(t, func([]byte) bool { return true })
	_, err := Consume[consumeTestPlainUDT](context.Background(), client, srv, "Produced", opts)
	if err == nil {
		t.Fatal("consume succeeded, want the forward open rejected")
	}
	var cipErr *eip.CIPError
	if !errors.As(err, &cipErr) || cipErr.Extended != 0x0814 {
		t.Fatalf("err = %v, want it to wrap the controller's CIPError with extended status 0x0814", err)
	}
	if !strings.Contains(err.Error(), "CONNECTION_STATUS") {
		t.Errorf("err = %v, want a hint about CONNECTION_STATUS", err)
	}
	if opens, _ := prod.paths(); len(opens) != 1 {
		t.Fatalf("got %d forward opens, want 1", len(opens))
	}
	if n := srv.ConsumerCount(); n != 0 {
		t.Fatalf("server still has %d consumers registered after the failed consume", n)
	}
}

// Arrays of UDTs decode element by element with Unpack, like Read does for a slice of structs,
// so packed BOOLs and padding inside each element come out right.
func TestConsumeCodecUDTArray(t *testing.T) {
	want := [2]consumeTestUDT{
		{A: 1, B: 1.5, C: true, D: -2},
		{A: 3, B: -4.25, C: false, D: 500},
	}
	b := append(packUDT(t, want[0]), packUDT(t, want[1])...)

	size, decode, err := consumeCodec[[2]consumeTestUDT]()
	if err != nil {
		t.Fatal(err)
	}
	if len(b) != size {
		t.Fatalf("packed %d bytes, codec size %d", len(b), size)
	}
	got, err := decode(b)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	// the same works for a UDT whose elements need padding at the end.
	type sints struct{ A, B, C int8 }
	_, decode3, err := consumeCodec[[2]sints]()
	if err != nil {
		t.Fatal(err)
	}
	got3, err := decode3([]byte{1, 2, 3, 0, 4, 5, 6, 0})
	if err != nil {
		t.Fatal(err)
	}
	if want3 := [2]sints{{1, 2, 3}, {4, 5, 6}}; got3 != want3 {
		t.Fatalf("got %+v, want %+v", got3, want3)
	}
}

// The connection parameters a consume sends must not change: point to point, scheduled, fixed size.
func TestConsumeConnParams(t *testing.T) {
	if got := consumeConnParams(14); got != 0x480E {
		t.Errorf("got 0x%04X, want 0x480E", got)
	}
}

// knownTestTag is TestProduce as the tag list describes it, with the status type under the given name.
func knownTestTag(statusType string) client.KnownTag {
	status := client.UDTDescriptor{Name: statusType, Members: make([]client.UDTMemberDescriptor, 1)}
	status.Info.SizeBytes = 4
	status.Members[0].Name = "RunMode"
	status.Members[0].Info.Type = uint16(eip.CIPTypeBOOL)

	udt := client.UDTDescriptor{Name: "TestProduce", Members: make([]client.UDTMemberDescriptor, 2)}
	udt.Info.SizeBytes = 8
	udt.Members[0].Name = "Status"
	udt.Members[0].Info.Type = 0x8F76
	udt.Members[0].UDT = &status
	udt.Members[1].Name = "D0"
	udt.Members[1].Info.Type = uint16(eip.CIPTypeDINT)
	udt.Members[1].Info.Offset = 4
	return client.KnownTag{Name: "Produced", Info: client.TagInfo{Type: 0x68, TypeInfo: 0x88}, UDT: &udt}
}

func TestConsumeKnownReceivesMaps(t *testing.T) {
	f := newConsumeFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sub, err := ConsumeKnown(ctx, f.client, f.consumer, knownTestTag("CONNECTION_STATUS"), f.opts)
	if err != nil {
		t.Fatal(err)
	}
	f.produce(t, sub.toID, 1, []byte{1, 0, 0, 0, 42, 0, 0, 0})
	want := map[string]any{"Status": map[string]any{"RunMode": true}, "D0": int32(42)}
	if got := recvValue(t, sub); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	cancel()
	waitClosed(t, sub)
}

func TestConsumeKnownPathFollowsConnectionStatus(t *testing.T) {
	plain := client.KnownTag{Name: "Produced", Info: client.TagInfo{Type: eip.CIPTypeDINT}}
	for _, tt := range []struct {
		name    string
		tag     client.KnownTag
		ioClass bool
	}{
		{"v35", knownTestTag("CONNECTION_STATUS"), true},
		{"v20", knownTestTag("CONNECTION_STATUS_STRUCT"), true},
		{"other UDT first", knownTestTag("SomethingElse"), false},
		{"atomic", plain, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prod, srv, c, opts := fakeConsumeSetup(t, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sub, err := ConsumeKnown(ctx, c, srv, tt.tag, opts)
			if err != nil {
				t.Fatal(err)
			}
			cancel()
			waitClosed(t, sub)
			checkOpenedWith(t, prod, tt.ioClass)
		})
	}
}

func TestConsumeKnownRefusesWhatCannotWork(t *testing.T) {
	program := knownTestTag("CONNECTION_STATUS")
	program.Parent = &client.KnownProgram{Name: "Main"}
	noType := knownTestTag("CONNECTION_STATUS")
	noType.UDT = nil
	noMemberType := knownTestTag("CONNECTION_STATUS")
	noMemberType.UDT.Members[0].UDT = nil
	for name, tag := range map[string]client.KnownTag{"program tag": program, "no type": noType, "no member type": noMemberType} {
		prod, srv, c, opts := fakeConsumeSetup(t, nil)
		if _, err := ConsumeKnown(context.Background(), c, srv, tag, opts); err == nil {
			t.Errorf("%s: no error", name)
		}
		if opens, _ := prod.paths(); len(opens) != 0 {
			t.Errorf("%s: still asked the controller", name)
		}
	}
}
