package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"time"

	"github.com/danomagnum/gologix"
)

// Demo program showing the errors you're most likely to run into and how to tell them apart.
//
// gologix errors fall into a few groups, and each can be checked with errors.As or errors.Is
// rather than by matching the message text:
//
//   - The controller answered, but said no: a bad tag name, an index out of range, a write of
//     the wrong type. errors.As finds a *gologix.CIPError holding the controller's status code
//     (and extended status, when it sent one).
//   - The network failed: the controller can't be reached, or stopped answering. errors.As finds
//     a *net.OpError (or the error is io.EOF, if the controller closed the connection). After one
//     of these mid-request, the client disconnects, since it can't know what the controller still
//     has queued.
//   - Your context ended: errors.Is matches context.Canceled or context.DeadlineExceeded.
//   - Anything else is local: the controller's reply was fine but couldn't be decoded into the
//     Go value you gave it, or the client wasn't connected.
//
// Change these to a controller and tags you have. dintTag should be a DINT, and dintArrayTag a
// DINT array shorter than 9999 elements.
const (
	plcAddress   = "192.168.2.241"
	dintTag      = "TestDINT"
	dintArrayTag = "TestDINTArr"
)

func main() {
	connectErrors()

	client := gologix.NewClient(plcAddress)
	err := client.Connect()
	if err != nil {
		log.Fatalf("Error opening client. %v", err)
	}
	defer client.Disconnect()

	controllerErrors(client)
	localErrors(client)
	contextErrors(client)
}

// connectErrors shows what a failed connection looks like.
func connectErrors() {
	// 192.0.2.1 is reserved for documentation, so nothing answers there.
	client := gologix.NewClient("192.0.2.1")
	client.SocketTimeout = time.Second
	err := client.Connect()
	show("connect to a controller that isn't there", err)
	// cannot connect to controller: dial tcp 192.0.2.1:44818: i/o timeout

	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Timeout() {
		log.Printf("  -> the controller didn't answer in time. Check the address and the network.")
	}

	// With AutoConnect off, a client that isn't connected refuses requests instead of connecting.
	// There's no error value to check for this; check client.Connected() first instead.
	client.AutoConnect = false
	var v int32
	err = client.Read(dintTag, &v)
	show("read without connecting", err)
	// could not start read: not connected and AutoConnect not enabled
	log.Printf("  -> client.Connected() = %v", client.Connected())
}

// controllerErrors shows requests the controller turns down. Each of these is a *gologix.CIPError.
func controllerErrors(client *gologix.Client) {
	var v int32

	// A tag that doesn't exist. Logix answers with a path segment error (0x04).
	err := client.Read("NoSuchTag", &v)
	show("read a tag that doesn't exist", err)
	if isStatus(err, gologix.CIPStatus_PathSegmentError) {
		log.Printf("  -> no tag by that name. Check the spelling and whether it's program scoped (Program:Name.Tag).")
	}

	// An array index past the end, or a member the tag doesn't have: path destination unknown (0x05).
	err = client.Read(dintArrayTag+"[9999]", &v)
	show("read past the end of an array", err)
	if isStatus(err, gologix.CIPStatus_PathDestinationUnknown) {
		log.Printf("  -> the tag exists, but not that element or member.")
	}

	// Writing a value of the wrong type. Logix answers with general error 0xFF and extended status
	// 0x2107: the type sent doesn't match the tag's type.
	err = client.Write(dintTag, float32(1.5))
	show("write a REAL to a DINT", err)
	var cipErr *gologix.CIPError
	if errors.As(err, &cipErr) && cipErr.Code == 0xFF && cipErr.Extended == 0x2107 {
		log.Printf("  -> wrong type. %s is a DINT, so write an int32.", dintTag)
	}

	// Multi-tag reads stop at the first tag the controller rejects, and the error names it.
	values := map[string]any{dintTag: int32(0), "NoSuchTag": int32(0)}
	err = client.ReadMap(values)
	show("read several tags, one missing", err)

	// Get attribute requests work the same way: here, an attribute the Identity object doesn't have.
	_, err = client.GetAttrSingle(gologix.CipObject_Identity, 1, 99)
	show("get an attribute that doesn't exist", err)
	if isStatus(err, gologix.CIPStatus_AttributeNotSupported) {
		log.Printf("  -> the object doesn't have that attribute.")
	}

	// Code that checks for a gologix.CIPStatusError (the type GenericCIPMessage has always
	// returned) finds one in all of these too.
	var statusErr gologix.CIPStatusError
	if errors.As(err, &statusErr) {
		log.Printf("  -> as a CIPStatusError: status 0x%02X", byte(statusErr.Status))
	}

	// After any of these the connection is still good.
	err = client.Read(dintTag, &v)
	show("read a good tag afterwards", err)
}

// localErrors shows failures that happen on this side: the controller answered fine, but the
// reply couldn't be decoded into the value passed in. These aren't CIPErrors.
func localErrors(client *gologix.Client) {
	var short int16
	err := client.Read(dintTag, &short)
	show("read a DINT into an int16", err)
	// couldn't convert to correct type
	var cipErr *gologix.CIPError
	if err != nil && !errors.As(err, &cipErr) {
		log.Printf("  -> the controller sent the data; the Go type doesn't match. %s is a DINT, so read it into an int32.", dintTag)
	}
}

// contextErrors shows requests ended by their context.
func contextErrors(client *gologix.Client) {
	var v int32

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := client.ReadWithContext(ctx, dintTag, &v)
	show("read with a cancelled context", err)
	if errors.Is(err, context.Canceled) {
		log.Printf("  -> cancelled before it was sent, so the connection is still good: Connected() = %v", client.Connected())
	}

	ctx, cancel = context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	<-ctx.Done()
	err = client.ReadWithContext(ctx, dintTag, &v)
	show("read with a deadline that has passed", err)
	if errors.Is(err, context.DeadlineExceeded) {
		log.Printf("  -> timed out. A deadline that runs out while waiting for the reply also disconnects the client.")
	}
}

// isStatus reports whether err is the controller answering with the given status.
func isStatus(err error, status gologix.CIPStatus) bool {
	var cipErr *gologix.CIPError
	return errors.As(err, &cipErr) && cipErr.Code == byte(status)
}

// show logs err and what kind of error it is.
func show(what string, err error) {
	var cipErr *gologix.CIPError
	var opErr *net.OpError
	kind := "local error"
	switch {
	case err == nil:
		log.Printf("%s: ok", what)
		return
	case errors.As(err, &cipErr):
		kind = fmt.Sprintf("controller said no: status 0x%02X, extended 0x%04X", cipErr.Code, cipErr.Extended)
	// check for a network error before the context errors: a network timeout also matches
	// context.DeadlineExceeded.
	case errors.As(err, &opErr), errors.Is(err, io.EOF):
		kind = "network error"
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		kind = "context ended"
	}
	log.Printf("%s: %s\n  %v", what, kind, err)
}
