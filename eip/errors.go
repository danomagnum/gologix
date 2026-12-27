package eip

import (
	"encoding/binary"
	"fmt"
	"io"
)

// cipStatusError is returned when the device answers a request with a bad CIP status.
// errors.As finds a *CIPError in it (the general and first extended status), or a CIPStatusError,
// so callers can tell a rejected request from a lost connection.
type cipStatusError struct {
	msg string
	cip *CIPError
}

func (e *cipStatusError) Error() string { return e.msg }
func (e *cipStatusError) Unwrap() error { return e.cip }

// As lets errors.As fill in a CIPStatusError too, which GenericCIPMessage has always returned.
func (e *cipStatusError) As(target any) bool {
	t, ok := target.(*CIPStatusError)
	if ok {
		*t = CIPStatusError{Expected: CIPStatus_OK, Status: CIPStatus(e.cip.Code), Extended: e.cip.Extended}
	}
	return ok
}

// NewCIPStatusError builds the error for a reply whose general status isn't OK. ext is the
// additional status words that followed it, if any. what says which request it was.
func NewCIPStatusError(what string, status CIPStatus, ext []uint16) error {
	e := &cipStatusError{cip: &CIPError{Code: byte(status)}}
	e.msg = fmt.Sprintf("%s: CIP status 0x%02X (%v)", what, byte(status), status)
	if len(ext) > 0 {
		e.cip.Extended = ext[0]
		e.msg += fmt.Sprintf(", extended status 0x%04X", ext[0])
	}
	return e
}

// ReadCIPExtStatus reads the additional status words that follow a reply's general status. words
// is the additional status size from the reply header.
func ReadCIPExtStatus(r io.Reader, words byte) []uint16 {
	ext := make([]uint16, words)
	if binary.Read(r, binary.LittleEndian, ext) != nil {
		return nil // the reply is cut short. The general status still says what went wrong.
	}
	return ext
}

// Represents a CIP error.
type CIPError struct {
	Code     byte
	Extended uint16
}

func (err *CIPError) Error() string {
	ec := fmt.Sprintf("error %X%X: ", err.Code, err.Extended)
	switch err.Code {
	case 0x00:
		return ec + " no error?  This shouldn't happen :/"
	case 0x01:
		return ec + " connection failure"
	case 0x02:
		return ec + " resource unavailable"
	case 0x03:
		return ec + " bad parameter, size > 12 or size greater than size of element."
	case 0x04:
		return ec + " a syntax error was detected decoding the request path"
	case 0x05:
		return ec + " request path destination unknown: probably instance number is not present"
	case 0x06:
		return ec + " insufficient packet space: not enough room in the response buffer for all the data"
	case 0x07:
		return ec + " connection lost"
	case 0x08:
		return ec + " service is not supported for the object/instance"
	case 0x09:
		return ec + " could not write attribute data - possibly in valid or wrong type"
	case 0x0A:
		return ec + " attribute list error, generally attribute not supported. the status of the unsupported attribute is 0x14"
	case 0x0E:
		return ec + " attribute not settable"
	case 0x10:
		switch err.Extended {
		case 0x2101:
			return ec + " device state conflict: keyswitch position: the requestor is changing force information in HARD RUN mode"
		case 0x2802:
			return ec + " device state conflict: safety status: the controller is in a state in which safety memory cannot be modified"
		}
	case 0x13:
		return ec + " insufficient Request Data: Data too short for expected param"
	case 0x14:
		return ec + " attribute not supported"
	case 0x16:
		return ec + " object does not exist"
	case 0x1A:
		return ec + " routing failure: request too large"
	case 0x1B:
		return ec + " routing failure: response too large"
	case 0x1C:
		return ec + " attribute list shortage: the list of attribute numbers was too few for the number of attributes parameter"
	case 0x26:
		return ec + " the request path size received was shorter or longer than expected."
	case 0xFF:
		switch err.Extended {
		case 0x2104:
			return ec + "General Error: Offset is beyond end of the requested tag."
		case 0x2105:
			return ec + "General Error: Number of Elements or Byte Offset is beyond the end of the requested tag."
		case 0x2107:
			return ec + "General Error: Tag type used n request does not match the target tag's data type."
		}
	}

	return ec + "Unknown Error"
}

// CIPStatusError is a reply with a bad CIP status. errors.As finds one in any error the client
// returns for a bad status, as well as a *CIPError.
type CIPStatusError struct {
	Expected CIPStatus
	Status   CIPStatus
	Extended uint16 // first extended status word, if the reply had one
}

func (e CIPStatusError) Unwrap() error { return &CIPError{Code: byte(e.Status), Extended: e.Extended} }

func (e CIPStatusError) Error() string {
	return fmt.Sprintf("CIP status error: expected 0x%X (%v), got 0x%X (%v)", e.Expected, e.Expected, int16(e.Status), e.Status)
}
