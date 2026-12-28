# consumer

The `consumer` package consumes a Logix controller's produced tags. The controller sends a produced tag to us over UDP at a fixed rate, so there is no polling.

Everything here is also available from the main `gologix` package, which is what the examples below use.

## Setup

You need two things:

- A **server** to receive the data. One server is enough for any number of tags and controllers.
- A **client** connected to the controller, to open and close the connection for each tag. You can still use it to read and write.

The tag has to be a controller scoped tag set up as *Produced* in the controller, with enough consumers allowed for this one.

The controller has to be able to reach this machine on UDP port 2222. The server also listens on TCP port 44818, so nothing else on the machine can be using either port.

## Consuming into a struct

`Consume` decodes the data into a go type that matches the tag. This is an abridged version of `/examples/Consume`.

```go
package main

import (
	"context"
	"log"
	"time"

	"github.com/danomagnum/gologix"
	"github.com/danomagnum/gologix/lgxtypes"
)

type ProdConTest struct {
	ConnectionStatus lgxtypes.CONNECTION_STATUS
	D0               int32
	D1               int32
}

func main() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel() // cancelling the context stops consuming

	server := gologix.NewServer(gologix.NewRouter())
	go server.ListenAndServe()
	defer server.Close()

	client := gologix.NewClient("192.168.2.241")
	err := client.Connect()
	if err != nil {
		log.Printf("Error opening client: %v", err)
		return
	}
	defer client.Disconnect()

	sub, err := gologix.Consume[ProdConTest](ctx, client, server, "TestProduce", gologix.ConsumeOptions{
		RPI: 100 * time.Millisecond,
	})
	if err != nil {
		log.Printf("Error consuming TestProduce: %v", err)
		return
	}
	for v := range sub.C {
		log.Printf("TestProduce: %+v", v)
	}
	log.Printf("Stopped: %v", sub.Err())
}
```

## Consuming without a go type

`ConsumeKnown` uses the type description from the controller instead, and gives you a `map[string]any` with the member names as the keys. It takes a tag from the client's tag list. With the same server and client as above:

```go
err = client.ListAllTags(0)
if err != nil {
	log.Printf("Error getting tag list: %v", err)
	return
}
tag, ok := client.KnownTags["testproduce"] // the keys are lower case
if !ok {
	log.Printf("There is no TestProduce tag")
	return
}
sub, err := gologix.ConsumeKnown(ctx, client, server, tag, gologix.ConsumeOptions{})
if err != nil {
	log.Printf("Error consuming TestProduce: %v", err)
	return
}
for m := range sub.C {
	log.Printf("d0 = %v", m["d0"])
}
```

UDTs inside of the tag are maps as well, and arrays are slices. See `KnownTag.ToMap` for the details, and `/examples/ReadKnown` for reading tags the same way.

## Raw data

`ConsumeRaw` gives you the bytes of every packet, with the time and sequence count, to decode yourself. You have to tell it the size of the tag, and set `ConnectionStatus` in the options if the tag starts with a `CONNECTION_STATUS`.

## Subscriptions

All three return a `Subscription`.

- `C` gets a value for every packet with a new sequence count. That doesn't mean the tag has changed: the same value can come several times in a row. It only holds the latest one, so if you read it too slowly you miss old values instead of falling behind.
- `C` is closed when the subscription ends, and then `Err()` says why:

| Error | Reason |
| --- | --- |
| `context.Canceled` | You cancelled the context. |
| `ErrConsumeTimeout` | The controller stopped sending. |
| `ErrServerClosed` | The server was closed. |

It doesn't reconnect by itself. To keep going after a timeout, consume the tag again.

## Options

The zero value of `ConsumeOptions` works for most tags.

| Option | Default | |
| --- | --- | --- |
| `RPI` | 20 ms | How often the controller sends the data. |
| `HeartbeatRPI` | 1 s | How often we tell the controller that we are still here. |
| `TimeoutMultiplier` | 0 (x4) | How many heartbeats can be missed before the controller drops the connection, as the CIP code: 0 = x4, 1 = x8 ... 7 = x512. |
| `Timeout` | multiplier x `RPI`, at least 1 s | How long we wait for data before giving up. |
| `Size` | from the type | Size of the tag in bytes. It has to match exactly. |
| `ConnectionStatus` | from the type | The tag starts with a `CONNECTION_STATUS`. |

## Troubleshooting

- **The connection is refused:** the tag may not be produced. The tag list doesn't say which ones are, so trying is the only way to find out. The size could also be wrong, or the tag could already have as many consumers as it allows.
- **Extended status 0x0814:** the tag starts with a `CONNECTION_STATUS` and your type doesn't, or the other way around. Use `lgxtypes.CONNECTION_STATUS` as the type of the first field.
- **It connects, but ends with `ErrConsumeTimeout` without any data:** check that a firewall isn't blocking UDP port 2222.
- **`Consume` hangs:** it waits for the server to start listening. Check the error from `ListenAndServe`, as something else may be using the ports.
- **The data is too big:** this package can consume at most 509 bytes, as it only uses standard size connections.
