package eip

type MsgPreItemData struct {
	Handle  uint32
	Timeout uint16
}

type MsgCIPMessageRouterResponse struct {
	Service   CIPService
	Reserved  byte      // always 0
	Status    CIPStatus // result status
	StatusLen byte      // additional result word count - can be zero
}

type MsgEIPForwardClose struct {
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
type CIPForwardOpen[T uint16 | uint32] struct {
	Service      CIPService
	PathSize     byte // length in words
	ClassType    CIPClassSize
	Class        byte
	InstanceType CIPInstanceSize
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

type MsgCIPRegister struct {
	ProtocolVersion uint16
	OptionFlag      uint16
}

// connection types, priorities, and sizes for the network connection parameters of a forward open.
type ConnParams struct {
	Redundant bool         // redundant owner
	Type      ConnType     // null, multicast, or point to point
	Priority  ConnPriority // low, high, scheduled, or urgent
	Variable  bool         // variable size connection; false is fixed size
	Size      int          // connection size in bytes
}

type ConnType uint8

type ConnPriority uint8

// standard packs the parameters into the 16 bit word of a standard forward open.
func (p ConnParams) Standard() uint16 {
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
func (p ConnParams) Large() uint32 {
	v := uint32(p.Type)<<29 | uint32(p.Priority)<<26 | uint32(p.Size)&0xFFFF
	if p.Redundant {
		v |= 1 << 31
	}
	if p.Variable {
		v |= 1 << 25
	}
	return v
}

type MsgCIPForwardOpenReply struct {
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

type MsgEIPForwardOpen_Standard_Reply struct {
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

type MsgCIPUnRegister struct {
	Service                CIPService
	CipPathSize            byte
	ClassType              CIPClassSize
	Class                  byte
	InstanceType           CIPInstanceSize
	Instance               byte
	Priority               byte
	TimeoutTicks           byte
	ConnectionSerialNumber uint16
	VendorID               uint16
	OriginatorSerialNumber uint32
	PathSize               uint8
	Reserved               byte // Always 0x00
}

const (
	ConnTypeNull         ConnType = 0
	ConnTypeMulticast    ConnType = 1
	ConnTypePointToPoint ConnType = 2
)

const (
	ConnPriorityLow       ConnPriority = 0
	ConnPriorityHigh      ConnPriority = 1
	ConnPriorityScheduled ConnPriority = 2
	ConnPriorityUrgent    ConnPriority = 3
)
