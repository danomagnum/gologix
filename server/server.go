package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/danomagnum/gologix/eip"
)

// use New() to get a new server object that is properly initialized.
//
// This is the main server object for handling incoming EIP messages.
// After setting up the server use the Serve() method to listen on the appropriate TCP and UDP ports
type Server struct {
	TCPListener net.Listener
	UDPListener net.PacketConn
	ConnMgr     serverConnectionManager
	Router      *PathRouter
	Attributes  map[eip.CIPAttribute]any
	Logger      *slog.Logger

	// lifecycle. ready is closed once Serve has its listeners; closed is closed by Close().
	initOnce  sync.Once
	readyOnce sync.Once
	closeOnce sync.Once
	ready     chan struct{}
	closed    chan struct{}

	// consumed-tag subscriptions, keyed by the T->O connection ID we assigned in the forward open.
	consumersMu sync.Mutex
	consumers   map[uint32]*Consumer
}

// ErrServerClosed is returned by Serve and ListenAndServe after a call to Close,
// and by Subscription.Err for consumes that ended because the server closed.
var ErrServerClosed = errors.New("gologix: server closed")

// lazyInit sets up the fields that must exist before Serve, Close, or Consume touch them.
// It lets a Server built as a struct literal (instead of with New) still work.
func (srv *Server) lazyInit() {
	srv.initOnce.Do(func() {
		srv.ready = make(chan struct{})
		srv.closed = make(chan struct{})
		srv.consumers = make(map[uint32]*Consumer)
	})
}

// Close stops the server. Serve and ListenAndServe return ErrServerClosed, and any
// running consumes end with ErrServerClosed. Calling Close more than once is safe.
func (srv *Server) Close() error {
	srv.lazyInit()
	srv.closeOnce.Do(func() { close(srv.closed) })
	return nil
}

// waitReady blocks until Serve has its listeners open, the server is closed, or ctx is done.
func (srv *Server) WaitReady(ctx context.Context) error {
	srv.lazyInit()
	select {
	case <-srv.ready:
	case <-srv.closed:
		return ErrServerClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-srv.closed:
		return ErrServerClosed
	default:
		return nil
	}
}

// an instance of serverTCPHandler will be created for every incoming connection to the EIP tcp port.
// it handles receiving messages, figuring out what kind they are, and using the associated server's ConnMgr and Router to
// dispatch the appropriate code
type serverTCPHandler struct {
	conn           net.Conn
	server         *Server
	handle         uint32
	options        uint32
	context        uint64
	OTConnectionID uint32
	TOConnectionID uint32

	UnitDataSequencer uint16
}

// New sets up a server for handling incoming EIP messages according to PathRouter r.
// After setting up the server use the Serve() method to listen on the appropriate TCP and UDP ports.
func New(r *PathRouter) *Server {
	srv := Server{}
	srv.lazyInit()
	srv.Logger = slog.Default()
	srv.ConnMgr.Init(srv.Logger)
	srv.Router = r
	srv.Attributes = make(map[eip.CIPAttribute]any)
	srv.Attributes[1] = int16(0x1776) // vendor ID
	srv.Attributes[2] = int16(0x000E) // device type
	srv.Attributes[3] = int16(0x0001) // Product Code
	srv.Attributes[4] = int16(0x1412) // Revision
	srv.Attributes[5] = int16(0x3060) // Status
	srv.Attributes[6] = rand.Uint32() // Serial
	srv.Attributes[7] = "Gologix"     // Product Name
	return &srv
}

// Start listening on the TCP and UDP ports associated with the Ethernet/IP protocol.
// these are 44818 and 2222 respectively
// to use a non-standard port, use Serve() instead
func (srv *Server) ListenAndServe() error {
	TCPListener, err := net.Listen("tcp", "0.0.0.0:44818")
	if err != nil {
		return fmt.Errorf("couldn't open tcp listener. %w", err)
	}

	UDPListener, err := net.ListenPacket("udp", "0.0.0.0:2222")
	if err != nil {
		TCPListener.Close()
		return fmt.Errorf("couldn't open udp listener. %v", err)
	}
	return srv.Serve(TCPListener, UDPListener)
}

// Serve starts the server using the provided TCP and UDP listeners.
// use this instead of ListenAndServe() to use non-standard ports
// Note that for now, the server takes ownership of the provided listeners and will close them when Serve() returns.
func (srv *Server) Serve(tcpListener net.Listener, udpListener net.PacketConn) error {
	srv.lazyInit()
	srv.ConnMgr.Init(srv.Logger)

	var err error
	srv.TCPListener = tcpListener
	srv.Logger.Info("Listening on TCP", "address", tcpListener.Addr().String())

	srv.UDPListener = udpListener
	srv.Logger.Info("Listening on UDP", "address", udpListener.LocalAddr().String())

	// we'll start two server goroutines and then wait for either of them to error out on the error channel.
	// buffered so the second goroutine to exit doesn't block forever.
	errCh := make(chan error, 2)

	go func() {
		err := srv.serveUDP()
		if err != nil {
			errCh <- fmt.Errorf("problem serving UDP. %w", err)
		}
	}()

	go func() {
		err := srv.serveTCP()
		if err != nil {
			errCh <- fmt.Errorf("problem serving TCP. %w", err)
		}
	}()

	// listeners are set; consumes waiting on the server can go ahead now.
	srv.readyOnce.Do(func() { close(srv.ready) })

	// we will wait for Close() or for one of the serve goroutines to let us know they crashed.
	// then we'll close them both and check for errors, combining them all together and returning it.
	select {
	case err = <-errCh:
	case <-srv.closed:
		srv.TCPListener.Close()
		srv.UDPListener.Close()
		srv.endConsumers(ErrServerClosed)
		return ErrServerClosed
	}
	errs := []error{err}
	if err := srv.TCPListener.Close(); err != nil {
		errs = append(errs, fmt.Errorf("err on tcp close: %w", err))
	}
	if err := srv.UDPListener.Close(); err != nil {
		errs = append(errs, fmt.Errorf("err on udp close: %w", err))
	}
	final_err := errors.Join(errs...)
	srv.endConsumers(final_err)

	return final_err

}

