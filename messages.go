package gologix

import (
	"bytes"
	"encoding/binary"
	"io"
)

// todo: move sequence to a different struct and combine msgCIPIOIHeader and CIPMultiIOIHeader
type msgCIPIOIHeader struct {
	Sequence uint16
	Service  CIPService
	Size     byte
}

type msgCIPMultiIOIHeader struct {
	Service CIPService
	Size    byte
}

// this is the generic connected message.
// it goes into an item (always item[1]?) and is followed up with
// a valid path.  The item specifies the cipService that goes with the message
type msgCIPConnectedServiceReq struct {
	SequenceCount uint16
	Service       CIPService
	PathLength    byte
}

type msgCIPConnectedMultiServiceReq struct {
	Sequence     uint16
	Service      CIPService
	PathSize     byte
	Path         [4]byte
	ServiceCount uint16
}

type msgCIPWriteIOIFooter struct {
	DataType uint16
	Elements uint16
}

func (ftr msgCIPWriteIOIFooter) Bytes() []byte {
	if ftr.DataType == uint16(CIPTypeSTRING) {
		b := []byte{0xA0, 0x02, 0xCE, 0x0F, 0x00, 0x00}
		binary.LittleEndian.PutUint16(b[4:], ftr.Elements)
		return b
	}

	b := bytes.Buffer{}
	binary.Write(&b, binary.LittleEndian, ftr)
	return b.Bytes()

}
func (ftr msgCIPWriteIOIFooter) Len() int {
	if ftr.DataType == uint16(CIPTypeSTRING) {
		return 6
	}

	return 4
}

type msgCIPIOIFooter struct {
	Elements uint16
}

type msgCIPResultHeader struct {
	InterfaceHandle uint32
	Timeout         uint16
}

// This should be everything before the actual result value data
// so you can read this off the buffer and be in the correct position to
// read the actual value as the type indicated by Type
type msgCIPReadResultData struct {
	SequenceCounter uint16
	Service         CIPService
	Status          [3]byte // reserved, general status, additional status size in words
	Type            CIPType
	Unknown         byte
}

// decodeReadResult reads a read reply's header from r. A reply with a bad status and no extended
// status ends after the status, without the type bytes, so those are only read when they're there.
func decodeReadResult(r io.Reader) (msgCIPReadResultData, error) {
	var h msgCIPReadResultData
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
	if replyEndsAtStatus(CIPStatus(h.Status[1]), h.Status[2]) {
		return h, nil
	}
	err = binary.Read(r, binary.LittleEndian, &h.Type)
	if err == nil {
		err = binary.Read(r, binary.LittleEndian, &h.Unknown)
	}
	return h, err
}

// replyEndsAtStatus says whether a read reply stops right after its status: an error (other than a
// partial transfer, which still carries data) with no extended status words.
func replyEndsAtStatus(status CIPStatus, extWords byte) bool {
	return status != CIPStatus_OK && status != CIPStatus_PartialTransfer && extWords == 0
}

// statusError returns the error for a bad general status. When the reply carries an extended status
// word it sits where Type and Unknown would be.
func (h msgCIPReadResultData) statusError(what string) error {
	if CIPStatus(h.Status[1]) == CIPStatus_OK {
		return nil
	}
	var ext []uint16
	if h.Status[2] > 0 {
		ext = []uint16{uint16(h.Type) | uint16(h.Unknown)<<8}
	}
	return newCIPStatusError(what, CIPStatus(h.Status[1]), ext)
}
