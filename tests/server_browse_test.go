package gologix_tests

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/danomagnum/gologix"
)

// These tests run against an in-process gologix server, so they need no
// hardware or test_config.json entries.

func startTestServer(t *testing.T, provider gologix.TagProvider, setup ...func(*gologix.PathRouter)) (*gologix.Server, *gologix.Client) {
	t.Helper()
	tcpListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen tcp: %v", err)
	}
	udpListener, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen udp: %v", err)
	}
	router := gologix.PathRouter{}
	path, err := gologix.ParsePath("1,0")
	if err != nil {
		t.Fatalf("parse path: %v", err)
	}
	router.Handle(path.Bytes(), provider)
	for _, f := range setup {
		f(&router)
	}

	srv := gologix.NewServer(&router)
	go func() { _ = srv.Serve(tcpListener, udpListener) }()
	t.Cleanup(func() {
		tcpListener.Close()
		udpListener.Close()
	})

	client := gologix.NewClient(tcpListener.Addr().String())
	if err := client.Connect(); err != nil {
		t.Fatalf("client connect: %v", err)
	}
	t.Cleanup(func() { client.Disconnect() })
	return srv, client
}

func TestServerListServices(t *testing.T) {
	_, client := startTestServer(t, &gologix.MapTagProvider{})

	services, err := client.ListServices()
	if err != nil {
		t.Fatalf("ListServices: %v", err)
	}
	if len(services) != 1 {
		t.Fatalf("got %d services, want 1", len(services))
	}
	if services[0].Name != "Communications" || services[0].EncapProtocolVersion != 1 {
		t.Errorf("got %+v, want Communications v1", services[0])
	}
}

func TestServerForwardCloseReplies(t *testing.T) {
	_, client := startTestServer(t, &gologix.MapTagProvider{})

	start := time.Now()
	if err := client.Disconnect(); err != nil {
		t.Fatalf("Disconnect: %v", err)
	}
	// without a Forward_Close reply the client waits out its full socket timeout.
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("Disconnect took %v; server didn't answer Forward_Close", d)
	}
}

func TestServerConnectedGetAttrSingle(t *testing.T) {
	provider := &gologix.MapTagProvider{}
	if err := provider.TagWrite("canary", int32(7)); err != nil {
		t.Fatal(err)
	}
	srv, client := startTestServer(t, provider)

	// connected reply header: sequence count, reply service, reserved, general status, extended status size.
	type replyHeader struct {
		SequenceCount uint16
		Service       gologix.CIPService
		Reserved      byte
		Status        gologix.CIPStatus
		ExtStatusSize byte
	}
	attrReply := func(attr gologix.CIPAttribute) (replyHeader, []byte) {
		t.Helper()
		item, err := client.GetAttrSingle(gologix.CIPClass(gologix.CipObject_Identity), 1, attr)
		if err != nil {
			t.Fatalf("GetAttrSingle(%d): %v", attr, err)
		}
		item.Reset()
		var hdr replyHeader
		if err := item.DeSerialize(&hdr); err != nil {
			t.Fatalf("reply header: %v", err)
		}
		return hdr, item.Data[item.Pos:]
	}

	hdr, data := attrReply(1)
	if hdr.Service != gologix.CIPService_GetAttributeSingle.AsResponse() || hdr.Status != gologix.CIPStatus_OK {
		t.Fatalf("vendor reply header %+v", hdr)
	}
	vendor := srv.Attributes[1].(int16)
	if want := binary.LittleEndian.AppendUint16(nil, uint16(vendor)); !bytes.Equal(data, want) {
		t.Errorf("vendor data % X, want % X", data, want)
	}

	_, data = attrReply(7)
	name := srv.Attributes[7].(string)
	if want := append([]byte{byte(len(name))}, name...); !bytes.Equal(data, want) {
		t.Errorf("product name data % X, want % X", data, want)
	}

	_, err := client.GetAttrSingle(gologix.CIPClass(gologix.CipObject_Identity), 1, 99)
	var cipErr *gologix.CIPError
	if !errors.As(err, &cipErr) || cipErr.Code != byte(gologix.CIPStatus_AttributeNotSupported) {
		t.Errorf("unknown attribute: err = %v, want a CIPError with status 0x%X", err, gologix.CIPStatus_AttributeNotSupported)
	}

	// an error reply must leave the connection usable.
	var v int32
	if err := client.Read("canary", &v); err != nil || v != 7 {
		t.Fatalf("read after error reply: %v (%d)", err, v)
	}
}

func TestServerListAllTags(t *testing.T) {
	provider := &gologix.MapTagProvider{}
	// enough tags to need several PartialTransfer pages.
	const n = 60
	for i := 0; i < n; i++ {
		if err := provider.TagWrite(fmt.Sprintf("scalar_tag_%02d", i), int32(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := provider.TagWrite("array_tag", []int16{1, 2, 3, 4, 5}); err != nil {
		t.Fatal(err)
	}
	_, client := startTestServer(t, provider)

	if err := client.ListAllTags(0); err != nil {
		t.Fatalf("ListAllTags: %v", err)
	}
	if len(client.KnownTags) != n+1 {
		t.Fatalf("got %d tags, want %d", len(client.KnownTags), n+1)
	}
	kt, ok := client.KnownTags["scalar_tag_42"]
	if !ok || kt.Info.Type != gologix.CIPTypeDINT || len(kt.Array_Order) != 0 {
		t.Errorf("scalar_tag_42 = %+v", kt)
	}
	kt, ok = client.KnownTags["array_tag"]
	if !ok || kt.Info.Type != gologix.CIPTypeINT || len(kt.Array_Order) != 1 || kt.Array_Order[0] != 5 {
		t.Errorf("array_tag = %+v", kt)
	}
}