// this will listen on the EIP tcp port and kick off a serverTCPHandler for each connection
func (srv *Server) serveTCP() error {
	for {
		conn, err := srv.TCPListener.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			srv.Logger.Error("problem with tcp accept", "error", err)
			continue
		}
		// create a new handler and kick off its serve method to handle the connection
		h := serverTCPHandler{conn: conn, server: srv}
		go func() {
			defer func() {
				if r := recover(); r != nil {
					srv.Logger.Error("recovered from panic handling a connection", "address", h.conn.RemoteAddr().String(), "panic", r)
					h.conn.Close()
				}
			}()
			err := h.serve(srv)
			if err != nil {
				srv.Logger.Warn("Error on connection", "address", h.conn.RemoteAddr().String(), "err", err)
			}
		}()
	}
}

type cipIOSeqAccessData struct {
	ConnectionID  uint32
	SequenceCount uint32
}

// this listens on the eip udp port and handles incoming messages.
// for each message that comes it it figures out which connection it belongs to and
// dispatches it accordingly to the proper router endpoint.
// serveUDP runs the UDP loop, restarting it if a malformed packet makes it
// panic, so one bad packet cannot take the server down.
func (srv *Server) serveUDP() error {
	for {
		panicked, err := func() (panicked bool, err error) {
			defer func() {
				if r := recover(); r != nil {
					srv.Logger.Error("recovered from panic handling a UDP packet", "panic", r)
					panicked = true
				}
			}()
			return false, srv.serveUDPLoop()
		}()
		if !panicked {
			return err
		}
	}
}

func (srv *Server) serveUDPLoop() error {
	bufSize := 4096
	for {
		b := make([]byte, 4096)
		buf := bytes.NewBuffer(b)
		n, addr, err := srv.UDPListener.ReadFrom(b)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return err
			}
			srv.Logger.Debug("problem with udp accept", "error", err)
			continue
		}
		if n == 0 {
			srv.Logger.Debug("Read 0 bytes on udp listener.")
			continue
		}
		if n == bufSize {
			srv.Logger.Debug("udp buffer size not big enough!")
			continue
		}
		// we've read a packet on udp so we need to parse the eip data

		items, err := eip.ReadItems(buf)
		if err != nil {
			srv.Logger.Debug("problem reading udp items", "error", err)
			continue
		}
		if len(items) != 2 {
			srv.Logger.Debug("expected 2 items", "got", len(items))
			continue
		}
		if items[0].Header.ID == eip.CIPItem_SequenceAddress {
			// this is an IO message (output data from the controller to us as an "io adapter" in the hardware tree)
			io_info := cipIOSeqAccessData{}
			err := items[0].DeSerialize(&io_info)
			if err != nil {
				srv.Logger.Debug("problem reading sequence address info.")
				continue
			}
			// produced data for one of our consumed tags arrives on the T->O connection ID we picked.
			if c := srv.LookupConsumer(io_info.ConnectionID); c != nil {
				c.deliver(ConsumedPacket{Seq: io_info.SequenceCount, Data: items[1].Data, From: addr})
				continue
			}

			h, err := srv.ConnMgr.GetByOT(io_info.ConnectionID)
			if err != nil {
				srv.Logger.Debug("couldn't find handler to handle IO message", "connection", io_info.ConnectionID)
				continue
			}
			h.touch(time.Now())

			tp, err := srv.Router.ResolveIO(h.Path)
			if err != nil {
				srv.Logger.Debug("couldn't find IO handler for IO message", "connection", io_info.ConnectionID, "path", h.Path)
				continue
			}
			err = tp.IOWrite(items)
			if err != nil {
				srv.Logger.Debug("Problem writing IO to tag provider", "error", err)
				continue
			}

		}

	}
}

func (h *serverTCPHandler) serve(srv *Server) error {
	srv.Logger.Info("new connection", "remote addr", h.conn.RemoteAddr().String())
	// if this function ends, close and remove ourselves from the server's open connection list.
	defer func() {
		h.conn.Close()
	}()

	for {
		var eipHdr eip.EIPHeader
		err := binary.Read(h.conn, binary.LittleEndian, &eipHdr)
		if err != nil {
			return fmt.Errorf("problem reading eip header. %w", err)
		}
		h.context = eipHdr.Context
		h.server.Logger.Debug("New Context", "context", h.context)
		switch eipHdr.Command {
		case eip.CIPCommandRegisterSession:
			err = h.registerSession(eipHdr)
			if err != nil {
				return fmt.Errorf("problem with register session %w", err)
			}
		case eip.CIPCommandSendRRData:
			// this is things like forward opens
			err = h.sendRRData(eipHdr)
			if err != nil {
				return fmt.Errorf("problem with sendRRData %w", err)
			}
		case eip.CIPCommandSendUnitData:
			// this is things like writes and reads
			err = h.sendUnitData(eipHdr)
			if err != nil {
				return fmt.Errorf("problem with sendUnitData %w", err)
			}
		case eip.CIPCommandListServices:
			err = h.sendListServicesData(eipHdr)
			if err != nil {
				return fmt.Errorf("problem with sendListServices %w", err)
			}
		case eip.CIPCommandListIdentity:
			err = h.sendListIdentityReply(eipHdr)
			if err != nil {
				return fmt.Errorf("problem with sendListIdentity %w", err)
			}

		}
	}

}

