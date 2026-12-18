package client

import (
	"context"
	"fmt"
	"strings"

	"github.com/danomagnum/gologix/eip"
)

func (client *Client) ListAllPrograms() error {
	return client.ListAllProgramsWithContext(context.Background())
}

// ListAllProgramsWithContext is ListAllPrograms with a caller-supplied context.
func (client *Client) ListAllProgramsWithContext(ctx context.Context) error {
	client.Logger.Debug("listing all programs")

	// for generic messages we need to create the cip path ourselves.  The serialize function can be used to do this.
	path, err := eip.Serialize(eip.CipObject_Programs, eip.CIPInstance(0))
	if err != nil {
		client.Logger.Warn("could not serialize path", "error", err)
		return err
	}

	number_of_attr_to_receive := 1
	attr_28_program_name := 28
	msg_data, err := eip.Serialize(uint16(number_of_attr_to_receive), uint16(attr_28_program_name))
	if err != nil {
		client.Logger.Warn("could not serialize message data", "error", err)
		return err
	}

	resp, err := client.GenericCIPMessageWithContext(ctx, eip.CIPService_GetInstanceAttributeList, path.Bytes(), msg_data.Bytes())
	if err != nil {
		client.Logger.Warn("problem reading programs directly  Some controllers don't support this method. Use ListAllTags to attempt fallback.", "error", err)
		return fmt.Errorf("problem reading programs: %w", err)
	}

	results := make(map[string]*KnownProgram)

	for {
		var hdr listprograms_resp_header
		err = resp.DeSerialize(&hdr)
		if err != nil {
			client.Logger.Debug("got last item")
			break
		}

		// read the name
		name := make([]byte, hdr.NameLen)
		err = resp.DeSerialize(&name)
		if err != nil {
			client.Logger.Warn("could not read name", "error", err)
			return err
		}

		// convert the name to a string
		namestr := strings.TrimSpace(string(name))
		results[namestr] = &KnownProgram{ID: eip.CIPInstance(hdr.InstanceID), Name: namestr}
	}

	client.KnownPrograms = results

	return nil
}

type listprograms_resp_header struct {
	InstanceID uint16
	Padding    uint16
	NameLen    uint32
}
