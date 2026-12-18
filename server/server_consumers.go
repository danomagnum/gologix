package server

import (
	"math/rand"
	"net"
)

// ConsumedPacket is a UDP packet the server routed to a consumer.
type ConsumedPacket struct {
	Seq  uint32 // sequence address item's sequence number
	Data []byte // connected data item: 2 byte CIP sequence count, then the tag data
	From net.Addr
}

// consumer is the server's handle on one subscription.
type Consumer struct {
	In   chan ConsumedPacket
	Stop chan error
}

// deliver hands a packet to the subscription without ever blocking the server's UDP loop.
func (c *Consumer) deliver(p ConsumedPacket) {
	select {
	case c.In <- p:
	default: // subscription is behind; it only wants the newest data anyway.
	}
}

func (srv *Server) RegisterConsumer(c *Consumer) uint32 {
	srv.lazyInit()
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	for {
		id := rand.Uint32()
		if id == 0 {
			continue
		}
		if _, taken := srv.consumers[id]; taken {
			continue
		}
		srv.consumers[id] = c
		return id
	}
}

func (srv *Server) UnregisterConsumer(id uint32) {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	delete(srv.consumers, id)
}

func (srv *Server) LookupConsumer(id uint32) *Consumer {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	return srv.consumers[id]
}

// ConsumerCount is the number of consumers registered with the server.
func (srv *Server) ConsumerCount() int {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	return len(srv.consumers)
}

// endConsumers ends every subscription with err. Called when the server stops.
func (srv *Server) endConsumers(err error) {
	srv.consumersMu.Lock()
	defer srv.consumersMu.Unlock()
	for id, c := range srv.consumers {
		select {
		case c.Stop <- err:
		default:
		}
		delete(srv.consumers, id)
	}
}