func (h *serverTCPHandler) sendUnitData(hdr eip.EIPHeader) error {
	var interface_handle uint32
	var timeout uint16
	err := binary.Read(h.conn, binary.LittleEndian, &interface_handle)
	if err != nil {
		return fmt.Errorf("problem reading interface handle %w", err)
	}
	err = binary.Read(h.conn, binary.LittleEndian, &timeout)
	if err != nil {
		return fmt.Errorf("problem reading timeout %w", err)
	}
	items, err := eip.ReadItems(h.conn)
	if err != nil {
		return fmt.Errorf("problem reading items for rrData %w", err)
	}
	if len(items) != 2 {
		return fmt.Errorf("expected 2 items. got %v", len(items))
	}
	// item 0 is the connected data item
	if items[0].Header.ID != eip.CIPItem_ConnectionAddress {
		return fmt.Errorf("should have had a connected data item in position 0. got %v", items[0].Header.ID)
	}
	var connId uint32
	err = items[0].DeSerialize(&connId)
	if err != nil {
		return fmt.Errorf("problem deserializing connection ID %w", err)
	}

	err = items[1].DeSerialize(&h.UnitDataSequencer)
	if err != nil {
		return fmt.Errorf("problem deserializing unit data seq %w", err)
	}
	var service eip.CIPService
	err = items[1].DeSerialize(&service)
	if err != nil {
		return fmt.Errorf("problem deserializing service %w", err)
	}
	switch service {
	case eip.CIPService_Write:
		err = h.cipConnectedWrite(items)
		if err != nil {
			return fmt.Errorf("problem handling write. %w", err)
		}
	case eip.CIPService_FragRead:
		err = h.connectedRead(eip.CIPService_FragRead, items)
		if err != nil {
			return fmt.Errorf("problem handling frag read. %w", err)
		}
	case eip.CIPService_Read:
		err = h.connectedRead(eip.CIPService_Read, items)
		if err != nil {
			return fmt.Errorf("problem handling non-frag read. %w", err)
		}
	case eip.CIPService_MultipleService:
		err = h.connectedMulti(items)
		if err != nil {
			return fmt.Errorf("problem handling multi service. %w", err)
		}
	case eip.CIPService_GetAttributeSingle:
		err = h.connectedGetAttr(items)
		if err != nil {
			return fmt.Errorf("problem handling getAttrSingle %w", err)
		}
	case eip.CIPService_SetAttributeSingle:
		err = h.connectedSetAttr(items)
		if err != nil {
			return fmt.Errorf("problem handling setAttrSingle %w", err)
		}
	case eip.CIPService_GetAttributeAll:
		// pycomm3.LogixDriver.get_plc_name() and similar clients probe
		// Class 0x64 (Program Object) Instance 1 over the established
		// connection after Forward Open. Previously this fell through to
		// the silent default which left the client hanging until timeout.
		err = h.connectedGetAttributeAll(items)
		if err != nil {
			return fmt.Errorf("problem handling connected getAttributesAll %w", err)
		}
	case eip.CIPService_GetInstanceAttributeList:
		// CIP Symbol Object (Class 0x6B) Service 0x55 — every Logix client
		// that wants to enumerate tags by name lands here. FactoryTalk View
		// Tag Browser, pycomm3.LogixDriver tags discovery, and Studio 5000
		// "Get Tags from Controller" all rely on this service. We answer
		// with one Symbol Object instance per tag exposed by the active
		// TagProvider (provided it implements the TagLister interface).
		err = h.connectedSymbolList(items)
		if err != nil {
			return fmt.Errorf("problem handling connected symbol list %w", err)
		}
	default:
		// Any other service that lands here would have silently dropped
		// before, leaving strict CIP clients (FactoryTalk Linx, Studio
		// 5000, pycomm3) waiting forever for a reply. Send a formal CIP
		// error response so the client sees "alive but service not
		// supported" and can recover gracefully.
		h.server.Logger.Warn("connected: unsupported service", "service", service)
		return h.sendUnitDataErrorReply(service, eip.CIPStatus_ServiceNotSupported)
	}
	h.server.Logger.Debug("send unit data service requested", "service", service)
	return nil
}

// sendUnitDataErrorReply emits a CIP error response on an established
// connection (SendUnitData transport) so the client sees a formal status
// code instead of silence. Mirrors sendUnitDataReply but populates the
// non-zero CIPStatus required for error semantics.
func (h *serverTCPHandler) sendUnitDataErrorReply(s eip.CIPService, status eip.CIPStatus) error {
	items := make([]eip.CIPItem, 2)
	items[0] = eip.NewItem(eip.CIPItem_ConnectionAddress, h.TOConnectionID)
	items[1] = eip.NewItem(eip.CIPItem_ConnectedData, nil)
	resp := eip.MsgWriteResultHeader{
		SequenceCount: h.UnitDataSequencer,
		Service:       s.AsResponse(),
		Status:        status,
	}
	if err := items[1].Serialize(resp); err != nil {
		return fmt.Errorf("serialize connected error header: %w", err)
	}
	itemData, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("serialize connected error items: %w", err)
	}
	return h.send(eip.CIPCommandSendUnitData, itemData)
}

