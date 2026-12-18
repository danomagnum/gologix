package gologix

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"
)

const (
	connSizeLargeDefault    = 4000   // default large connection size
	connSizeStandardDefault = 511    // default small connection size
	connSizeStandardMax     = 511    // maximum size of connection for standard
	portDefault             = 44818  // default CIP port
	vendorIdDefault         = 0x9999 // default vendor id. Used to prevent vendor ID conflicts
	socketTimeoutDefault    = time.Second * 10
	rpiDefault              = time.Millisecond * 2500
)

func (client *Client) startConnect() error {
	client.mutex.Lock()
	defer client.mutex.Unlock()
	switch client.connStatus {
	case connectionStatusConnected:
		return fmt.Errorf("already connected")
	case connectionStatusConnecting:
		return fmt.Errorf("connection is already in progress")
	case connectionStatusDisconnecting:
		return fmt.Errorf("connection is currently disconnecting")
	case connectionStatusDisconnected:
		client.connStatus = connectionStatusConnecting
		return nil
	default:
		return fmt.Errorf("unknown connection status: %d", client.connStatus)
	}
}

// Connect establishes a CIP connection to the PLC.
//
// The client must be created with NewClient() before calling Connect().
// Connection parameters like IP address, port, path, and timeouts should be
// configured on the client before connecting.
//
// Example:
//
//	client := gologix.NewClient("192.168.1.100")
//
//	// Optional: configure non-default settings
//	client.Controller.Port = 44818
//	client.SocketTimeout = time.Second * 30
//
//	err := client.Connect()
//	if err != nil {
//	    log.Fatal("Failed to connect:", err)
//	}
//	defer client.Disconnect()  // Always disconnect when done
//
// Connect can be called multiple times safely - if already connected, it returns an error.
// Use Connected() to check connection status, or enable AutoConnect for automatic reconnection.
//
// For devices that aren't in a ControlLogix/CompactLogix rack (like Micro800 series),
// you may need to set an empty path: client.Controller.Path = &bytes.Buffer{}
//
// Returns an error if the connection fails due to network issues, invalid configuration,
// PLC unavailability, or CIP protocol errors.
func (client *Client) Connect() error {
	err := client.startConnect()
	if err != nil {
		return err
	}
	success := false
	socketOpen := false
	defer func() {
		if !success {
			client.mutex.Lock()
			client.connStatus = connectionStatusDisconnected
			if socketOpen {
				client.conn.Close()
			}
			client.mutex.Unlock()
		}
	}()

	if client.Logger != nil {
		if !client.logger_ip_set {
			if cl, ok := client.Logger.(LoggerInterfaceWith); ok && cl != nil {
				client.Logger = cl.With(slog.String("controllerIp", client.Controller.IpAddress))
			}
			client.logger_ip_set = true
		}
	}
	if client.ConnectionSize == 0 {
		client.ConnectionSize = connSizeLargeDefault
	}

	if client.Controller.Port == 0 {
		client.Controller.Port = portDefault
	}
	if client.Controller.VendorId == 0 {
		client.Controller.VendorId = vendorIdDefault
	}
	if client.SocketTimeout == 0 {
		client.SocketTimeout = socketTimeoutDefault
	}
	if client.RPI == 0 {
		client.RPI = rpiDefault
	}
	client.sequenceNumber.Add(uint32(time.Now().UnixMilli()))

	// default path is back plane -> slot 0
	if client.Controller.Path == nil {
		client.Controller.Path, err = Serialize(CIPPort{PortNo: 1}, CIPAddress(0))
		if err != nil {
			msg := "cannot setup default path"
			client.Logger.Error(msg, slog.Any("err", err))
			return fmt.Errorf("%s: %w", msg, err)
		}
	}

	if client.ioi_cache == nil {
		client.ioi_cache = make(map[string]*tagIOI)
	}

	address := fmt.Sprintf("%s:%v", client.Controller.IpAddress, client.Controller.Port)
	client.conn, err = net.DialTimeout("tcp", address, client.SocketTimeout)
	if err != nil {
		msg := "cannot connect to controller"
		client.Logger.Error(msg, slog.Any("err", err))
		return fmt.Errorf("%s: %w", msg, err)
	}
	socketOpen = true

	err = client.registerSession()
	if err != nil {
		return err
	}

	if client.ConnectionSize > connSizeStandardMax {
		item, err := client.newForwardOpenLarge()
		if err != nil {
			return err
		}
		err = client.forwardOpen(item)
		if err != nil {
			// only fall back when the controller turned the large forward open down. Anything else
			// (a dropped connection, say) would fail the standard one too.
			var cipErr *CIPError
			if !errors.As(err, &cipErr) {
				client.Logger.Error("unable to open connection", slog.Any("err", err))
				return err
			}
			client.Logger.Warn("Large forward open failed. Not all devices support this.  Falling back to standard forward open", slog.Any("err", err))
			client.ConnectionSize = connSizeStandardDefault
		}
	}
	if client.ConnectionSize <= connSizeStandardMax {
		item, err := client.newForwardOpenStandard()
		if err != nil {
			return err
		}
		err = client.forwardOpen(item)
		if err != nil {
			client.Logger.Error("unable to open connection", slog.Any("err", err))
			return err
		}
	}

	success = true
	client.mutex.Lock()
	client.connStatus = connectionStatusConnected
	client.mutex.Unlock()

	// status must be published before the keepalive's first request goes through checkConnection()
	if client.KeepAliveAutoStart {
		client.startKeepAlive()
	}
	return nil
}

