package gologix

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math/rand"
	"net"
	"reflect"
	"sync"
	"time"

	"github.com/danomagnum/gologix/lgxtypes"
)

// Consuming produced tags
//
// A Logix controller can "produce" a controller-scoped tag: any consumer that opens a
// class 1 connection to it gets the tag's data sent over UDP every RPI.
//
// The connection is opened with a Forward Open over the client's existing TCP session.
// The producer then sends the data from its UDP port 2222 to our UDP port 2222, tagged with
// the T->O connection ID we picked. Every consumed tag from every controller arrives on the
// same port, so the packets are received by a Server and routed to the right subscription
// by that connection ID. In the other direction we send a small heartbeat to the producer
// every HeartbeatRPI so it knows we are still listening.
//
//	srv := gologix.NewServer(gologix.NewRouter())
//	go srv.ListenAndServe()
//	defer srv.Close()
//
//	client := gologix.NewClient("192.168.1.10")
//	client.Connect()
//	defer client.Disconnect()
//
//	sub, err := gologix.Consume[MyUDT](ctx, client, srv, "MyProducedTag", gologix.ConsumeOptions{})
//	if err != nil { ... }
//	for v := range sub.C {
//		// a new value every time the producer sends new data
//	}
//	// sub.C is closed. sub.Err() says why.

// ErrConsumeTimeout is returned by Subscription.Err when the producer stopped sending data
// for longer than ConsumeOptions.Timeout.
var ErrConsumeTimeout = errors.New("gologix: consumed tag timed out waiting for data")

const (
	consumeRPIDefault       = 20 * time.Millisecond
	consumeHeartbeatDefault = time.Second
	consumeMinTimeout       = time.Second
	consumeMaxDataSize      = connSizeStandardMax - 2 // 2 bytes of the connection carry the CIP sequence count
	eipUDPPort              = 2222
)

// ConsumeOptions configures a consumed tag connection. The zero value is usable.
type ConsumeOptions struct {
	// RPI is how often the producer sends the tag's data. Default 20ms.
	RPI time.Duration

	// HeartbeatRPI is how often we send a heartbeat to the producer to keep the connection
	// open. Default 1s.
	HeartbeatRPI time.Duration

	// TimeoutMultiplier is the CIP connection timeout multiplier, as encoded in the forward open:
	// 0 = x4, 1 = x8, 2 = x16 ... 7 = x512. The producer drops the connection if it hasn't heard
	// a heartbeat for multiplier * HeartbeatRPI. Default 0 (x4).
	TimeoutMultiplier byte

	// Timeout is how long we wait without any data from the producer before ending the
	// subscription with ErrConsumeTimeout. Default is the timeout multiplier times RPI, but
	// at least 1 second so scheduling jitter on short RPIs doesn't end the subscription.
	Timeout time.Duration

	// Size overrides the data size (in bytes) requested in the forward open. The producer
	// rejects the connection unless this exactly matches the produced tag's size.
	// Consume[T] works this out from T, rounded up to the 4 byte (or 8 byte, with 64 bit members)
	// alignment Logix uses for UDTs, so it only needs setting when that guess is wrong.
	Size int

	// ConnectionStatus says the produced tag is a UDT whose first member is a CONNECTION_STATUS.
	// The controller only accepts a forward open whose connection path matches: such tags are named
	// through the produced/consumed tag object (class 0x69), other tags by name alone. The wrong
	// one is rejected with extended status 0x0814.
	//
	// Consume[T] sets it when T's first field is an lgxtypes.CONNECTION_STATUS, so it only needs
	// setting for ConsumeRaw, or for a T that holds the status as some other type.
	ConnectionStatus bool

	// overrides where heartbeats are sent. Only used by tests running everything on localhost.
	producerUDPAddr string
}

