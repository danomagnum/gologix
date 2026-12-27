package main

import (
	"context"
	"errors"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/danomagnum/gologix"
	"github.com/danomagnum/gologix/lgxtypes"
)

// Demo program for consuming a produced tag named "TestProduce" from the controller.
//
// A produced tag is pushed to us over UDP every RPI instead of us polling it with reads.
// In the controller, TestProduce is a controller scoped tag set as "Produced", of this UDT:
//
//	ProdConTest
//	    Connection_Status  CONNECTION_STATUS
//	    d0                 DINT
//	    d1                 DINT
//
// Make sure the controller can reach this machine on UDP port 2222.
//
// Press Ctrl-C to stop.

// a struct that matches the produced tag's layout.  lgxtypes.CONNECTION_STATUS decodes the
// controller's RunMode and ConnectionFaulted flags.
type ProdConTest struct {
	ConnectionStatus lgxtypes.CONNECTION_STATUS
	D0               int32
	D1               int32
}

func main() {
	// cancelling this context stops the consume. Here, Ctrl-C cancels it.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// The controller sends the produced data to UDP port 2222 on this machine. A gologix server
	// listens on that port and hands each packet to the right consume. You only need one server,
	// however many tags or controllers you consume from.
	//
	// The server also listens on TCP port 44818, so nothing else on this machine can be using
	// 44818 or 2222.  With an empty router it just turns away anything that connects to it.
	server := gologix.NewServer(gologix.NewRouter())
	go func() {
		err := server.ListenAndServe()
		if err != nil && !errors.Is(err, gologix.ErrServerClosed) {
			log.Printf("server stopped: %v", err)
			stop()
		}
	}()
	defer server.Close()

	// setup the client the same way as for reading tags.  The consume connection is opened through
	// the client, so it uses the client's path to the controller.
	client := gologix.NewClient("192.168.2.241")
	err := client.Connect()
	if err != nil {
		log.Printf("Error opening client. %v", err)
		return
	}
	defer client.Disconnect()

	// start consuming.  The RPI is how often the controller sends us the data.
	sub, err := gologix.Consume[ProdConTest](ctx, client, server, "TestProduce", gologix.ConsumeOptions{
		RPI: 100 * time.Millisecond,
	})
	if err != nil {
		log.Printf("Error consuming TestProduce. %v", err)
		return
	}

	// sub.C gets a new value every time the controller sends new data.  It only holds the latest
	// value, so if this loop falls behind it skips old values instead of building up a backlog.
	for v := range sub.C {
		if !v.ConnectionStatus.RunMode {
			log.Printf("controller is not in run mode")
		}
		log.Printf("TestProduce: %+v", v)
	}

	// sub.C is closed when the consume ends.  sub.Err() says why:
	//   context.Canceled            we cancelled it (Ctrl-C here)
	//   gologix.ErrConsumeTimeout   the controller stopped sending (faulted, program download, cable pulled...)
	//   gologix.ErrServerClosed     the server was closed
	// To keep consuming after a timeout, call Consume again.
	err = sub.Err()
	switch {
	case errors.Is(err, context.Canceled):
		log.Printf("stopped")
	case errors.Is(err, gologix.ErrConsumeTimeout):
		log.Printf("controller stopped sending TestProduce")
	default:
		log.Printf("consume ended: %v", err)
	}

	// If you would rather decode the data yourself, gologix.ConsumeRaw gives you the raw bytes of
	// each packet instead.  You have to tell it the tag's size in bytes:
	//
	//	sub, err := gologix.ConsumeRaw(ctx, client, server, "TestProduce", 12, gologix.ConsumeOptions{})
	//	for p := range sub.C {
	//		log.Printf("seq %d: % x", p.Seq, p.Data)
	//	}
}
