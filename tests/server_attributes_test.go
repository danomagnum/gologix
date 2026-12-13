package gologix_tests

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync"
	"testing"

	"github.com/danomagnum/gologix"
)

const driveParamClass gologix.CIPClass = 0x93

// fakeDrive emulates a VFD: parameter number = instance, value at attribute 9.
type fakeDrive struct {
	mu     sync.Mutex
	params map[uint32]int16
}

func (d *fakeDrive) GetAttribute(instance uint32, attr uint16) (any, error) {
	if attr != 9 {
		return nil, gologix.ErrAttributeNotSupported
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	v, ok := d.params[instance]
	if !ok {
		return nil, gologix.ErrInstanceNotFound
	}
	return v, nil
}

func (d *fakeDrive) SetAttribute(instance uint32, attr uint16, value any) error {
	if instance == 1 {
		return gologix.ErrAttributeNotSettable // output frequency is read only
	}
	if instance == 2 {
		return fmt.Errorf("drive running: %w", &gologix.CIPError{Code: byte(gologix.CIPStatus_DeviceStateConflict)})
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.params[instance] = value.(int16)
	return nil
}

func startDriveServer(t *testing.T) (*fakeDrive, *gologix.Client) {
	t.Helper()
	drive := &fakeDrive{params: map[uint32]int16{1: 6000, 2: 0, 44: 6000}}
	_, client := startTestServer(t, &gologix.MapTagProvider{}, func(r *gologix.PathRouter) {
		r.HandleClass([]byte{1, 0}, driveParamClass, drive)
	})
	return drive, client
}

func paramPath(instance, attr byte) []byte {
	return []byte{0x20, byte(driveParamClass), 0x24, instance, 0x30, attr}
}

func TestServerAttributeProviderConnected(t *testing.T) {
	drive, client := startDriveServer(t)

	item, err := client.GenericCIPMessage(gologix.CIPService_GetAttributeSingle, paramPath(44, 9), nil)
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if v, err := item.Int16(); err != nil || v != 6000 {
		t.Errorf("get param 44: %d, %v", v, err)
	}

	if _, err := client.GenericCIPMessage(gologix.CIPService_SetAttributeSingle, paramPath(44, 9), []byte{0x88, 0x13}); err != nil {
		t.Fatalf("set: %v", err)
	}
	if drive.params[44] != 5000 {
		t.Errorf("param 44 = %d after set, want 5000", drive.params[44])
	}

	errCases := []struct {
		name string
		svc  gologix.CIPService
		path []byte
		data []byte
		want gologix.CIPStatus
	}{
		{"unknown parameter", gologix.CIPService_GetAttributeSingle, paramPath(99, 9), nil, gologix.CIPStatus_PathDestinationUnknown},
		{"unknown attribute", gologix.CIPService_GetAttributeSingle, paramPath(44, 1), nil, gologix.CIPStatus_AttributeNotSupported},
		{"read only", gologix.CIPService_SetAttributeSingle, paramPath(1, 9), []byte{0, 0}, gologix.CIPStatus_AttributeNotSettable},
		{"provider CIPError", gologix.CIPService_SetAttributeSingle, paramPath(2, 9), []byte{0, 0}, gologix.CIPStatus_DeviceStateConflict},
		{"short value", gologix.CIPService_SetAttributeSingle, paramPath(44, 9), []byte{1}, gologix.CIPStatus_NotEnoughData},
		{"long value", gologix.CIPService_SetAttributeSingle, paramPath(44, 9), []byte{1, 2, 3}, gologix.CIPStatus_TooMuchData},
		{"unregistered class", gologix.CIPService_GetAttributeSingle, []byte{0x20, 0x94, 0x24, 44, 0x30, 9}, nil, gologix.CIPStatus_PathDestinationUnknown},
	}
	for _, c := range errCases {
		if _, err := client.GenericCIPMessage(c.svc, c.path, c.data); !isStatus(err, c.want) {
			t.Errorf("%s: err %v, want status 0x%02X", c.name, err, byte(c.want))
		}
	}
	if drive.params[44] != 5000 {
		t.Errorf("param 44 = %d after rejected sets, want 5000", drive.params[44])
	}

	// identity is still served by the built-in object
	item, err = client.GenericCIPMessage(gologix.CIPService_GetAttributeSingle, []byte{0x20, 0x01, 0x24, 0x01, 0x30, 0x01}, nil)
	if err != nil {
		t.Fatalf("identity vendor: %v", err)
	}
	if _, err := item.Int16(); err != nil {
		t.Errorf("identity vendor payload: %v", err)
	}
}

func TestServerAttributeProviderUnconnected(t *testing.T) {
	drive, client := startDriveServer(t)
	conn, session := rawSession(t, client)

	// direct UCMM has no route; the provider registered at 1,0 answers
	get := append([]byte{byte(gologix.CIPService_GetAttributeSingle), 0x03}, paramPath(44, 9)...)
	got := sendRRData(t, conn, session, get)
	want := []byte{byte(gologix.CIPService_GetAttributeSingle.AsResponse()), 0, 0, 0, 0x70, 0x17}
	if !bytes.Equal(got, want) {
		t.Errorf("direct get: % X, want % X", got, want)
	}

	set := append([]byte{byte(gologix.CIPService_SetAttributeSingle), 0x03}, paramPath(44, 9)...)
	set = binary.LittleEndian.AppendUint16(set, 1234)
	got = sendRRData(t, conn, session, set)
	if !bytes.Equal(got, []byte{byte(gologix.CIPService_SetAttributeSingle.AsResponse()), 0, 0, 0}) || drive.params[44] != 1234 {
		t.Errorf("direct set: % X, param 44 = %d", got, drive.params[44])
	}

	// inside Unconnected_Send the route after the request picks the provider
	set = append([]byte{byte(gologix.CIPService_SetAttributeSingle), 0x03}, paramPath(44, 9)...)
	set = binary.LittleEndian.AppendUint16(set, 4321)
	got = unconnectedSend(t, conn, session, set, []byte{0x01, 0x00})
	if got[2] != byte(gologix.CIPStatus_OK) || drive.params[44] != 4321 {
		t.Errorf("routed set: % X, param 44 = %d", got, drive.params[44])
	}
	got = unconnectedSend(t, conn, session, get, []byte{0x01, 0x07})
	if got[2] != byte(gologix.CIPStatus_PathDestinationUnknown) {
		t.Errorf("get on unregistered route: % X, want status 0x05", got)
	}
}