func (client *Client) Connected() bool {
	client.mutex.Lock()
	defer client.mutex.Unlock()
	return client.connStatus == connectionStatusConnected
}

func (client *Client) registerSession() error {
	reg_msg := msgCIPRegister{
		ProtocolVersion: 1,
		OptionFlag:      0,
	}

	header, _, err := client.send_recv_data(context.Background(), cipCommandRegisterSession, reg_msg)
	if err != nil {
		msg := "cannot get connect response"
		client.Logger.Error(msg, slog.Any("err", err))
		return fmt.Errorf("%s: %w", msg, err)
	}
	client.SessionHandle = header.SessionHandle
	client.Logger.Info("Session connected", slog.Any("sessionHandle", client.SessionHandle))
	return nil
}

type msgPreItemData struct {
	Handle  uint32
	Timeout uint16
}

type msgCIPMessageRouterResponse struct {
	Service   CIPService
	Reserved  byte      // always 0
	Status    CIPStatus // result status
	StatusLen byte      // additional result word count - can be zero
}

type msgEIPForwardClose struct {
	Service                CIPService
	PathSize               byte
	ClassType              byte
	Class                  byte
	InstanceType           byte
	Instance               byte
	Priority               byte
	TimeoutTicks           byte
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	ConnPathSize           byte
}

// message for opening either a large or standard connection
// in this message T is for target and O is for originator so
// TO is target -> originator and OT is originator -> target
type cipForwardOpen[T uint16 | uint32] struct {
	Service      CIPService
	PathSize     byte // length in words
	ClassType    cipClassSize
	Class        byte
	InstanceType cipInstanceSize
	Instance     byte

	Priority               byte // 0x0A means normal multiplier (about 1 second)
	TimeoutTicks           byte // number of "priority" ticks (Ex: 0x0E = 14 * Priority = ~1 sec => ~ 14 seconds.)
	OTConnectionID         uint32
	TOConnectionID         uint32
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	Multiplier             uint32
	OtRpi                  uint32
	OTNetworkConnParams    T // uint16 if standard, uint32 if large
	ToRpi                  uint32
	TONetworkConnParams    T // uint16 if standard, uint32 if large
	TransportTrigger       byte
	ConnPathSize           byte
}