// connectedGetAttributeAll handles CIP Get_Attributes_All (service 0x01)
// arriving on an already established Class 3 connection. The Logix
// Program Object (Class 0x64) Instance 1 path is the one pycomm3 probes
// after Forward Open to learn the controller name; routing that through
// the same Identity attribute map we already expose keeps a single
// source of truth for the device's product name string.
func (h *serverTCPHandler) connectedGetAttributeAll(items []eip.CIPItem) error {
	items[1].Reset()
	item := items[1]

	if _, err := item.Uint16(); err != nil {
		return fmt.Errorf("connected GAA: read seq: %w", err)
	}
	if _, err := item.Byte(); err != nil {
		return fmt.Errorf("connected GAA: read service byte: %w", err)
	}
	pathSize, err := item.Byte()
	if err != nil {
		return fmt.Errorf("connected GAA: read path size: %w", err)
	}
	pathBytes := make([]byte, int(pathSize)*2)
	if err := item.DeSerialize(&pathBytes); err != nil {
		return fmt.Errorf("connected GAA: read path: %w", err)
	}

	class, instance, err := parseClassInstancePath(bytes.NewBuffer(pathBytes))
	if err != nil {
		h.server.Logger.Warn("connected GAA: malformed path", "bytes", pathBytes, "error", err)
		return h.sendUnitDataErrorReply(eip.CIPService_GetAttributeAll, eip.CIPStatus_PathSegmentError)
	}

	switch class {
	case eip.CipObject_Identity:
		if instance != 1 {
			return h.sendUnitDataErrorReply(eip.CIPService_GetAttributeAll, eip.CIPStatus_PathDestinationUnknown)
		}
		payload, err := buildIdentityGetAttributesAllResponse(h.server.Attributes)
		if err != nil {
			return fmt.Errorf("connected GAA identity: %w", err)
		}
		return h.sendUnitDataReplyWithPayload(eip.CIPService_GetAttributeAll, payload)

	case 0x64:
		if instance != 1 {
			return h.sendUnitDataErrorReply(eip.CIPService_GetAttributeAll, eip.CIPStatus_PathDestinationUnknown)
		}
		payload, err := buildProgramObjectGetAttributesAllResponse(h.server.Attributes)
		if err != nil {
			return fmt.Errorf("connected GAA program: %w", err)
		}
		return h.sendUnitDataReplyWithPayload(eip.CIPService_GetAttributeAll, payload)

	default:
		h.server.Logger.Warn("connected GAA: class not implemented", "class", class, "instance", instance)
		return h.sendUnitDataErrorReply(eip.CIPService_GetAttributeAll, eip.CIPStatus_PathDestinationUnknown)
	}
}

// connectedSymbolList handles CIP Symbol Object (Class 0x6B) service 0x55
// Get_Instance_Attribute_List on a Class 3 connection. This is the
// service every Logix client uses to enumerate tags by name (FactoryTalk
// View Tag Browser, pycomm3 .tags discovery, gologix ListAllTags). The
// request layout:
//
//	[seq u16] [service 0x55 byte] [path size u8]
//	[path bytes: 0x20 0x6b 0x24|0x25 <start_instance>]
//	[num_attrs u16] [attr u16] ...
//
// The reply is one {InstanceID u32, <requested attributes in order>} entry
// per tag, paged with PartialTransfer status - see symbolListReply.
func (h *serverTCPHandler) connectedSymbolList(items []eip.CIPItem) error {
	items[0].Reset()
	var connID uint32
	if err := items[0].DeSerialize(&connID); err != nil {
		return fmt.Errorf("symbol list: conn ID: %w", err)
	}
	conn, err := h.server.ConnMgr.GetByOT(connID)
	if err != nil {
		return fmt.Errorf("symbol list: conn lookup: %w", err)
	}

	items[1].Reset()
	item := items[1]
	if _, err := item.Uint16(); err != nil {
		return fmt.Errorf("symbol list: read seq: %w", err)
	}
	if _, err := item.Byte(); err != nil {
		return fmt.Errorf("symbol list: read service byte: %w", err)
	}
	req, err := readSymbolListRequest(&item)
	if err != nil {
		return err
	}
	payload, status := h.symbolListReply(req, conn.Path)
	return h.sendUnitDataStatusReply(eip.CIPService_GetInstanceAttributeList, status, payload)
}

// sendUnitDataReplyWithPayload is sendUnitDataReply with an additional
// raw payload appended after the standard write-result header. Used by
// the connected Get_Attributes_All handler to ship the Identity /
// Program Object attribute bytes back to the client.
func (h *serverTCPHandler) sendUnitDataReplyWithPayload(s eip.CIPService, payload []byte) error {
	return h.sendUnitDataStatusReply(s, eip.CIPStatus_OK, payload)
}

// sendUnitDataStatusReply is sendUnitDataReplyWithPayload with a general
// status, for replies such as PartialTransfer that carry both.
func (h *serverTCPHandler) sendUnitDataStatusReply(s eip.CIPService, status eip.CIPStatus, payload []byte) error {
	items := make([]eip.CIPItem, 2)
	items[0] = eip.NewItem(eip.CIPItem_ConnectionAddress, h.TOConnectionID)
	items[1] = eip.NewItem(eip.CIPItem_ConnectedData, nil)
	resp := eip.MsgWriteResultHeader{
		SequenceCount: h.UnitDataSequencer,
		Service:       s.AsResponse(),
		Status:        status,
	}
	if err := items[1].Serialize(resp); err != nil {
		return fmt.Errorf("serialize connected reply header: %w", err)
	}
	if err := items[1].Serialize(payload); err != nil {
		return fmt.Errorf("serialize connected reply payload: %w", err)
	}
	itemData, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("serialize connected reply items: %w", err)
	}
	return h.send(eip.CIPCommandSendUnitData, itemData)
}

