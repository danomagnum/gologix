package lgxtypes

import (
	"encoding/binary"
	"io"
)

// CONNECTION_STATUS is the status a controller puts at the start of a produced or consumed tag
// whose UDT's first member is of this type. It takes 4 bytes.
//
// Both flags live in a hidden 4 byte member. In v35 that is a DINT named Status; in v20 it is
// unnamed SINT and INT padding. Either way the flags are the same bits.
type CONNECTION_STATUS struct {
	RunMode           bool // bit 0 - the producing controller is in run mode
	ConnectionFaulted bool // bit 1 - the connection to the producer has faulted
}

func (t CONNECTION_STATUS) Pack(w io.Writer) (int, error) {
	var status uint32
	if t.RunMode {
		status |= 1 << 0
	}
	if t.ConnectionFaulted {
		status |= 1 << 1
	}
	err := binary.Write(w, binary.LittleEndian, status)
	if err != nil {
		return 0, err
	}
	return 4, nil
}

func (t *CONNECTION_STATUS) Unpack(r io.Reader) (int, error) {
	var status uint32
	err := binary.Read(r, binary.LittleEndian, &status)
	if err != nil {
		return 0, err
	}
	t.RunMode = status&(1<<0) != 0
	t.ConnectionFaulted = status&(1<<1) != 0
	return 4, nil
}