func (o ConsumeOptions) withDefaults() ConsumeOptions {
	if o.RPI <= 0 {
		o.RPI = consumeRPIDefault
	}
	if o.HeartbeatRPI <= 0 {
		o.HeartbeatRPI = consumeHeartbeatDefault
	}
	if o.TimeoutMultiplier > 7 {
		o.TimeoutMultiplier = 7
	}
	if o.Timeout <= 0 {
		o.Timeout = max(o.RPI*time.Duration(4<<o.TimeoutMultiplier), consumeMinTimeout)
	}
	return o
}

// ConsumedData is one packet of produced data, as delivered by ConsumeRaw.
type ConsumedData struct {
	// Seq is the producer's CIP sequence count. It changes every time the producer sends new data.
	Seq uint16
	// Data is the raw tag data, without the sequence count.
	Data []byte
	// Time is when the packet was received.
	Time time.Time
}

// Subscription is a running consumed tag connection.
//
// C receives a value every time the producer sends new data. It holds only the latest value:
// if you read slower than the producer sends, older values are dropped rather than queued.
//
// C is closed when the subscription ends. After that, Err says why: the context's error when it
// was cancelled, ErrConsumeTimeout when the producer stopped sending, or ErrServerClosed (or the
// server's error) when the server stopped.
type Subscription[T any] struct {
	C <-chan T

	done chan struct{}
	mu   sync.Mutex
	err  error

	// connection details, kept for logging and tests.
	toID   uint32
	otID   uint32
	serial uint16
}

// Err returns why the subscription ended, or nil while it is still running.
func (s *Subscription[T]) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Done is closed when the subscription has ended, at the same time as C.
func (s *Subscription[T]) Done() <-chan struct{} {
	return s.done
}

// ConsumeRaw opens a consumed tag connection for a produced tag of size bytes and delivers the raw
// data. Consume[T] is built on this; use it directly when you'd rather decode the bytes yourself.
// If the tag is a UDT starting with a CONNECTION_STATUS member, set opts.ConnectionStatus.
//
// The client must be able to connect (it is connected automatically if AutoConnect is set).
// The server must be serving, or about to be: ConsumeRaw waits for it to open its listeners.
// Cancel ctx to close the connection.
func ConsumeRaw(ctx context.Context, client *Client, srv *Server, tag string, size int, opts ConsumeOptions) (*Subscription[ConsumedData], error) {
	if opts.Size == 0 {
		opts.Size = size
	}
	return consume(ctx, client, srv, tag, opts, func(p ConsumedData) (ConsumedData, error) {
		return p, nil
	})
}

// Consume opens a consumed tag connection and decodes every packet of produced data into a T.
//
// T must match the produced tag's layout: a struct for a UDT (using the same rules as ReadPacked,
// so packed BOOLs work), or an atomic type or array for atomic tags.
//
// If the produced UDT starts with a CONNECTION_STATUS member, the controller expects a different
// connection path, so Consume has to know about it. Either make the first field of T an
// lgxtypes.CONNECTION_STATUS, which Consume detects, or, if T holds the status some other way (a
// plain int32, say), set opts.ConnectionStatus. Get this wrong and the controller rejects the
// connection with extended status 0x0814.
//
// See ConsumeRaw for how the client, server, and context are used.
func Consume[T any](ctx context.Context, client *Client, srv *Server, tag string, opts ConsumeOptions) (*Subscription[T], error) {
	size, decode, err := consumeCodec[T]()
	if err != nil {
		return nil, err
	}
	if opts.Size == 0 {
		opts.Size = size
	}
	opts.ConnectionStatus = opts.ConnectionStatus || startsWithConnectionStatus(reflect.TypeOf((*T)(nil)).Elem())
	return consume(ctx, client, srv, tag, opts, func(p ConsumedData) (T, error) {
		return decode(p.Data)
	})
}