func (h *serverTCPHandler) sendUnitDataReply(s eip.CIPService) error {
	items := make([]eip.CIPItem, 2)
	items[0] = eip.NewItem(eip.CIPItem_ConnectionAddress, h.TOConnectionID)
	items[1] = eip.NewItem(eip.CIPItem_ConnectedData, nil)
	resp := eip.MsgWriteResultHeader{
		SequenceCount: h.UnitDataSequencer,
		Service:       s.AsResponse(),
	}
	err := items[1].Serialize(resp)
	if err != nil {
		return fmt.Errorf("problem serializing write result header %w", err)
	}
	itemData, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("could not serialize items: %w", err)
	}
	return h.send(eip.CIPCommandSendUnitData, itemData)
}

func (h *serverTCPHandler) sendRRData(hdr eip.EIPHeader) error {
	var interface_handle uint32
	var timeout uint16
	err := binary.Read(h.conn, binary.LittleEndian, &interface_handle)
	if err != nil {
		return fmt.Errorf("problem reading interface handle %w", err)
	}
	err = binary.Read(h.conn, binary.LittleEndian, &timeout)
	if err != nil {
		return fmt.Errorf("problem reading timeout %w", err)
	}
	items, err := eip.ReadItems(h.conn)
	if err != nil {
		return fmt.Errorf("problem reading items for rrData %w", err)
	}
	// a forward open for a class 1 connection may carry extra socket address items after the
	// address and data items; we don't need them.
	if len(items) < 2 {
		return fmt.Errorf("expected at least 2 items. got %v", len(items))
	}
	switch items[1].Header.ID {
	case eip.CIPItem_ConnectedData:
		var service eip.CIPService
		err = items[1].DeSerialize(&service)
		if err != nil {
			return fmt.Errorf("failed to get service. %w", err)
		}
		return h.connectedRead(service, items)
	case eip.CIPItem_UnconnectedData:
		return h.unconnectedData(items[1])
	}
	return nil
}

func (h *serverTCPHandler) forwardClose(i eip.CIPItem) error {
	h.server.Logger.Info("got forward close", "remote", h.conn.RemoteAddr())
	var fwd_close eip.MsgEIPForwardClose // TODO: Transition this to the new ForwardOpen
	err := i.DeSerialize(&fwd_close)
	if err != nil {
		return fmt.Errorf("problem parsing forward close %w", err)
	}
	h.server.Logger.Info("Closing connection", "serial", fwd_close.ConnectionSerialNumber)

	// The originator waits for this reply, so answer even when the connection is unknown.
	reply := msgEIPForwardCloseReply{
		ConnectionSerialNumber: fwd_close.ConnectionSerialNumber,
		VendorID:               fwd_close.VendorID,
		OriginatorSerialNumber: fwd_close.OriginatorSerialNumber,
	}
	if err := h.server.ConnMgr.CloseByID(fwd_close.ConnectionSerialNumber); err != nil {
		h.server.Logger.Warn("forward close for unknown connection", "serial", fwd_close.ConnectionSerialNumber, "error", err)
		hdr := eip.MsgUnconnWriteResultHeader{
			Service:        eip.CIPService_ForwardClose.AsResponse(),
			Status:         eip.CIPStatus_ConnectionFailure,
			StatusExtended: 1, // one word of extended status follows
		}
		return h.sendUnconnectedRaw(hdr, uint16(0x0107), reply) // 0x0107: connection not found
	}
	return h.sendUnconnectedRaw(eip.MsgUnconnWriteResultHeader{Service: eip.CIPService_ForwardClose.AsResponse()}, reply)
}

// msgEIPForwardCloseReply is the service data of a Forward_Close reply. The
// last two bytes are the application reply size and a reserved byte on
// success, or the remaining path size and a reserved byte on failure; both
// are zero here.
type msgEIPForwardCloseReply struct {
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	ReplySize              byte
	Reserved               byte
}

// Connection Manager extended status for a connection path the target can't serve.
const fwdOpenExtStatus_InvalidPathSegment uint16 = 0x0315
const fwdOpenExtStatus_RPINotSupported uint16 = 0x0111

// sendForwardOpenFailure rejects a Forward Open. The failure body has the same
// layout as a Forward Close reply.
func (h *serverTCPHandler) sendForwardOpenFailure(svc eip.CIPService, serial, vendor uint16, origSerial uint32, extStatus uint16) error {
	hdr := eip.MsgUnconnWriteResultHeader{
		Service:        svc.AsResponse(),
		Status:         eip.CIPStatus_ConnectionFailure,
		StatusExtended: 1, // one word of extended status follows
	}
	body := msgEIPForwardCloseReply{
		ConnectionSerialNumber: serial,
		VendorID:               vendor,
		OriginatorSerialNumber: origSerial,
	}
	return h.sendUnconnectedRaw(hdr, extStatus, body)
}

// sendUnconnectedRaw sends an unconnected (SendRRData) reply made of the given
// parts in order, starting with the reply header.
func (h *serverTCPHandler) sendUnconnectedRaw(parts ...any) error {
	items := make([]eip.CIPItem, 2)
	items[0] = eip.NewItem(eip.CIPItem_Null, nil)
	items[1] = eip.NewItem(eip.CIPItem_UnconnectedData, nil)
	for _, p := range parts {
		if err := items[1].Serialize(p); err != nil {
			return fmt.Errorf("problem serializing unconnected reply: %w", err)
		}
	}
	itemData, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("could not serialize items: %w", err)
	}
	return h.send(eip.CIPCommandSendRRData, itemData)
}

