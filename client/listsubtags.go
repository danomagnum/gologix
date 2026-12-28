package client

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/danomagnum/gologix/eip"
)

// the gist here is that we want to do a fragmented read (since there will undoubtedly be more than one packet's worth)
// of the instance attribute list of the symbol objects.
//
// see 1756-PM020H-EN-P March 2022 page 39
// also see https://forums.mrclient.com/index.php?/topic/40626-reading-and-writing-io-tags-in-plc/
func (client *Client) ListSubTags(Program *KnownProgram, start_instance uint32) ([]KnownTag, error) {
	return client.ListSubTagsWithContext(context.Background(), Program, start_instance)
}

// ListSubTagsWithContext is ListSubTags with a caller-supplied context.
func (client *Client) ListSubTagsWithContext(ctx context.Context, Program *KnownProgram, start_instance uint32) ([]KnownTag, error) {

	new_kts := make([]KnownTag, 0, 100)
	client.Logger.Debug("readall", "start id", start_instance)

	// have to start at 1.
	if start_instance == 0 {
		start_instance = 1
	}

	reqitems := make([]eip.CIPItem, 2)
	//reqitems[0] = cipItem{Header: CIPItemHeader{ID: CIPItem_Null}}
	reqitems[0] = eip.NewItem(eip.CIPItem_ConnectionAddress, &client.OTNetworkConnectionID)

	p, err := eip.Serialize(
		Program.Bytes(),
		eip.CipObject_Symbol, eip.CIPInstance(start_instance),
	)
	if err != nil {
		return new_kts, fmt.Errorf("couldn't build path. %w", err)
	}

	readmsg := eip.MsgCIPConnectedServiceReq{
		SequenceCount: uint16(sequencer()),
		Service:       eip.CIPService_GetInstanceAttributeList,
		PathLength:    byte(p.Len() / 2),
	}

	reqitems[1] = eip.NewItem(eip.CIPItem_ConnectedData, readmsg)
	err = reqitems[1].Serialize(p.Bytes())
	if err != nil {
		return new_kts, fmt.Errorf("problem serializing path: %w", err)
	}
	number_of_attr_to_receive := 3
	attr1_symbol_name := 1
	attr2_symbol_type := 2
	attr8_arraydims := 8
	err = reqitems[1].Serialize([4]uint16{uint16(number_of_attr_to_receive), uint16(attr1_symbol_name), uint16(attr2_symbol_type), uint16(attr8_arraydims)})
	if err != nil {
		return new_kts, fmt.Errorf("problem serializing item attribute list: %w", err)
	}

	itemdata, err := eip.SerializeItems(reqitems)
	if err != nil {
		return nil, fmt.Errorf("problem serializing items: %w", err)
	}
	hdr, data, err := client.send_recv_data(ctx, eip.CIPCommandSendUnitData, itemdata)
	if err != nil {
		return new_kts, err
	}
	if err := hdr.StatusError(); err != nil {
		return new_kts, err
	}

	// first six bytes are zero.
	padding := make([]byte, 6)
	_, err = data.Read(padding)
	if err != nil {
		return nil, fmt.Errorf("problem reading padding. %w", err)
	}

	resp_items, err := eip.ReadItems(data)
	if err != nil {
		return new_kts, fmt.Errorf("couldn't parse items. %w", err)
	}

	// get ready to read tag info from item 1 data
	data2 := bytes.NewBuffer(resp_items[1].Data)
	//data2.Next(4)
	data_hdr := msgListInstanceHeader{}
	err = binary.Read(data2, binary.LittleEndian, &data_hdr)
	if err != nil {
		return nil, fmt.Errorf("problem reading tag header. %w", err)
	}

	tag_hdr := new(msgtagResultDataHeader)
	tag_ftr := new(TagInfo)
	for data2.Len() > 0 {

		err = binary.Read(data2, binary.LittleEndian, tag_hdr)
		if err != nil {
			return nil, fmt.Errorf("problem reading tag header. %w", err)
		}
		newtag_bytes := make([]byte, tag_hdr.NameLength)
		err = binary.Read(data2, binary.LittleEndian, &newtag_bytes)
		if err != nil {
			return nil, fmt.Errorf("problem reading tag header. %w", err)
		}
		newtag_name := fmt.Sprintf("program:%s.%s", Program.Name, string(newtag_bytes))

		// the end of the tagname has to be aligned on a 16 bit word
		//tagname_alignment := tag_hdr.NameLength % 2
		//if tagname_alignment != 0 {
		//data2.Next(int(tagname_alignment))
		//}
		err = binary.Read(data2, binary.LittleEndian, tag_ftr)
		if err != nil {
			return nil, fmt.Errorf("problem reading tag footer. %w", err)
		}

		kt := KnownTag{
			Name:     newtag_name,
			Info:     *tag_ftr,
			Instance: eip.CIPInstance(tag_hdr.InstanceID),
			Parent:   Program,
		}
		if tag_ftr.Dimension3 != 0 {
			kt.Array_Order = make([]int, 3)
			kt.Array_Order[2] = int(tag_ftr.Dimension3)
			kt.Array_Order[1] = int(tag_ftr.Dimension2)
			kt.Array_Order[0] = int(tag_ftr.Dimension1)
		} else if tag_ftr.Dimension2 != 0 {
			kt.Array_Order = make([]int, 2)
			kt.Array_Order[1] = int(tag_ftr.Dimension2)
			kt.Array_Order[0] = int(tag_ftr.Dimension1)
		} else if tag_ftr.Dimension1 != 0 {
			kt.Array_Order = make([]int, 1)
			kt.Array_Order[0] = int(tag_ftr.Dimension1)
		} else {
			kt.Array_Order = make([]int, 0)
		}
		if !isValidTag(string(newtag_bytes), *tag_ftr) {
			continue
		}
		if id := tag_ftr.Template_ID(); id != 0 {
			u, err := client.ListMembersWithContext(ctx, uint32(id))
			if err != nil {
				client.Logger.Error("problem reading member list", "tag", newtag_name, "template ID", id, "error", err)
			} else {
				kt.UDT = &u
				client.KnownTypes[u.Name] = u
			}
		}
		client.KnownTags[strings.ToLower(newtag_name)] = kt
		new_kts = append(new_kts, kt)

		start_instance = tag_hdr.InstanceID

	}

	if data_hdr.Status == uint16(eip.CIPStatus_PartialTransfer) {
		_, err = client.ListSubTagsWithContext(ctx, Program, start_instance)
		if err != nil {
			return new_kts, fmt.Errorf("problem listing subtags. %w", err)
		}
	}

	return new_kts, nil
}