// consumeCodec works out the wire size of T and how to decode it, using the same decoding as Read:
// Unpack for structs (so packed BOOLs and alignment match), and a little endian binary read for
// atomic types and arrays of them.
//
// Read never needs a size up front because the controller says how much data it sent. A forward
// open does, so the one thing here Read doesn't do is work out a struct's size the way Logix lays
// out a UDT.
func consumeCodec[T any]() (int, func([]byte) (T, error), error) {
	var zero T
	t := reflect.TypeOf(zero)
	if t == nil {
		return 0, nil, fmt.Errorf("can't consume into an interface type")
	}

	switch {
	case t.Kind() == reflect.Struct:
		n, err := udtSize(t)
		if err != nil {
			return 0, nil, err
		}
		decode := func(b []byte) (T, error) {
			var v T
			_, err := Unpack(bytes.NewReader(b), &v)
			return v, err
		}
		return n, decode, nil

	case t.Kind() == reflect.Array && t.Elem().Kind() == reflect.Struct:
		// an array of UDTs is each element laid out as a UDT, one after the other.
		elemSize, err := udtSize(t.Elem())
		if err != nil {
			return 0, nil, err
		}
		decode := func(b []byte) (T, error) {
			var v T
			arr := reflect.ValueOf(&v).Elem()
			for i := 0; i < arr.Len(); i++ {
				_, err := Unpack(bytes.NewReader(b[i*elemSize:(i+1)*elemSize]), arr.Index(i).Addr().Interface())
				if err != nil {
					return v, fmt.Errorf("element %d: %w", i, err)
				}
			}
			return v, nil
		}
		return t.Len() * elemSize, decode, nil
	}

	n := binary.Size(zero)
	if n <= 0 {
		return 0, nil, fmt.Errorf("can't consume into %v: it has no fixed size", t)
	}
	decode := func(b []byte) (T, error) {
		var v T
		err := binary.Read(bytes.NewReader(b), binary.LittleEndian, &v)
		return v, err
	}
	return n, decode, nil
}

// startsWithConnectionStatus reports whether t is a struct whose first field is a CONNECTION_STATUS.
func startsWithConnectionStatus(t reflect.Type) bool {
	return t.Kind() == reflect.Struct && t.NumField() > 0 &&
		t.Field(0).Type == reflect.TypeOf(lgxtypes.CONNECTION_STATUS{})
}

// udtSize is the size of struct type t when it's laid out as a Logix UDT: what Pack writes for it,
// padded out to the UDT's alignment, which is at least 4 bytes.
func udtSize(t reflect.Type) (int, error) {
	n, err := Pack(&bytes.Buffer{}, reflect.Zero(t).Interface())
	if err != nil {
		return 0, fmt.Errorf("can't work out the size of %v: %w", t, err)
	}
	align := max(cipPack{}.Align(t), 4)
	if rem := n % align; rem != 0 {
		n += align - rem
	}
	return n, nil
}

func consume[T any](ctx context.Context, client *Client, srv *Server, tag string, opts ConsumeOptions, decode func(ConsumedData) (T, error)) (*Subscription[T], error) {
	if client == nil {
		return nil, fmt.Errorf("consume %s: nil client", tag)
	}
	if srv == nil {
		return nil, fmt.Errorf("consume %s: nil server", tag)
	}
	opts = opts.withDefaults()
	if opts.Size <= 0 || opts.Size > consumeMaxDataSize {
		return nil, fmt.Errorf("consume %s: size %d out of range (1 to %d bytes)", tag, opts.Size, consumeMaxDataSize)
	}

	err := srv.waitReady(ctx)
	if err != nil {
		return nil, fmt.Errorf("consume %s: server not serving: %w", tag, err)
	}
	err = client.checkConnection()
	if err != nil {
		return nil, fmt.Errorf("consume %s: %w", tag, err)
	}

	producer, err := consumeProducerAddr(client, opts)
	if err != nil {
		return nil, fmt.Errorf("consume %s: %w", tag, err)
	}

	// register before the forward open so we don't miss the first packets.
	c := &consumer{
		in:   make(chan consumedPacket, 16),
		stop: make(chan error, 1),
	}
	toID := srv.registerConsumer(c)

	otID, serial, connPath, err := consumeOpen(ctx, client, toID, tag, opts)
	if err != nil {
		srv.unregisterConsumer(toID)
		return nil, fmt.Errorf("consume %s: %w", tag, err)
	}

	out := make(chan T, 1)
	sub := &Subscription[T]{
		C:      out,
		done:   make(chan struct{}),
		toID:   toID,
		otID:   otID,
		serial: serial,
	}
	client.Logger.Info("consuming tag", "tag", tag, "rpi", opts.RPI, "size", opts.Size, "toID", toID, "otID", otID)

	r := consumeRunner[T]{
		ctx:      ctx,
		client:   client,
		srv:      srv,
		tag:      tag,
		opts:     opts,
		c:        c,
		sub:      sub,
		out:      out,
		decode:   decode,
		producer: producer,
		connPath: connPath,
	}
	go r.run()
	return sub, nil
}