// in this message T is for target and O is for originator so
// TO is target -> originator and OT is originator -> target
type msgEIPForwardOpen_Standard struct {
	Service                eip.CIPService
	PathSize               byte
	ClassType              byte
	Class                  byte
	InstanceType           byte
	Instance               byte
	Priority               byte
	TimeoutTicks           byte
	OTConnectionID         uint32
	TOConnectionID         uint32
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	Multiplier             uint32
	OTRPI                  uint32
	OTNetworkConnParams    uint16
	TORPI                  uint32
	TONetworkConnParams    uint16
	TransportTrigger       byte
	ConnPathSize           byte
}

type msgEIPForwardOpen_Large struct {
	// service
	Service eip.CIPService
	// path
	PathSize     byte
	ClassType    eip.CIPClassSize
	Class        byte
	InstanceType eip.CIPInstanceSize
	Instance     byte

	// service specific data
	Priority               byte
	TimeoutTicks           byte
	OTConnectionID         uint32
	TOConnectionID         uint32
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	Multiplier             uint32
	OTRPI                  uint32
	OTNetworkConnParams    uint32
	TORPI                  uint32
	TONetworkConnParams    uint32
	TransportTrigger       byte
	ConnPathSize           byte
}

func (h *serverTCPHandler) largeForwardOpen(i eip.CIPItem) error {
	h.server.Logger.Info("got large forward open", "remote", h.conn.RemoteAddr())
	var fwd_open msgEIPForwardOpen_Large // TODO: Transition this to the new ForwardOpen
	err := i.DeSerialize(&fwd_open)
	if err != nil {
		return fmt.Errorf("problem with fwd open parsing %w", err)
	}
	fwd_path := make([]byte, int(fwd_open.ConnPathSize)*2)
	err = i.DeSerialize(&fwd_path)
	if err != nil {
		return fmt.Errorf("problem with fwd open path parsing %w", err)
	}
	h.server.Logger.Debug("forward open msg", "open", fwd_open, "path", fwd_path)
	if len(fwd_path) < 2 {
		h.server.Logger.Warn("forward open: connection path too short", "path", fwd_path)
		return h.sendForwardOpenFailure(fwd_open.Service, fwd_open.ConnectionSerialNumber, fwd_open.VendorID, fwd_open.OriginatorSerialNumber, fwdOpenExtStatus_InvalidPathSegment)
	}
	path := fwd_path[:2]

	//preItem := MsgPreItemData{Handle: 0, Timeout: 0}
	items := make([]eip.CIPItem, 2)
	items[0] = eip.CIPItem{Header: eip.CIPItemHeader{ID: eip.CIPItem_Null}}
	items[1] = eip.NewItem(eip.CIPItem_UnconnectedData, nil)

	if fwd_open.TOConnectionID == 0 {
		h.TOConnectionID = rand.Uint32()
	} else {
		h.TOConnectionID = fwd_open.TOConnectionID
	}
	fwd_open.TOConnectionID = h.TOConnectionID
	if fwd_open.OTConnectionID == 0 {
		h.OTConnectionID = rand.Uint32()
	} else {
		h.OTConnectionID = fwd_open.OTConnectionID
	}
	fwd_open.OTConnectionID = h.OTConnectionID
	// Echo the requested RPI back as the Actual Packet Interval (API). CIP
	// spec ODVA Vol 1 §3-5.6 allows the target to commit to a different API
	// than what was requested, but it MUST report a non-zero value the
	// originator can honor. Real Logix controllers always echo the requested
	// RPI verbatim for Class 3 explicit messaging connections.
	//
	// Previously this was hardcoded to 0, which caused real ControlLogix
	// MSG instructions to silently discard responses on connected reads (the
	// firmware-level scheduler treats API=0 as invalid timing and tears
	// down the response path even though the connection itself stays open).
	fwOpenRespHdr := eip.MsgEIPForwardOpen_Standard_Reply{
		Service:                fwd_open.Service.AsResponse(),
		OTConnectionID:         h.OTConnectionID,
		TOConnectionID:         h.TOConnectionID,
		ConnectionSerialNumber: fwd_open.ConnectionSerialNumber,
		VendorID:               fwd_open.VendorID,
		OriginatorSerialNumber: fwd_open.OriginatorSerialNumber,
		OTApi:                  fwd_open.OTRPI,
		TOApi:                  fwd_open.TORPI,
	}

	err = items[1].Serialize(fwOpenRespHdr)
	if err != nil {
		return fmt.Errorf("problem serializing fwd open response %w", err)
	}

	itemData, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("could not serialize items: %w", err)
	}
	err = h.send(eip.CIPCommandSendRRData, itemData)
	if err != nil {
		return fmt.Errorf("problem sending response data %w", err)
	}

	cipConnection := &serverConnection{
		TO:   fwd_open.TOConnectionID,
		OT:   fwd_open.OTConnectionID,
		ID:   fwd_open.ConnectionSerialNumber,
		RPI:  time.Duration(fwd_open.TORPI) * time.Microsecond,
		Path: path,
	}
	cipConnection.Timeout = connectionTimeout(time.Duration(fwd_open.OTRPI)*time.Microsecond, byte(fwd_open.Multiplier))
	cipConnection.Open.Store(true)
	cipConnection.touch(time.Now())

	h.server.ConnMgr.Add(cipConnection)

	if fwd_open.TransportTrigger == 1 {
		h.server.Logger.Warn("Large Forward Open IO Connections Not Yet Supported")
	}

	return nil
}

