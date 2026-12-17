package gologix

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net"
	"testing"
	"time"

	"github.com/danomagnum/gologix/lgxtypes"
)

type consumeTestUDT struct {
	A int32
	B float32
	C bool
	D int16
}

// startLoopbackServer serves srv on ephemeral loopback ports and returns them.
func startLoopbackServer(t *testing.T) (*Server, *net.TCPAddr, *net.UDPAddr) {
	t.Helper()
	srv := NewServer(NewRouter())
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
	consumer    *Server
	consumerUDP *net.UDPAddr
	producer    *Server
	producerUDP *net.UDPConn // stands in for the producing controller's port 2222
	client      *Client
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

	f.client = NewClient(prodTCP.String())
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
	b = binary.LittleEndian.AppendUint16(b, uint16(cipItem_SequenceAddress))
	b = binary.LittleEndian.AppendUint16(b, 8)
	b = binary.LittleEndian.AppendUint32(b, toID)
	b = binary.LittleEndian.AppendUint32(b, uint32(cipSeq))
	b = binary.LittleEndian.AppendUint16(b, uint16(cipItem_ConnectedData))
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
	_, err := Pack(&buf, v)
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

func producerHasConnection(srv *Server, serial uint16) bool {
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
	if f.consumer.getConsumer(sub.toID) != nil {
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
	if !errors.Is(sub.Err(), ErrServerClosed) {
		t.Fatalf("Err() = %v, want ErrServerClosed", sub.Err())
	}
}

func TestConsumeWaitsForServer(t *testing.T) {
	srv := NewServer(NewRouter())
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := ConsumeRaw(ctx, NewClient("127.0.0.1"), srv, "Produced", 8, ConsumeOptions{})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want context.DeadlineExceeded from waiting on a server that isn't serving", err)
	}

	srv.Close()
	_, err = ConsumeRaw(context.Background(), NewClient("127.0.0.1"), srv, "Produced", 8, ConsumeOptions{})
	if !errors.Is(err, ErrServerClosed) {
		t.Fatalf("err = %v, want ErrServerClosed", err)
	}
}

// The forward open for tag HGC1 from Consume.pcapng, sent by a controller consuming a
// 468 byte produced tag from slot 1 at a 2ms RPI. Starts after the 24 byte encapsulation header.
//
// We send the same request except for the connection path. The capture names the tag alone
// (91 04 "HGC1"); we wrap it in class 0x69 instance 1 (20 69 24 01) and connection point 1 (2c 01),
// which a v35 CompactLogix requires. So the item length is 0x42 instead of 0x3c and the path
// size is 12 words instead of 9.
const capturedConsumeForwardOpen = "000000000000030000000000b200" +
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
	client := NewClient("192.168.20.21")
	client.VendorId = 0x03c8
	client.SerialNumber = 0x39d9b897
	path, err := ParsePath("1,1")
	if err != nil {
		t.Fatal(err)
	}

	connPath, err := consumeConnectionPath(path, "HGC1")
	if err != nil {
		t.Fatal(err)
	}
	opts := ConsumeOptions{RPI: 2 * time.Millisecond, Size: 468}.withDefaults()
	fwd, err := newConsumeForwardOpen(client, 0xc24d000e, 0x000e, connPath, opts)
	if err != nil {
		t.Fatal(err)
	}
	items := []CIPItem{
		{Header: cipItemHeader{ID: cipItem_Null}},
		fwd,
		newSockAddrItem(cipItem_SockAddrInfo_TO, eipUDPPort),
	}
	got, err := serializeItems(items)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := hex.DecodeString(capturedConsumeForwardOpen)
	if !bytes.Equal(*got, want) {
		t.Fatalf("forward open differs from capture\n got % x\nwant % x", *got, want)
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
		if _, err := Pack(&buf, want); err != nil {
			t.Fatal(err)
		}
		if got := binary.LittleEndian.Uint32(buf.Bytes()); got != c.status&3 {
			t.Errorf("status 0x%08X packed to 0x%08X, want 0x%08X", c.status, got, c.status&3)
		}
	}
}
