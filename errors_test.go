package gologix

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// A bad status error can be inspected as a *CIPError and as a CIPStatusError, whichever a caller uses.
func TestCIPStatusErrorAs(t *testing.T) {
	err := newCIPStatusError("read of Foo", CIPStatus_ConnectionFailure, []uint16{0x0814, 0x1234})

	var cipErr *CIPError
	if !errors.As(err, &cipErr) || cipErr.Code != 0x01 || cipErr.Extended != 0x0814 {
		t.Fatalf("errors.As *CIPError: got %+v", cipErr)
	}
	var statusErr CIPStatusError
	if !errors.As(err, &statusErr) || statusErr.Status != CIPStatus_ConnectionFailure || statusErr.Extended != 0x0814 {
		t.Fatalf("errors.As CIPStatusError: got %+v", statusErr)
	}
	for _, want := range []string{"read of Foo", "0x01", "0x0814"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("message %q doesn't mention %q", err.Error(), want)
		}
	}

	// without extended status
	err = newCIPStatusError("write of Foo", CIPStatus_PathDestinationUnknown, nil)
	if !errors.As(err, &cipErr) || cipErr.Code != 0x05 || cipErr.Extended != 0 {
		t.Fatalf("errors.As *CIPError: got %+v", cipErr)
	}
	if strings.Contains(err.Error(), "extended") {
		t.Errorf("message %q mentions an extended status it doesn't have", err.Error())
	}

	// and the CIPStatusError GenericCIPMessage returns unwraps the same way.
	err = CIPStatusError{Expected: CIPStatus_OK, Status: CIPStatus_ServiceNotSupported, Extended: 7}
	if !errors.As(err, &cipErr) || cipErr.Code != 0x08 || cipErr.Extended != 7 {
		t.Fatalf("CIPStatusError unwrap: got %+v", cipErr)
	}
}

func TestReadCIPExtStatus(t *testing.T) {
	r := bytes.NewReader([]byte{0x14, 0x08, 0x34, 0x12, 0xFF})
	ext := readCIPExtStatus(r, 2)
	if len(ext) != 2 || ext[0] != 0x0814 || ext[1] != 0x1234 {
		t.Fatalf("got % x", ext)
	}
	if ext := readCIPExtStatus(bytes.NewReader([]byte{1}), 1); ext != nil {
		t.Fatalf("short reply: got % x, want nil", ext)
	}
	if ext := readCIPExtStatus(bytes.NewReader(nil), 0); len(ext) != 0 {
		t.Fatalf("no words: got % x", ext)
	}
}

// A read reply with a bad status carries its extended status where the type would be.
func TestReadResultStatusError(t *testing.T) {
	ok := msgCIPReadResultData{Status: [3]byte{0, 0, 0}, Type: CIPTypeDINT}
	if err := ok.statusError("read of X"); err != nil {
		t.Fatalf("OK status: %v", err)
	}
	bad := msgCIPReadResultData{Status: [3]byte{0, 0xFF, 1}, Type: CIPType(0x07), Unknown: 0x21}
	var cipErr *CIPError
	if err := bad.statusError("read of X"); !errors.As(err, &cipErr) || cipErr.Code != 0xFF || cipErr.Extended != 0x2107 {
		t.Fatalf("got %v", err)
	}
}

// The connection parameters Connect and Consume send must not change.
func TestConnParams(t *testing.T) {
	std := connParams{Type: connTypePointToPoint, Priority: connPriorityLow, Variable: true, Size: 511}
	if got := std.standard(); got != 0x43FF {
		t.Errorf("standard forward open: got 0x%04X, want 0x43FF", got)
	}
	large := connParams{Type: connTypePointToPoint, Priority: connPriorityLow, Variable: true, Size: 4000}
	if got := large.large(); got != 0x42000FA0 {
		t.Errorf("large forward open: got 0x%08X, want 0x42000FA0", got)
	}
	if got := consumeConnParams(14); got != 0x480E {
		t.Errorf("consume: got 0x%04X, want 0x480E", got)
	}
	if got := (connParams{Redundant: true}).standard(); got != 0x8000 {
		t.Errorf("redundant owner: got 0x%04X, want 0x8000", got)
	}
}

// An error reply with no extended status stops after the status, without the type bytes a good reply
// has. It has to come back as the controller's status, not a short read.
func TestDecodeReadResult(t *testing.T) {
	cases := []struct {
		name    string
		reply   []byte
		code    byte
		ext     uint16
		typ     CIPType
		wantErr bool
	}{
		{"good DINT", []byte{1, 0, 0xCC, 0, 0, 0, 0xC4, 0, 1, 2, 3, 4}, 0, 0, CIPTypeDINT, false},
		{"bad, no extended status", []byte{1, 0, 0xCC, 0, 0x05, 0}, 0x05, 0, 0, true},
		{"bad, extended status", []byte{1, 0, 0xCC, 0, 0xFF, 1, 0x07, 0x21}, 0xFF, 0x2107, 0, true},
		{"partial transfer", []byte{1, 0, 0xCC, 0, 0x06, 0, 0xC4, 0, 1, 2}, 0x06, 0, CIPTypeDINT, false},
	}
	for _, c := range cases {
		h, err := decodeReadResult(bytes.NewReader(c.reply))
		if err != nil {
			t.Errorf("%s: decode: %v", c.name, err)
			continue
		}
		if c.typ != 0 && h.Type != c.typ {
			t.Errorf("%s: type 0x%X, want 0x%X", c.name, h.Type, c.typ)
		}
		if c.code == byte(CIPStatus_PartialTransfer) {
			continue // not an error: the caller goes on to read the rest
		}
		err = h.statusError("read of X")
		if (err != nil) != c.wantErr {
			t.Errorf("%s: statusError = %v, want error %v", c.name, err, c.wantErr)
			continue
		}
		var cipErr *CIPError
		if c.wantErr && (!errors.As(err, &cipErr) || cipErr.Code != c.code || cipErr.Extended != c.ext) {
			t.Errorf("%s: got %v, want status 0x%02X extended 0x%04X", c.name, err, c.code, c.ext)
		}
	}
	if _, err := decodeReadResult(bytes.NewReader([]byte{1, 0, 0xCC})); err == nil {
		t.Error("truncated header decoded without error")
	}
}