func (h *serverTCPHandler) forwardOpen(i eip.CIPItem) error {
	h.server.Logger.Info("got small forward open", "remote", h.conn.RemoteAddr())
	var fwd_open msgEIPForwardOpen_Standard // TODO: Transition this to the new forward open
	err := i.DeSerialize(&fwd_open)
	if err != nil {
		return fmt.Errorf("problem with fwd open parsing %w", err)
	}
	fwd_path := make([]byte, int(fwd_open.ConnPathSize)*2)
	err = i.DeSerialize(&fwd_path)
	if err != nil {
		return fmt.Errorf("problem with fwd open path parsing %w", err)
	}

	// if this is a produce/consume, the fwd_path here will have a few segments in it.
	// First is a "keying" segment.  It's 4 words of 0's in the wireshark samples I've got.
	// Then there is a 8-bit class segment 0x69 which I've named "IO Class" until i know better.
	// Then there is intance 1
	// Then there is an ansii class 0x91 of the consumed tag name.
	// then a "connection point" segment of 1
	// then a "simple data segment" of some mystery data.

	h.server.Logger.Debug("forward open msg", "open", fwd_open, "path", fwd_path)
	if len(fwd_path) < 2 {
		h.server.Logger.Warn("forward open: connection path too short", "path", fwd_path)
		return h.sendForwardOpenFailure(fwd_open.Service, fwd_open.ConnectionSerialNumber, fwd_open.VendorID, fwd_open.OriginatorSerialNumber, fwdOpenExtStatus_InvalidPathSegment)
	}
	path := fwd_path[:2]

	var ioh IOHandler
	if fwd_open.TransportTrigger == 1 {
		// this is a cyclic IO connection
		if fwd_open.TORPI == 0 || fwd_open.OTRPI == 0 {
			h.server.Logger.Warn("forward open: zero RPI", "ot_rpi", fwd_open.OTRPI, "to_rpi", fwd_open.TORPI)
			return h.sendForwardOpenFailure(fwd_open.Service, fwd_open.ConnectionSerialNumber, fwd_open.VendorID, fwd_open.OriginatorSerialNumber, fwdOpenExtStatus_RPINotSupported)
		}
		ioh, err = h.server.Router.ResolveIO(path)
		if err != nil {
			h.server.Logger.Warn("forward open: no IO handler", "path", path)
			return h.sendForwardOpenFailure(fwd_open.Service, fwd_open.ConnectionSerialNumber, fwd_open.VendorID, fwd_open.OriginatorSerialNumber, fwdOpenExtStatus_InvalidPathSegment)
		}
	}

	//preItem := MsgPreItemData{Handle: 0, Timeout: 0}
	items := make([]eip.CIPItem, 2)
	items[0] = eip.CIPItem{Header: eip.CIPItemHeader{ID: eip.CIPItem_Null}}
	items[1] = eip.NewItem(eip.CIPItem_UnconnectedData, nil)

	if fwd_open.TOConnectionID == 0 {
		h.TOConnectionID = rand.Uint32()
	} else {
		h.TOConnectionID = fwd_open.TOConnectionID
	}
	fwd_open.TOConnectionID = h.TOConnectionID
	if fwd_open.OTConnectionID == 0 {
		h.OTConnectionID = rand.Uint32()
	} else {
		h.OTConnectionID = fwd_open.OTConnectionID
	}
	fwd_open.OTConnectionID = h.OTConnectionID
	// See largeForwardOpen above for why API must echo the requested RPI
	// instead of zero. Same fix applies to the standard (small) Forward
	// Open path because real Logix MSG instructions hit this code path for
	// any read/write that fits in the standard connection size envelope.
	fwOpenRespHdr := eip.MsgEIPForwardOpen_Standard_Reply{
		Service:                fwd_open.Service.AsResponse(),
		OTConnectionID:         h.OTConnectionID,
		TOConnectionID:         h.TOConnectionID,
		ConnectionSerialNumber: fwd_open.ConnectionSerialNumber,
		VendorID:               fwd_open.VendorID,
		OriginatorSerialNumber: fwd_open.OriginatorSerialNumber,
		OTApi:                  fwd_open.OTRPI,
		TOApi:                  fwd_open.TORPI,
	}

	err = items[1].Serialize(fwOpenRespHdr)
	if err != nil {
		return fmt.Errorf("problem serializing forward open response %w", err)
	}

	itemData, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("could not serialize items: %w", err)
	}
	err = h.send(eip.CIPCommandSendRRData, itemData)
	if err != nil {
		return fmt.Errorf("problem sending response data %w", err)
	}

	cipConnection := &serverConnection{
		TO:   fwd_open.TOConnectionID,
		OT:   fwd_open.OTConnectionID,
		ID:   fwd_open.ConnectionSerialNumber,
		RPI:  time.Duration(fwd_open.TORPI) * time.Microsecond,
		Path: path,
	}
	cipConnection.Timeout = connectionTimeout(time.Duration(fwd_open.OTRPI)*time.Microsecond, byte(fwd_open.Multiplier))
	cipConnection.Open.Store(true)
	cipConnection.touch(time.Now())

	h.server.ConnMgr.Add(cipConnection)

	if ioh != nil {
		go h.ioConnection(fwd_open, ioh, cipConnection)
	}

	return nil
}