// consumeOpen sends the forward open for a consumed tag. It returns the producer's O->T connection
// ID, and the serial number and path of the forward open, which the forward close has to repeat.
func consumeOpen(ctx context.Context, client *Client, toID uint32, tag string, opts ConsumeOptions) (otID uint32, serial uint16, connPath []byte, err error) {
	connPath, err = consumeConnectionPath(client.Controller.Path, tag, opts.ConnectionStatus)
	if err != nil {
		return 0, 0, nil, err
	}
	serial = uint16(client.sequenceNumber.Add(1))
	fwd, err := newConsumeForwardOpen(client, toID, serial, connPath, opts)
	if err != nil {
		return 0, 0, nil, err
	}
	otID, err = client.consumeForwardOpen(ctx, fwd)
	if err != nil {
		var cipErr *CIPError
		if errors.As(err, &cipErr) && cipErr.Extended == 0x0814 {
			if opts.ConnectionStatus {
				return 0, 0, nil, fmt.Errorf("forward open failed: %w (the tag may not start with a CONNECTION_STATUS member)", err)
			}
			return 0, 0, nil, fmt.Errorf("forward open failed: %w (if the tag starts with a CONNECTION_STATUS member, it has to be consumed with one)", err)
		}
		return 0, 0, nil, fmt.Errorf("forward open failed: %w", err)
	}
	return otID, serial, connPath, nil
}

// consumeConnectionPath builds the forward open connection path for a produced tag. With ioClass,
// for a tag whose UDT starts with a CONNECTION_STATUS member:
//
//	route to the controller          e.g. 01 00 (backplane, slot 0)
//	electronic key                   34 04 + 8 zero bytes: matches any device
//	class 0x69, instance 1           the controller's produced/consumed tag object
//	tag name                         91 <len> <name> [pad]
//	connection point 1               2C 01
//
// Without ioClass, for any other tag, it leaves out the class 0x69 and connection point segments,
// naming the tag alone. The controller rejects the wrong form with extended status 0x0814.
func consumeConnectionPath(route *bytes.Buffer, tag string, ioClass bool) ([]byte, error) {
	sym, err := marshalIOIPart(tag)
	if err != nil {
		return nil, fmt.Errorf("bad tag name: %w", err)
	}

	segments := []any{}
	if route != nil {
		segments = append(segments, route)
	}
	segments = append(segments, CIPElectronicKey{}) // all zeros: matches any device
	if ioClass {
		segments = append(segments, CipObject_IOClass, CIPInstance(1), sym, CIPConnectionPoint(1))
	} else {
		segments = append(segments, sym)
	}

	path, err := Serialize(segments...)
	if err != nil {
		return nil, fmt.Errorf("couldn't build path: %w", err)
	}
	return path.Bytes(), nil
}

