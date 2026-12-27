package gologix

import (
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"
)

type serverConnection struct {
	ID   uint16
	OT   uint32
	TO   uint32
	RPI  time.Duration
	Path []byte
	// Open is read by the IO goroutine and cleared by forward close, so it
	// is atomic.
	Open atomic.Bool

	// Timeout is how long the connection may go without a packet from the
	// originator before it is closed (O->T RPI x timeout multiplier, per CIP
	// Vol 1 3-4.4.9). Zero means never.
	Timeout time.Duration
	// lastRx is when the last O->T packet arrived, in UnixNano.
	lastRx atomic.Int64
}

// touch records that the originator was heard from.
func (c *serverConnection) touch(now time.Time) { c.lastRx.Store(now.UnixNano()) }

// timedOut reports whether the originator has been silent longer than
// Timeout, for example a PLC that lost power or its network without sending
// a forward close.
func (c *serverConnection) timedOut(now time.Time) bool {
	return c.Timeout > 0 && now.Sub(time.Unix(0, c.lastRx.Load())) > c.Timeout
}

// connectionTimeout is the O->T RPI times the forward open's timeout
// multiplier (code n means x 4<<n; codes above 7 are reserved, so they are
// treated as 7).
func connectionTimeout(otRPI time.Duration, multiplierCode byte) time.Duration {
	if multiplierCode > 7 {
		multiplierCode = 7
	}
	return otRPI * time.Duration(4<<multiplierCode)
}

type serverConnectionManager struct {
	Connections []*serverConnection
	Lock        sync.RWMutex
	Logger      *slog.Logger
}

func (cm *serverConnectionManager) Init(logger *slog.Logger) {
	cm.Connections = make([]*serverConnection, 0, 32)
	cm.Logger = logger
}
func (cm *serverConnectionManager) Add(conn *serverConnection) {
	cm.Logger.Info("New Managed Connection.", "id", conn.ID, "ot", conn.OT, "to", conn.TO, "rpi", conn.RPI, "timeout", conn.Timeout, "path", conn.Path)
	cm.Lock.Lock()
	defer cm.Lock.Unlock()
	cm.Connections = append(cm.Connections, conn)
}
func (cm *serverConnectionManager) GetByID(ID uint16) (*serverConnection, error) {
	cm.Lock.RLock()
	defer cm.Lock.RUnlock()
	for _, conn := range cm.Connections {
		if conn.ID == ID {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("couldn't find connection %v by ID", ID)
}
func (cm *serverConnectionManager) GetByOT(OT uint32) (*serverConnection, error) {
	cm.Lock.RLock()
	defer cm.Lock.RUnlock()
	for _, conn := range cm.Connections {
		if conn.OT == OT {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("couldn't find connection %v by OT", OT)
}
func (cm *serverConnectionManager) GetByTO(TO uint32) (*serverConnection, error) {
	cm.Lock.RLock()
	defer cm.Lock.RUnlock()
	for _, conn := range cm.Connections {
		if conn.TO == TO {
			return conn, nil
		}
	}
	return nil, fmt.Errorf("couldn't find connection %v by TO", TO)
}
func (cm *serverConnectionManager) CloseByID(ID uint16) error {
	cm.Lock.Lock()
	defer cm.Lock.Unlock()
	for i, conn := range cm.Connections {
		if conn.ID == ID {
			conn.Open.Store(false)
			if len(cm.Connections) == 1 {
				cm.Connections = make([]*serverConnection, 0, 32)
				return nil
			}
			cm.Connections[i] = cm.Connections[len(cm.Connections)-1]
			cm.Connections = cm.Connections[:len(cm.Connections)-1]
			return nil
		}
	}
	return fmt.Errorf("couldn't find connection %v by ID", ID)
}
func (cm *serverConnectionManager) CloseByOT(OT uint32) error {
	cm.Lock.Lock()
	defer cm.Lock.Unlock()
	for i, conn := range cm.Connections {
		if conn.OT == OT {
			conn.Open.Store(false)
			if len(cm.Connections) == 1 {
				cm.Connections = make([]*serverConnection, 0, 32)
				return nil
			}
			cm.Connections[i] = cm.Connections[len(cm.Connections)-1]
			cm.Connections = cm.Connections[:len(cm.Connections)-1]
			return nil
		}
	}
	return fmt.Errorf("couldn't find connection %v by OT", OT)
}
func (cm *serverConnectionManager) CloseByTO(TO uint32) error {
	cm.Lock.Lock()
	defer cm.Lock.Unlock()
	for i, conn := range cm.Connections {
		if conn.TO == TO {
			conn.Open.Store(false)
			if len(cm.Connections) == 1 {
				cm.Connections = make([]*serverConnection, 0, 32)
				return nil
			}
			cm.Connections[i] = cm.Connections[len(cm.Connections)-1]
			cm.Connections = cm.Connections[:len(cm.Connections)-1]
			return nil
		}
	}
	return fmt.Errorf("couldn't find connection %v by TO", TO)
}