func (h *serverTCPHandler) ioConnection(fwd_open msgEIPForwardOpen_Standard, tp IOHandler, conn *serverConnection) {
	defer func() {
		if r := recover(); r != nil {
			h.server.Logger.Error("recovered from panic in IO connection", "id", conn.ID, "panic", r)
			_ = h.server.ConnMgr.CloseByOT(conn.OT)
		}
	}()
	rpi := time.Duration(fwd_open.TORPI) * time.Microsecond
	h.server.Logger.Info("IO Connection", "rpi", rpi)
	t := time.NewTicker(rpi)
	defer t.Stop()
	seq := uint32(0)

	// get the address to send the response back to, trim off the port number, and add the eip udp port number (2222) back on.
	// I suspect this will break with IPV6 since it uses colons in the IP address itself.
	remote := h.conn.RemoteAddr().String()
	remote = strings.Split(remote, ":")[0]
	addr := fmt.Sprintf("%s:2222", remote)

	udpConn, err := net.Dial("udp", addr)
	if err != nil {
		h.server.Logger.Error("Problem connecting UDP", "error", err)
		return
	}
	defer udpConn.Close()

	for {
		seq++
		<-t.C
		if !conn.Open.Load() {
			h.server.Logger.Warn("connection closed. no longer sending IO messages", "id", conn.ID)
			return
		}
		if conn.timedOut(time.Now()) {
			h.server.Logger.Warn("IO connection timed out: nothing from the originator", "id", conn.ID, "timeout", conn.Timeout)
			_ = h.server.ConnMgr.CloseByOT(conn.OT)
			return
		}

		dat, err := tp.IORead()
		if err != nil {
			h.server.Logger.Warn("problem getting IO data from provider", "error", err)
			continue
		}

		// every RPI send the message.
		items := make([]eip.CIPItem, 2)
		items[0] = eip.NewItem(eip.CIPItem_SequenceAddress, nil)
		err = items[0].Serialize(fwd_open.TOConnectionID, seq)
		if err != nil {
			h.server.Logger.Warn("problem serializing connection ID", "error", err)
			return
		}

		items[1] = eip.NewItem(eip.CIPItem_ConnectedData, nil)
		err = items[1].Serialize(uint16(seq), dat)
		if err != nil {
			h.server.Logger.Warn("problem serializing seq number", "error", err)
			return
		}

		p, err := eip.SerializeItems(items)
		if err != nil {
			h.server.Logger.Warn("could not serialize items", "error", err)
			return
		}
		payload := *p
		payload = payload[6:]
		_, err = udpConn.Write(payload)
		if err != nil {
			h.server.Logger.Warn("problem writing", "error", err)
		}

	}
}

func (h *serverTCPHandler) registerSession(hdr eip.EIPHeader) error {

	reg_msg := eip.MsgCIPRegister{}
	err := binary.Read(h.conn, binary.LittleEndian, &reg_msg)
	if err != nil {
		return fmt.Errorf("problem reading register session message. %w", err)
	}
	h.server.Logger.Debug("register message", "msg", reg_msg)
	h.handle = hdr.SessionHandle
	if h.handle == 0 {
		h.handle = rand.Uint32()
	}
	h.options = hdr.Options

	err = h.send(eip.CIPCommandRegisterSession, reg_msg)
	if err != nil {
		return fmt.Errorf("problem sending register response. %w", err)
	}

	return nil
}

// send takes the command followed by all the structures that need
// concatenated together.
//
// It builds the appropriate header for all the data, puts the packet together, and then sends it.
func (h *serverTCPHandler) send(cmd eip.CIPCommand, msgs ...any) error {
	// calculate size of all message parts
	size := 0
	for _, msg := range msgs {
		size += binary.Size(msg)
	}
	// build header based on size
	hdr := h.newEIPHeader(cmd, size)

	// initialize a buffer and add the header to it.
	// the 24 is from the header size
	b := make([]byte, 0, size+24)
	buf := bytes.NewBuffer(b)
	err := binary.Write(buf, binary.LittleEndian, hdr)
	if err != nil {
		return fmt.Errorf("problem writing header to buffer. %w", err)
	}

	// add all message components to the buffer.
	for _, msg := range msgs {
		err = binary.Write(buf, binary.LittleEndian, msg)
		if err != nil {
			return fmt.Errorf("problem writing message to buffer. %w", err)
		}
	}

	b = buf.Bytes()
	// write the packet buffer to the tcp connection
	written := 0
	for written < len(b) {
		n, err := h.conn.Write(b[written:])
		if err != nil {
			return err
		}
		written += n
	}
	return nil

}

func (h *serverTCPHandler) newEIPHeader(cmd eip.CIPCommand, size int) (hdr eip.EIPHeader) {

	hdr.Command = cmd
	//hdr.Command = 0x0070
	hdr.Length = uint16(size)
	hdr.SessionHandle = h.handle
	hdr.Status = 0
	hdr.Context = h.context
	hdr.Options = h.options

	return

}

type listServicesReply struct {
	Count    uint16
	TypeCode uint16
	Length   uint16
	Version  uint16
	CapFlags eip.ServiceCapabilityFlags
	Name     [16]byte
}

func (h *serverTCPHandler) sendListServicesData(hdr eip.EIPHeader) error {
	// a list services request carries no data, but drain anything a peer sent so the stream stays aligned.
	if hdr.Length > 0 {
		if _, err := io.CopyN(io.Discard, h.conn, int64(hdr.Length)); err != nil {
			return fmt.Errorf("problem draining list services request: %w", err)
		}
	}
	response := listServicesReply{
		Count:    1,
		TypeCode: 0x0100,
		// item length covers Version, CapFlags and the 16 byte Name.
		Length:   20,
		Version:  1,
		CapFlags: eip.ServiceCapabilityFlag_CipEncapsulation | eip.ServiceCapabilityFlag_SupportsClass1UDP,
	}
	copy(response.Name[:], "Communications")
	return h.send(eip.CIPCommandListServices, response)
}
