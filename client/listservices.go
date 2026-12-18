package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"

	"github.com/danomagnum/gologix/eip"
)

// This function sends a List Services command to discover what communication services
// the device supports. This is useful for device discovery, capability checking,
// and diagnostic purposes.
//
// Returns a slice of CIPListService structures containing:
//   - EncapProtocolVersion: The encapsulation protocol version supported
//   - Capabilities: Service capability flags indicating supported features
//   - Name: Human-readable service name
//
// Common services you might see include:
//   - "Communications": Standard CIP communications service
//   - "Directory Object": Object directory service
//   - "File Object": File transfer service
//
// Example:
//
//	services, err := client.ListServices()
//	if err != nil {
//	    log.Fatal(err)
//	}
//
//	for _, service := range services {
//	    fmt.Printf("Service: %s\n", service.Name)
//	    fmt.Printf("  Protocol Version: %d\n", service.EncapProtocolVersion)
//	    fmt.Printf("  Capabilities: 0x%04X\n", service.Capabilities)
//	}
//
// This function is typically used in conjunction with ListIdentity() for comprehensive
// device discovery and capability assessment.
//
// Note: The device must be connected before calling this function.
func (client *Client) ListServices() ([]CIPListService, error) {
	return client.ListServicesWithContext(context.Background())
}

// ListServicesWithContext is ListServices with a caller-supplied context.
func (client *Client) ListServicesWithContext(ctx context.Context) ([]CIPListService, error) {
	client.Logger.Debug("listing services")

	_, data, err := client.send_recv_data(ctx, eip.CIPCommandListServices)
	if err != nil {
		return nil, err
	}

	items, err := eip.ReadItems(data)
	if err != nil {
		return nil, fmt.Errorf("couldn't parse items. %w", err)
	}

	services := make([]CIPListService, len(items))
	for i, item := range items {
		err := services[i].ParseFromBytes(item.Data)
		if err != nil {
			return nil, fmt.Errorf("problem reading list services response. %w", err)
		}
	}

	return services, nil
}

type CIPListService struct {
	EncapProtocolVersion uint16
	Capabilities         eip.ServiceCapabilityFlags
	Name                 string
}

func (s *CIPListService) ParseFromBytes(data []byte) error {
	buf := bytes.NewBuffer(data)

	err := binary.Read(buf, binary.LittleEndian, &s.EncapProtocolVersion)
	if err != nil {
		return fmt.Errorf("problem reading list services response. field EncapProtocolVersion %w", err)
	}

	err = binary.Read(buf, binary.LittleEndian, &s.Capabilities)
	if err != nil {
		return fmt.Errorf("problem reading list services response. field CapFlags %w", err)
	}

	// The name field is a 16 byte null terminated string
	name := make([]byte, 16)
	err = binary.Read(buf, binary.LittleEndian, &name)
	if err != nil {
		return fmt.Errorf("problem reading list services response. field Name %w", err)
	}
	// Remove any trailing NULL characters from the name
	s.Name = string(bytes.TrimRight(name, "\x00"))

	return nil
}