func (client *Client) newForwardOpenLarge() (CIPItem, error) {
	item := CIPItem{Header: cipItemHeader{ID: cipItem_UnconnectedData}}
	if client.ConnectionSize == 0 {
		client.ConnectionSize = connSizeLargeDefault
	}
	if client.ConnectionSize <= connSizeStandardMax {
		client.Logger.Info(
			"The size could be a standard connection",
			slog.Any("standardMaxSize", connSizeStandardMax),
			slog.Any("size", client.ConnectionSize),
		)
	}

	path, err := Serialize(
		client.Controller.Path,
		CipObject_MessageRouter,
		CIPInstance(1),
	)
	if err != nil {
		return item, fmt.Errorf("couldn't build path. %w", err)
	}

	client.ConnectionSerialNumber = uint16(client.sequenceNumber.Add(1))
	connectionParameters := connParams{
		Type:     connTypePointToPoint,
		Priority: connPriorityLow,
		Variable: true,
		Size:     int(client.ConnectionSize),
	}.large()

	var msg cipForwardOpen[uint32]
	msg.Service = CIPService_LargeForwardOpen
	// this next section is the path
	msg.PathSize = 0x02
	msg.ClassType = cipClass_8bit
	msg.Class = byte(CipObject_ConnectionManager)
	msg.InstanceType = cipInstance_8bit
	msg.Instance = 0x01
	// this next section is the path
	msg.Priority = 0x0A
	msg.TimeoutTicks = 0x0E
	msg.OTConnectionID = client.sequenceNumber.Add(1) // pyLogix always uses 0x20000002
	msg.TOConnectionID = client.sequenceNumber.Add(1)
	msg.ConnectionSerialNumber = client.ConnectionSerialNumber
	msg.VendorID = client.VendorId
	msg.OriginatorSerialNumber = client.SerialNumber
	msg.Multiplier = 0x03
	msg.OtRpi = uint32(client.RPI / time.Microsecond)
	msg.OTNetworkConnParams = connectionParameters
	msg.ToRpi = uint32(client.RPI / time.Microsecond)
	msg.TONetworkConnParams = connectionParameters
	msg.TransportTrigger = 0xA3
	msg.ConnPathSize = byte(path.Len() / 2)

	err = item.Serialize(msg)
	if err != nil {
		return item, fmt.Errorf("error serializing forward open message. %w", err)
	}

	err = item.Serialize(path.Bytes())
	if err != nil {
		return item, fmt.Errorf("error serializing forward open path. %w", err)
	}
	return item, nil
}

type msgCIPRegister struct {
	ProtocolVersion uint16
	OptionFlag      uint16
}

func (client *Client) newForwardOpenStandard() (CIPItem, error) {
	if client.ConnectionSize == 0 {
		client.ConnectionSize = connSizeStandardDefault
	}
	if client.ConnectionSize > connSizeStandardMax {
		client.Logger.Warn(
			"connection size too large. resetting to max size",
			slog.Any("oldConnectionSize", client.ConnectionSize),
			slog.Any("newConnectionSize", connSizeStandardMax),
		)
		client.ConnectionSize = connSizeStandardMax
	}
	item := CIPItem{Header: cipItemHeader{ID: cipItem_UnconnectedData}}

	path, err := Serialize(
		client.Controller.Path,
		CipObject_MessageRouter,
		CIPInstance(1),
	)
	if err != nil {
		return item, fmt.Errorf("couldn't build path. %w", err)
	}

	client.ConnectionSerialNumber = uint16(client.sequenceNumber.Add(1))
	connectionParameters := connParams{
		Type:     connTypePointToPoint,
		Priority: connPriorityLow,
		Variable: true,
		Size:     int(client.ConnectionSize),
	}.standard()

	var msg cipForwardOpen[uint16]
	msg.Service = CIPService_ForwardOpen
	// this next section is the path
	msg.PathSize = 0x02
	msg.ClassType = cipClass_8bit
	msg.Class = byte(CipObject_ConnectionManager)
	msg.InstanceType = cipInstance_8bit
	msg.Instance = 0x01
	// end of path
	msg.Priority = 0x07
	msg.TimeoutTicks = 0xE9
	msg.OTConnectionID = client.sequenceNumber.Add(1)
	msg.TOConnectionID = client.sequenceNumber.Add(1)
	msg.ConnectionSerialNumber = client.ConnectionSerialNumber
	msg.VendorID = client.VendorId
	msg.OriginatorSerialNumber = client.SerialNumber
	msg.Multiplier = 0x00
	msg.OtRpi = uint32(client.RPI / time.Microsecond)
	msg.OTNetworkConnParams = connectionParameters
	msg.ToRpi = uint32(client.RPI / time.Microsecond)
	msg.TONetworkConnParams = connectionParameters
	msg.TransportTrigger = 0xA3
	msg.ConnPathSize = byte(path.Len() / 2)
	err = item.Serialize(msg)
	if err != nil {
		return item, fmt.Errorf("error serializing forward open message. %w", err)
	}
	err = item.Serialize(path.Bytes())
	if err != nil {
		return item, fmt.Errorf("error serializing forward open path. %w", err)
	}

	return item, nil
}

// connection types, priorities, and sizes for the network connection parameters of a forward open.
type connParams struct {
	Redundant bool         // redundant owner
	Type      connType     // null, multicast, or point to point
	Priority  connPriority // low, high, scheduled, or urgent
	Variable  bool         // variable size connection; false is fixed size
	Size      int          // connection size in bytes
}

type connType uint8

const (
	connTypeNull         connType = 0
	connTypeMulticast    connType = 1
	connTypePointToPoint connType = 2
)

type connPriority uint8

