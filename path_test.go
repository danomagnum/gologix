package gologix

import (
	"bytes"
	"fmt"
	"testing"
)

func TestPath(t *testing.T) {
	var tests = []struct {
		path string
		want []byte
	}{
		{
			"1,0,2,172.25.58.11,1,1",
			[]byte{0x01, 0x00, 0x12, 0x0C, 0x31, 0x37, 0x32, 0x2E, 0x32, 0x35, 0x2E, 0x35, 0x38, 0x2E, 0x31, 0x31, 0x01, 0x01},
		},
		{
			"1,0,32,2,36,1",
			[]byte{0x01, 0x00, 0x20, 0x02, 0x24, 0x01},
		},
		{
			"1,0",
			[]byte{0x01, 0x00},
		},
	}

	for _, tt := range tests {

		testname := fmt.Sprintf("path: %s", tt.path)
		t.Run(testname, func(t *testing.T) {
			res, err := ParsePath(tt.path)
			if err != nil {
				t.Errorf("Error in pathgen for %s. %v", tt.path, err)
			}
			if !check_bytes(res.Bytes(), tt.want) {
				t.Errorf("Wrong Value for result.  \nWanted %v. \nGot    %v", tt.want, res)
			}
		})
	}

}

func check_bytes(s0, s1 []byte) bool {
	if len(s1) != len(s0) {
		return false
	}
	for i := range s0 {
		if s0[i] != s1[i] {
			return false
		}

	}
	return true
}

func TestPathBuild(t *testing.T) {
	client := Client{}
	client.SocketTimeout = 0

	pmp_ioi, err := client.newIOI("Program:MainProgram", 16)
	if err != nil {
		t.Errorf("problem creating pmp ioi. %v", err)
	}

	tests := []struct {
		name string
		path []any
		want []byte
	}{
		{
			name: "connection manager only",
			path: []any{CipObject_ConnectionManager},
			want: []byte{0x20, 0x06},
		},
		{
			name: "backplane to slot 0",
			path: []any{CIPPort{PortNo: 1}, CIPAddress(0)},
			want: []byte{0x01, 0x00},
		},
		{
			name: "connection manager instance 1",
			path: []any{CipObject_ConnectionManager, CIPInstance(1)},
			want: []byte{0x20, 0x06, 0x24, 0x01},
		},
		{
			name: "Symbol Object Instance 0",
			path: []any{CipObject_Symbol, CIPInstance(0)},
			want: []byte{0x20, 0x6B, 0x24, 0x00},
		},
		{
			name: "Symbol Object Instance 0 of tag 'Program:MainProgram'",
			path: []any{pmp_ioi, CipObject_Symbol, CIPInstance(0)},
			want: []byte{0x91, 0x13, 0x70, 0x72, 0x6f, 0x67, 0x72, 0x61, 0x6d, 0x3a, 0x6d, 0x61, 0x69,
				0x6e, 0x70, 0x72, 0x6f, 0x67, 0x72, 0x61, 0x6d, 0x00, 0x20, 0x6B, 0x24, 0x00},
		},
		{
			name: "Template Attributes Instance 0x02E9",
			path: []any{CipObject_Template, CIPInstance(0x02E9)},
			want: []byte{0x20, 0x6C, 0x25, 0x00, 0xE9, 0x02},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			have, err := Serialize(tt.path...)
			if err != nil {
				t.Errorf("Problem building path. %v", err)
			}
			if !check_bytes(have.Bytes(), tt.want) {
				t.Errorf("ResultMismatch.\n Have %v\n Want %v\n", have.Bytes(), tt.want)
			}
		})
	}

}

func TestPathBuilder(t *testing.T) {

	tests := []struct {
		name string
		path *PathBuilder
		want []byte
	}{
		{
			name: "connection manager only",
			path: (&PathBuilder{}).Class(CipObject_ConnectionManager),
			want: []byte{0x20, 0x06},
		},
		{
			name: "backplane to slot 0",
			path: (&PathBuilder{}).Port(1).Slot(0),
			want: []byte{0x01, 0x00},
		},
		{
			name: "connection manager instance 1",
			path: (&PathBuilder{}).Class(CipObject_ConnectionManager).Instance(1),
			want: []byte{0x20, 0x06, 0x24, 0x01},
		},
		{
			name: "Symbol Object Instance 0",
			path: (&PathBuilder{}).Class(CipObject_Symbol).Instance(0),
			want: []byte{0x20, 0x6B, 0x24, 0x00},
		},
		{
			name: "Symbol Object Instance 0 of tag 'Program:MainProgram'",
			path: (&PathBuilder{}).Symbolic("program:mainprogram").Class(CipObject_Symbol).Instance(0),
			want: []byte{0x91, 0x13, 0x70, 0x72, 0x6f, 0x67, 0x72, 0x61, 0x6d, 0x3a, 0x6d, 0x61, 0x69,
				0x6e, 0x70, 0x72, 0x6f, 0x67, 0x72, 0x61, 0x6d, 0x00, 0x20, 0x6B, 0x24, 0x00},
		},
		{
			name: "Template Attributes Instance 0x02E9",
			path: (&PathBuilder{}).Class(CipObject_Template).Instance(0x02E9),
			want: []byte{0x20, 0x6C, 0x25, 0x00, 0xE9, 0x02},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pb := tt.path
			if pb.Err != nil {
				t.Errorf("Problem building path. %v", pb.Err)
			}
			if !check_bytes(pb.Bytes(), tt.want) {
				t.Errorf("ResultMismatch.\n Have %v\n Want %v\n", pb.Bytes(), tt.want)
			}
		})
	}

}

func TestPathSegments(t *testing.T) {
	tests := []struct {
		name string
		seg  Serializable
		want []byte
	}{
		{"any device key", CIPElectronicKey{}, []byte{0x34, 0x04, 0, 0, 0, 0, 0, 0, 0, 0}},
		{
			"1769-L27ERM v35 key, compatible",
			CIPElectronicKey{VendorID: 1, DeviceType: 0x0E, ProductCode: 151, MajorRev: 35 | 0x80, MinorRev: 11},
			[]byte{0x34, 0x04, 0x01, 0x00, 0x0E, 0x00, 0x97, 0x00, 0xA3, 0x0B},
		},
		{"connection point 1", CIPConnectionPoint(1), []byte{0x2C, 0x01}},
		{"connection point 255", CIPConnectionPoint(255), []byte{0x2C, 0xFF}},
		{"connection point 256", CIPConnectionPoint(256), []byte{0x2D, 0x00, 0x00, 0x01}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.seg.Bytes()
			if !bytes.Equal(got, tt.want) {
				t.Errorf("Bytes() = % x, want % x", got, tt.want)
			}
			if tt.seg.Len() != len(tt.want) {
				t.Errorf("Len() = %d, want %d", tt.seg.Len(), len(tt.want))
			}
		})
	}
}
