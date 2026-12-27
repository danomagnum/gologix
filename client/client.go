package client

import (
	"bytes"
	"log"
	"log/slog"
	"math/rand"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danomagnum/gologix/eip"
)

type connectionStatus int

const (
	connectionStatusDisconnected connectionStatus = iota
	connectionStatusConnecting
	connectionStatusConnected
	connectionStatusDisconnecting
)

// you have to change this read sequencer every time you make a new tag request.  If you don't, you
// won't get an error but it will return the last value you requested again.
// You don't even have to keep incrementing it.  just going back and forth between 1 and 0 works OK.
// Use sequencer() instead of accessing this directly to achieve that.
var sequenceValue uint32 = 0

func init() {
	rand.Seed(time.Now().UnixMicro())
	sequenceValue = rand.Uint32()
}
func sequencer() uint32 {
	return atomic.AddUint32(&sequenceValue, 1)
}

// Defines parameters from the host CIP device that the client will connect to
type Controller struct {
	IpAddress string
	Port      uint   // Default CIP port = 44818
	VendorId  uint16 // VendorID from ODVA. Default = 0x9999 to prevent conflicts with existing vendors

	// path to the controller as a byte slice.
	// typically 1, 0 where 1 is the back plane and 0 is the slot
	// The data in the path should be similar to how you set it up in a msg instruction.
	// ex: 1, 0 where 1 -> back plane, 0 -> slot 0, etc...
	// but it has to be formatted properly as bytes (there are header bytes, etc for each portion of the path)
	// you can use the Serialize function to generate this or the GeneratePath function if it's a simpler path
	Path *bytes.Buffer
}

// Client is the main class for reading and writing tags in the PLC.
// You probably want to create a new client using New() instead of instantiating
// the struct directly.
type Client struct {
	Controller Controller

	// serial number for the client.  This is set to a random value when the client is created.
	// if you need to set it to a specific value, do so before calling Connect().
	SerialNumber uint32
	VendorId     uint16 // vendor id for the client as determined from ODVA

	// Used for the keepalive messages.
	SocketTimeout time.Duration

	// Set to true to allow auto-connects on reads and writes without having to call Connect() yourself.
	AutoConnect bool

	KeepAliveAutoStart bool               // start the keepalive goroutine on every successful Connect(). Never modified by the library.
	KeepAliveProps     []eip.CIPAttribute // properties monitored during keep alive
	KeepAliveFrequency time.Duration
	KeepAlivePollTags  bool

	// keepalive runtime state. kaStop is non-nil while a keepalive loop is running;
	// kaSuppressed is set by KeepAliveCancel(true) and cleared by KeepAlive().
	kaMu         sync.Mutex
	kaStop       chan struct{}
	kaSuppressed bool

	RPI time.Duration // Request Packet Interval

	// this keeps track of what tags are in the controller.
	// it maps tag names to a struct which has, among other things, the instance ID and class
	// which can be used to read the tag more efficiently than sending the ascii tag name to the
	// controller.  If you don't want to use this, set SocketTimeout to 0 and never call ListAllTags
	KnownTags      map[string]KnownTag
	KnownTypes     map[string]UDTDescriptor
	KnownTypesByID map[uint32]UDTDescriptor
	KnownPrograms  map[string]*KnownProgram

	// used for optimization.  v20 and before vs v21 and after have different
	// tag reading functionality.
	knownFirmware int

	// protects the connection and connection status
	mutex      sync.Mutex
	conn       net.Conn
	connStatus connectionStatus

	SessionHandle          uint32
	OTNetworkConnectionID  uint32
	HeaderSequenceCounter  uint16
	ConnectionSize         uint16
	ConnectionSerialNumber uint16
	Context                uint64 // fun fact - rockwell PLCs don't mind being rick rolled.
	sequenceNumber         atomic.Uint32

	// this just lets us not have to re-process tag strings.
	ioi_cache      map[string]*tagIOI
	ioi_cache_lock sync.Mutex

	// Replace this to capture logs
	Logger        eip.LoggerInterface
	logger_ip_set bool
}