const (
	connPriorityLow       connPriority = 0
	connPriorityHigh      connPriority = 1
	connPriorityScheduled connPriority = 2
	connPriorityUrgent    connPriority = 3
)

// standard packs the parameters into the 16 bit word of a standard forward open.
func (p connParams) standard() uint16 {
	v := uint16(p.Type)<<13 | uint16(p.Priority)<<10 | uint16(p.Size)&0x1FF
	if p.Redundant {
		v |= 1 << 15
	}
	if p.Variable {
		v |= 1 << 9
	}
	return v
}

// large packs the parameters into the 32 bit word of a large forward open.
func (p connParams) large() uint32 {
	v := uint32(p.Type)<<29 | uint32(p.Priority)<<26 | uint32(p.Size)&0xFFFF
	if p.Redundant {
		v |= 1 << 31
	}
	if p.Variable {
		v |= 1 << 25
	}
	return v
}

// sendForwardOpen sends a forward open (standard or large), followed by any extra items such as a
// sockaddr info item, and returns the target's reply.
func (client *Client) sendForwardOpen(ctx context.Context, fwd CIPItem, extra ...CIPItem) (msgCipForwardOpenReply, error) {
	var reply msgCipForwardOpenReply
	reqItems := append([]CIPItem{{Header: cipItemHeader{ID: cipItem_Null}}, fwd}, extra...)
	itemData, err := serializeItems(reqItems)
	if err != nil {
		return reply, fmt.Errorf("error serializing forward open: %w", err)
	}

	header, data, err := client.send_recv_data(ctx, cipCommandSendRRData, itemData)
	if err != nil {
		return reply, err
	}

	items, err := client.parseResponse(&header, data)
	if err != nil {
		return reply, err
	}

	err = items[1].DeSerialize(&reply)
	if err != nil {
		return reply, fmt.Errorf("error deserializing forward open reply: %w", err)
	}
	return reply, nil
}

func (client *Client) forwardOpen(forwardOpenMsg CIPItem) error {
	respContent, err := client.sendForwardOpen(context.Background(), forwardOpenMsg)
	if err != nil {
		return err
	}

	client.OTNetworkConnectionID = respContent.OtNetworkConnectionId

	client.Logger.Info(
		"successfully opened connection",
		slog.Any("ConnectionSize", uint32(client.ConnectionSize)),
		slog.Any("OTNetworkConnectionId", respContent.OtNetworkConnectionId),
	)

	return nil
}

type msgCipForwardOpenReply struct {
	OtNetworkConnectionId  uint32
	TOConnectionId         uint32
	ConnectionSerialNumber uint16
	OriginatorVendorId     uint16
	OriginatorSerialNumber uint32
	OTApiNs                uint32
	TOApiNs                uint32
	ApplicationReply       uint8
	Reserved               uint8
}

type msgEIPForwardOpen_Standard_Reply struct {
	Service                CIPService
	Reserved               byte
	Status                 CIPStatus
	StatusLen              byte
	OTConnectionID         uint32
	TOConnectionID         uint32
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	OTApi                  uint32
	TOApi                  uint32
	ReplySize              byte
	Reserved2              byte
}

func (client *Client) checkConnection() error {
	if !client.Connected() {
		if client.AutoConnect {
			err := client.Connect()
			if err != nil {
				return fmt.Errorf("not connected and connect attempt failed: %w", err)
			}
		} else {
			return fmt.Errorf("not connected and AutoConnect not enabled")
		}
	}
	return nil
}

func (client *Client) parseResponse(header *eipHeader, data *bytes.Buffer) ([]CIPItem, error) {
	if err := header.statusError(); err != nil {
		return nil, err
	}

	preItem := msgPreItemData{}
	err := binary.Read(data, binary.LittleEndian, &preItem)
	if err != nil {
		return nil, fmt.Errorf("problem reading items header from forward open request. %w", err)
	}

	items, err := readItems(data)
	if err != nil {
		return nil, fmt.Errorf("problem reading items from forward open request. %w", err)
	}

	respHeader := msgCIPMessageRouterResponse{}
	err = items[1].DeSerialize(&respHeader)
	if err != nil {
		return nil, fmt.Errorf("error deserializing forward open response header. %w", err)
	}

	// a bad status is returned rather than logged here: the caller knows whether it matters. A
	// rejected large forward open, for one, is expected from older controllers.
	ext := readCIPExtStatus(&items[1], respHeader.StatusLen)
	if respHeader.Status != CIPStatus_OK {
		return nil, newCIPStatusError("bad status on response", respHeader.Status, ext)
	}
	return items, nil
}