func consumeProducerAddr(client *Client, opts ConsumeOptions) (*net.UDPAddr, error) {
	addr := opts.producerUDPAddr
	if addr == "" {
		addr = net.JoinHostPort(client.Controller.IpAddress, fmt.Sprint(eipUDPPort))
	}
	a, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("can't resolve producer address %s: %w", addr, err)
	}
	return a, nil
}

// network connection parameters for a standard forward open
func consumeConnParams(size int) uint16 {
	const (
		fixedSize      = 0 << 9
		priorityHigh   = 2 << 10 // "scheduled"
		pointToPoint   = 2 << 13
		redundantOwner = 0 << 15
	)
	return uint16(redundantOwner | pointToPoint | priorityHigh | fixedSize | size)
}

// newConsumeForwardOpen builds the forward open request for a consumed tag. It matches what a
// Logix controller sends when it consumes a tag: point to point both ways, the producer sending
// size bytes of data (plus a sequence count) every RPI, and us sending just a sequence count as a
// heartbeat every HeartbeatRPI.
func newConsumeForwardOpen(client *Client, toID uint32, serial uint16, connPath []byte, opts ConsumeOptions) (CIPItem, error) {
	item := CIPItem{Header: cipItemHeader{ID: cipItem_UnconnectedData}}

	var msg cipForwardOpen[uint16]
	msg.Service = CIPService_ForwardOpen
	msg.PathSize = 0x02
	msg.ClassType = cipClass_8bit
	msg.Class = byte(CipObject_ConnectionManager)
	msg.InstanceType = cipInstance_8bit
	msg.Instance = 0x01
	msg.Priority = 0x0A
	msg.TimeoutTicks = 0x05
	msg.OTConnectionID = 0 // chosen by the producer
	msg.TOConnectionID = toID
	msg.ConnectionSerialNumber = serial
	msg.VendorID = client.VendorId
	msg.OriginatorSerialNumber = client.SerialNumber
	msg.Multiplier = uint32(opts.TimeoutMultiplier)
	msg.OtRpi = uint32(opts.HeartbeatRPI / time.Microsecond)
	msg.OTNetworkConnParams = consumeConnParams(2) // heartbeat is just the sequence count
	msg.ToRpi = uint32(opts.RPI / time.Microsecond)
	msg.TONetworkConnParams = consumeConnParams(opts.Size + 2)
	msg.TransportTrigger = 0x81 // class 1, cyclic
	msg.ConnPathSize = byte(len(connPath) / 2)

	err := item.Serialize(msg)
	if err != nil {
		return item, fmt.Errorf("error serializing forward open: %w", err)
	}
	_, err = item.Write(connPath)
	if err != nil {
		return item, fmt.Errorf("error serializing forward open path: %w", err)
	}
	return item, nil
}

// sockaddr info item telling the producer to send to port 2222. Its fields are big endian.
func newSockAddrItem(id CIPItemID, port uint16) CIPItem {
	item := CIPItem{Header: cipItemHeader{ID: id}}
	b := make([]byte, 16)
	binary.BigEndian.PutUint16(b[0:], 2) // AF_INET
	binary.BigEndian.PutUint16(b[2:], port)
	// address and zero padding stay 0: the producer uses the address we sent the request from.
	item.Write(b)
	return item
}

// consumeForwardOpen sends the forward open and returns the O->T connection ID the producer
// picked, which our heartbeats have to carry.
func (client *Client) consumeForwardOpen(ctx context.Context, fwd CIPItem) (uint32, error) {
	items := []CIPItem{
		{Header: cipItemHeader{ID: cipItem_Null}},
		fwd,
		newSockAddrItem(cipItem_SockAddrInfo_TO, eipUDPPort),
	}
	itemData, err := serializeItems(items)
	if err != nil {
		return 0, err
	}
	header, data, err := client.send_recv_data(ctx, cipCommandSendRRData, itemData)
	if err != nil {
		return 0, err
	}
	resp, err := client.parseResponse(&header, data)
	if err != nil {
		return 0, err
	}
	reply := msgCipForwardOpenReply{}
	err = resp[1].DeSerialize(&reply)
	if err != nil {
		return 0, fmt.Errorf("error deserializing forward open reply: %w", err)
	}
	return reply.OtNetworkConnectionId, nil
}

