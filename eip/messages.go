package eip

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
)

// todo: move sequence to a different struct and combine MsgCIPIOIHeader and CIPMultiIOIHeader
type MsgCIPIOIHeader struct {
	Sequence uint16
	Service  CIPService
	Size     byte
}

type MsgCIPMultiIOIHeader struct {
	Service CIPService
	Size    byte
}

// this is the generic connected message.
// it goes into an item (always item[1]?) and is followed up with
// a valid path.  The item specifies the cipService that goes with the message
type MsgCIPConnectedServiceReq struct {
	SequenceCount uint16
	Service       CIPService
	PathLength    byte
}

type MsgCIPConnectedMultiServiceReq struct {
	Sequence     uint16
	Service      CIPService
	PathSize     byte
	Path         [4]byte
	ServiceCount uint16
}

type MsgCIPWriteIOIFooter struct {
	DataType uint16
	Elements uint16
}

func (ftr MsgCIPWriteIOIFooter) Bytes() []byte {
	if ftr.DataType == uint16(CIPTypeSTRING) {
		b := []byte{0xA0, 0x02, 0xCE, 0x0F, 0x00, 0x00}
		binary.LittleEndian.PutUint16(b[4:], ftr.Elements)
		return b
	}

	b := bytes.Buffer{}
	binary.Write(&b, binary.LittleEndian, ftr)
	return b.Bytes()

}
func (ftr MsgCIPWriteIOIFooter) Len() int {
	if ftr.DataType == uint16(CIPTypeSTRING) {
		return 6
	}

	return 4
}

type MsgCIPIOIFooter struct {
	Elements uint16
}

type MsgCIPResultHeader struct {
	InterfaceHandle uint32
	Timeout         uint16
}

// This should be everything before the actual result value data
// so you can read this off the buffer and be in the correct position to
// read the actual value as the type indicated by Type
type MsgCIPReadResultData struct {
	SequenceCounter uint16
	Service         CIPService
	Status          [3]byte // reserved, general status, additional status size in words
	Type            CIPType
	Unknown         byte
}

// DecodeReadResult reads a read reply's header from r. A reply with a bad status and no extended
// status ends after the status, without the type bytes, so those are only read when they're there.
func DecodeReadResult(r io.Reader) (MsgCIPReadResultData, error) {
	var h MsgCIPReadResultData
	err := binary.Read(r, binary.LittleEndian, &h.SequenceCounter)
	if err == nil {
		err = binary.Read(r, binary.LittleEndian, &h.Service)
	}
	if err == nil {
		err = binary.Read(r, binary.LittleEndian, &h.Status)
	}
	if err != nil {
		return h, err
	}
	if ReplyEndsAtStatus(CIPStatus(h.Status[1]), h.Status[2]) {
		return h, nil
	}
	err = binary.Read(r, binary.LittleEndian, &h.Type)
	if err == nil {
		err = binary.Read(r, binary.LittleEndian, &h.Unknown)
	}
	return h, err
}

// ReplyEndsAtStatus says whether a read reply stops right after its status: an error (other than a
// partial transfer, which still carries data) with no extended status words.
func ReplyEndsAtStatus(status CIPStatus, extWords byte) bool {
	return status != CIPStatus_OK && status != CIPStatus_PartialTransfer && extWords == 0
}

// statusError returns the error for a bad general status. When the reply carries an extended status
// word it sits where Type and Unknown would be.
func (h MsgCIPReadResultData) StatusError(what string) error {
	if CIPStatus(h.Status[1]) == CIPStatus_OK {
		return nil
	}
	var ext []uint16
	if h.Status[2] > 0 {
		ext = []uint16{uint16(h.Type) | uint16(h.Unknown)<<8}
	}
	return NewCIPStatusError(what, CIPStatus(h.Status[1]), ext)
}

type MsgMultiReadResultHeader struct {
	SequenceCount uint16
	Service       CIPService
	Reserved      byte
	Status        CIPStatus
	ExtStatusSize byte
	Reply_Count   uint16
}

type MsgMultiReadResult struct {
	Service       CIPService
	Reserved      byte
	Status        CIPStatus
	ExtStatusSize byte // with a bad status, the extended status word sits where Type and Reserved2 would be
	Type          CIPType
	Reserved2     byte
}

type EIPHeader struct {
	Command       CIPCommand
	Length        uint16
	SessionHandle uint32
	Status        EIPStatus
	Context       uint64 // 8 bytes you can do whatever you want with. They'll be echoed back.
	Options       uint32
}

// EIPStatus is the encapsulation-layer status returned in every EtherNet/IP header.
// It is distinct from CIPStatus, which is carried inside the encapsulated CIP message.
type EIPStatus uint32

func (s EIPStatus) String() string {
	switch s {
	case EIPStatus_Success:
		return "success"
	case EIPStatus_InvalidCommand:
		return "invalid or unsupported encapsulation command"
	case EIPStatus_InsufficientMemory:
		return "insufficient memory resources in the receiver"
	case EIPStatus_IncorrectData:
		return "poorly formed or incorrect data in the data portion"
	case EIPStatus_InvalidSession:
		return "invalid session handle"
	case EIPStatus_InvalidLength:
		return "invalid length"
	case EIPStatus_UnsupportedRev:
		return "unsupported encapsulation protocol revision"
	default:
		return fmt.Sprintf("unknown EIP status 0x%04X", uint32(s))
	}
}

// EIPStatusError is returned when a response carries a non-zero encapsulation status.
type EIPStatusError struct {
	Command CIPCommand
	Status  EIPStatus
}

func (e EIPStatusError) Error() string {
	return fmt.Sprintf("EIP command 0x%04X returned status 0x%04X: %v", uint16(e.Command), uint32(e.Status), e.Status)
}

// statusError returns an EIPStatusError if the header reports a non-zero
// encapsulation status, or nil if the status is success.
func (hdr EIPHeader) StatusError() error {
	if hdr.Status == EIPStatus_Success {
		return nil
	}
	return EIPStatusError{Command: hdr.Command, Status: EIPStatus(hdr.Status)}
}

type MsgWriteResultHeader struct {
	SequenceCount  uint16
	Service        CIPService
	Reserved       byte
	Status         CIPStatus
	StatusExtended byte // number of extended status words that follow
}

type MsgUnconnWriteResultHeader struct {
	Service        CIPService
	Reserved       byte
	Status         CIPStatus
	StatusExtended byte
}

const (
	EIPStatus_Success            EIPStatus = 0x0000
	EIPStatus_InvalidCommand     EIPStatus = 0x0001
	EIPStatus_InsufficientMemory EIPStatus = 0x0002
	EIPStatus_IncorrectData      EIPStatus = 0x0003
	EIPStatus_InvalidSession     EIPStatus = 0x0064
	EIPStatus_InvalidLength      EIPStatus = 0x0065
	EIPStatus_UnsupportedRev     EIPStatus = 0x0069
)