// New creates a new PLC client with reasonable defaults for the given IP address.
//
// You must call Connect() before using the client for tag operations.
// Always call Disconnect() when finished (preferably with defer).
//
// For devices not in a ControlLogix/CompactLogix rack (such as Micro800 series,
// PowerFlex drives, or I/O modules), change the path after creation:
//
//	client := gologix.NewClient("192.168.1.100")
//	client.Controller.Path = &bytes.Buffer{}  // Empty path for some devices
//
// For PLCs in different slots, update the path:
//
//	client.Controller.Path, _ = gologix.ParsePath("1,2")  // Backplane, slot 2
//
// Other common configurations:
//
//	client.SocketTimeout = time.Second * 30        // Longer timeout
//	client.AutoConnect = true                      // Auto-reconnect on failures
//	client.KeepAliveAutoStart = true              // Enable connection keepalive
//	client.Logger = slog.Default()               // Enable logging
//
// Example:
//
//	client := gologix.NewClient("192.168.1.100")
//	err := client.Connect()
//	if err != nil {
//	    log.Fatal(err)
//	}
//	defer client.Disconnect()
//
//	var value int16
//	err = client.Read("TestInt", &value)
//
// Returns a configured client ready for connection. The IP address parameter
// should be the IPv4 address of the PLC as a string (e.g., "192.168.1.100") or
// a string with the port included (e.g., "192.168.1.100:44818").
func New(target string) *Client {
	// default path is back plane -> slot 0
	path, err := eip.ParsePath("1,0")
	if err != nil {
		log.Panicf("this should not have failed since the path is hardcoded.  problem with path. %v", err)
	}
	logger := eip.NewLogger()
	host, portString, err := net.SplitHostPort(target)
	if err != nil {
		logger.Info("failed to extract port. Using default port (44818)", "err", err)
		host = target
	}
	var port uint = portDefault
	if portString != "" {
		p, err := strconv.ParseUint(portString, 10, 16)
		if err != nil {
			logger.Warn("failed to parse port", "err", err)
		} else {
			port = uint(p)
		}
	}
	controller := Controller{
		IpAddress: host,
		Port:      port,
		Path:      path,
	}
	return &Client{
		Controller:         controller,
		VendorId:           vendorIdDefault,
		ConnectionSize:     connSizeLargeDefault,
		AutoConnect:        true,
		KeepAliveAutoStart: false,
		KeepAliveFrequency: time.Second * 30,
		KeepAliveProps:     []eip.CIPAttribute{1, 2, 3, 4, 10},
		RPI:                rpiDefault,
		SocketTimeout:      socketTimeoutDefault,
		SerialNumber:       rand.Uint32(),
		KnownTags:          make(map[string]KnownTag),
		KnownTypes:         make(map[string]UDTDescriptor),
		KnownTypesByID:     make(map[uint32]UDTDescriptor),
		ioi_cache:          make(map[string]*tagIOI),
		Logger:             logger,
	}

}

type KnownProgram struct {
	Name string
	ID   eip.CIPInstance
}

func (kp KnownProgram) Bytes() []byte {
	if kp.ID == 0 {
		b := bytes.Buffer{}
		x, err := eip.MarshalIOIPart("Program:" + kp.Name)
		if err != nil {
			slog.Warn("could not marshal to bytes", "KnownProgram", kp)
			return b.Bytes()
		}
		b.Write(x)
		return b.Bytes()
	}
	b := bytes.Buffer{}
	b.Write(eip.CipObject_Programs.Bytes()) // 0x20 0x6B
	b.Write(kp.ID.Bytes())
	return b.Bytes()
}

func (t KnownProgram) Len() int {
	return len(t.Bytes())
}

// This type documents a tag once it is returned with a list call.
type KnownTag struct {
	Name        string
	Info        TagInfo
	Instance    eip.CIPInstance
	Array_Order []int
	UDT         *UDTDescriptor
	Parent      *KnownProgram
	DataTableID uint32
}

func (t KnownTag) Bytes() []byte {
	if t.Parent == nil {
		ins := eip.CIPInstance(t.Instance)
		b := bytes.Buffer{}
		b.Write(eip.CipObject_Symbol.Bytes()) // 0x20 0x6B
		b.Write(ins.Bytes())
		return b.Bytes()
	} else {
		ins := eip.CIPInstance(t.Instance)
		b := bytes.NewBuffer(t.Parent.Bytes())
		b.Write(eip.CipObject_Symbol.Bytes()) // 0x20 0x6B
		b.Write(ins.Bytes())
		return b.Bytes()

	}
}

func (t KnownTag) Len() int {
	return len(t.Bytes())
}

func (client *Client) firmware() int {

	if client.knownFirmware != 0 {
		return client.knownFirmware
	}

	i, err := client.GetAttrSingle(eip.CipObject_Identity, 1, 4)
	if err != nil {
		return 0
	}
	major, err := i.Byte()
	if err != nil {
		return 0
	}
	client.Logger.Debug("controller firmware major version", "major", major)
	client.knownFirmware = int(major)
	return client.knownFirmware

}