// consumeForwardClose closes a consumed tag connection.
func (client *Client) consumeForwardClose(ctx context.Context, serial uint16, connPath []byte) error {
	items := make([]CIPItem, 2)
	items[0] = CIPItem{Header: cipItemHeader{ID: cipItem_Null}}
	items[1] = CIPItem{Header: cipItemHeader{ID: cipItem_UnconnectedData}}

	msg := msgCipUnRegister{
		Service:                CIPService_ForwardClose,
		CipPathSize:            0x02,
		ClassType:              cipClass_8bit,
		Class:                  byte(CipObject_ConnectionManager),
		InstanceType:           cipInstance_8bit,
		Instance:               0x01,
		Priority:               0x0A,
		TimeoutTicks:           0x05,
		ConnectionSerialNumber: serial,
		VendorID:               client.VendorId,
		OriginatorSerialNumber: client.SerialNumber,
		PathSize:               byte(len(connPath) / 2),
	}
	err := items[1].Serialize(msg)
	if err != nil {
		return err
	}
	items[1].Write(connPath)

	itemData, err := serializeItems(items)
	if err != nil {
		return err
	}
	header, data, err := client.send_recv_data(ctx, cipCommandSendRRData, itemData)
	if err != nil {
		return err
	}
	_, err = client.parseResponse(&header, data)
	return err
}

// consumedPacket is a UDP packet the server routed to a consumer.
type consumedPacket struct {
	seq  uint32 // sequence address item's sequence number
	data []byte // connected data item: 2 byte CIP sequence count, then the tag data
	from net.Addr
}

// consumer is the server's handle on one subscription.
type consumer struct {
	in   chan consumedPacket
	stop chan error
}

// deliver hands a packet to the subscription without ever blocking the server's UDP loop.
func (c *consumer) deliver(p consumedPacket) {
	select {
	case c.in <- p:
	default: // subscription is behind; it only wants the newest data anyway.
	}
}

func (srv *Server) registerConsumer(c *consumer) uint32 {
	srv.lazyInit()
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	for {
		id := rand.Uint32()
		if id == 0 {
			continue
		}
		if _, taken := srv.consumers[id]; taken {
			continue
		}
		srv.consumers[id] = c
		return id
	}
}

func (srv *Server) unregisterConsumer(id uint32) {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	delete(srv.consumers, id)
}

func (srv *Server) getConsumer(id uint32) *consumer {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	return srv.consumers[id]
}

// endConsumers ends every subscription with err. Called when the server stops.
func (srv *Server) endConsumers(err error) {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	for id, c := range srv.consumers {
		select {
		case c.stop <- err:
		default:
		}
		delete(srv.consumers, id)
	}
}

type consumeRunner[T any] struct {
	ctx      context.Context
	client   *Client
	srv      *Server
	tag      string
	opts     ConsumeOptions
	c        *consumer
	sub      *Subscription[T]
	out      chan T
	decode   func(ConsumedData) (T, error)
	producer *net.UDPAddr
	connPath []byte
}

