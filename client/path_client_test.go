package client

import (
	"bytes"
	"testing"

	"github.com/danomagnum/gologix/eip"
)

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
			path: []any{eip.CipObject_ConnectionManager},
			want: []byte{0x20, 0x06},
		},
		{
			name: "backplane to slot 0",
			path: []any{eip.CIPPort{PortNo: 1}, eip.CIPAddress(0)},
			want: []byte{0x01, 0x00},
		},
		{
			name: "connection manager instance 1",
			path: []any{eip.CipObject_ConnectionManager, eip.CIPInstance(1)},
			want: []byte{0x20, 0x06, 0x24, 0x01},
		},
		{
			name: "Symbol Object Instance 0",
			path: []any{eip.CipObject_Symbol, eip.CIPInstance(0)},
			want: []byte{0x20, 0x6B, 0x24, 0x00},
		},
		{
			name: "Symbol Object Instance 0 of tag 'Program:MainProgram'",
			path: []any{pmp_ioi, eip.CipObject_Symbol, eip.CIPInstance(0)},
			want: []byte{0x91, 0x13, 0x70, 0x72, 0x6f, 0x67, 0x72, 0x61, 0x6d, 0x3a, 0x6d, 0x61, 0x69,
				0x6e, 0x70, 0x72, 0x6f, 0x67, 0x72, 0x61, 0x6d, 0x00, 0x20, 0x6B, 0x24, 0x00},
		},
		{
			name: "Template Attributes Instance 0x02E9",
			path: []any{eip.CipObject_Template, eip.CIPInstance(0x02E9)},
			want: []byte{0x20, 0x6C, 0x25, 0x00, 0xE9, 0x02},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			have, err := eip.Serialize(tt.path...)
			if err != nil {
				t.Errorf("Problem building path. %v", err)
			}
			if !bytes.Equal(have.Bytes(), tt.want) {
				t.Errorf("ResultMismatch.\n Have %v\n Want %v\n", have.Bytes(), tt.want)
			}
		})
	}

}