func (r *consumeRunner[T]) run() {
	reason := r.loop()

	r.srv.unregisterConsumer(r.sub.toID)

	// Tell the producer we're done so it frees the connection now instead of waiting to time it out.
	// The connection itself is UDP, so the client's TCP session may have dropped while we were
	// consuming. If it has, skip this: the producer will time the connection out on its own.
	if r.client.Connected() {
		ctx, cancel := context.WithTimeout(context.Background(), r.client.SocketTimeout)
		err := r.client.consumeForwardClose(ctx, r.sub.serial, r.connPath)
		cancel()
		if err != nil {
			r.client.Logger.Debug("forward close of consumed tag failed", "tag", r.tag, "error", err)
		}
	}

	r.sub.mu.Lock()
	r.sub.err = reason
	r.sub.mu.Unlock()
	close(r.out)
	close(r.sub.done)
	r.client.Logger.Info("stopped consuming tag", "tag", r.tag, "reason", reason)
}

// loop runs the subscription until it ends and returns why.
func (r *consumeRunner[T]) loop() error {
	heartbeat := time.NewTicker(r.opts.HeartbeatRPI)
	defer heartbeat.Stop()
	timeout := time.NewTimer(r.opts.Timeout)
	defer timeout.Stop()

	hbSeq := uint32(0)
	r.sendHeartbeat(hbSeq)

	var lastSeq uint16
	haveData := false

	for {
		select {
		case <-r.ctx.Done():
			return r.ctx.Err()

		case err := <-r.c.stop:
			return err

		case <-timeout.C:
			return ErrConsumeTimeout

		case <-heartbeat.C:
			hbSeq++
			r.sendHeartbeat(hbSeq)

		case p := <-r.c.in:
			if len(p.data) < 2 {
				r.client.Logger.Debug("consumed tag packet too short", "tag", r.tag, "len", len(p.data))
				continue
			}
			// the producer is alive, even if this packet has nothing new.
			if !timeout.Stop() {
				select {
				case <-timeout.C:
				default:
				}
			}
			timeout.Reset(r.opts.Timeout)

			seq := binary.LittleEndian.Uint16(p.data)
			if haveData && seq == lastSeq {
				continue
			}
			data := p.data[2:]
			if len(data) != r.opts.Size {
				r.client.Logger.Debug("consumed tag packet has unexpected size", "tag", r.tag, "want", r.opts.Size, "got", len(data))
				continue
			}
			v, err := r.decode(ConsumedData{Seq: seq, Data: data, Time: time.Now()})
			if err != nil {
				r.client.Logger.Debug("couldn't decode consumed tag", "tag", r.tag, "error", err)
				continue
			}
			lastSeq = seq
			haveData = true
			r.publish(v)
		}
	}
}

// publish replaces whatever unread value is in the channel with v.
func (r *consumeRunner[T]) publish(v T) {
	select {
	case r.out <- v:
		return
	default:
	}
	select {
	case <-r.out:
	default:
	}
	select {
	case r.out <- v:
	default:
	}
}

func (r *consumeRunner[T]) sendHeartbeat(seq uint32) {
	b := consumeHeartbeat(r.sub.otID, seq)
	_, err := r.srv.UDPListener.WriteTo(b, r.producer)
	if err != nil {
		// UDP is fire and forget. If heartbeats keep failing the producer drops the connection
		// and we'll see that as a timeout.
		r.client.Logger.Debug("couldn't send consumed tag heartbeat", "tag", r.tag, "error", err)
	}
}

// consumeHeartbeat builds the O->T packet: a sequence address item and a connected data item
// holding only the 16 bit sequence count.
func consumeHeartbeat(otID, seq uint32) []byte {
	b := make([]byte, 0, 20)
	b = binary.LittleEndian.AppendUint16(b, 2) // item count
	b = binary.LittleEndian.AppendUint16(b, uint16(cipItem_SequenceAddress))
	b = binary.LittleEndian.AppendUint16(b, 8)
	b = binary.LittleEndian.AppendUint32(b, otID)
	b = binary.LittleEndian.AppendUint32(b, seq)
	b = binary.LittleEndian.AppendUint16(b, uint16(cipItem_ConnectedData))
	b = binary.LittleEndian.AppendUint16(b, 2)
	b = binary.LittleEndian.AppendUint16(b, uint16(seq))
	return b
}
