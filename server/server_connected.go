package server

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/danomagnum/gologix/eip"
)

func (h *serverTCPHandler) cipConnectedWrite(items []eip.CIPItem) error {
	var l byte // length in words
	item := items[1]
	err := item.DeSerialize(&l)
	if err != nil {
		return fmt.Errorf("problem deserializing item length %w", err)
	}

	ref, err := eip.ReadTagRef(&item)
	if err != nil {
		return fmt.Errorf("problem deserializing tag bytes %w", err)
	}

	results, err := parseWriteValues(&item)
	if err != nil {
		return fmt.Errorf("problem parsing write values for tag %v: %w", ref, err)
	}
	qty := uint16(len(results))
	h.server.Logger.Debug("write", "tag", ref, "value", results)

	if items[0].Header.ID != eip.CIPItem_ConnectionAddress {
		return fmt.Errorf("expected a connection address item in item 0. got %v", items[0].Header.ID)
	}
	items[0].Reset()
	var connID uint32
	err = items[0].DeSerialize(&connID)
	if err != nil {
		return fmt.Errorf("problem deserializing connection ID (%+v) %w", items[0], err)
	}

	conn, err := h.server.ConnMgr.GetByOT(connID)
	if err != nil {
		return fmt.Errorf("no server handler for %v. %w", connID, err)
	}

	p, err := h.server.Router.ResolveTags(conn.Path)
	if err != nil {
		return fmt.Errorf("problem finding tag provider for %v(%v). %w", connID, conn.Path, err)
	}
	tag, ok := resolveTagRef(ref, p)
	if !ok {
		return h.sendUnitDataErrorReply(eip.CIPService_Write, eip.CIPStatus_PathDestinationUnknown)
	}
	if qty > 1 {
		err = p.TagWrite(tag, results)
		if err != nil {
			return fmt.Errorf("problem writing tag %v. %w", tag, err)
		}
	} else {
		err = p.TagWrite(tag, results[0])
		if err != nil {
			return fmt.Errorf("problem writing tag %v. %w", tag, err)
		}
	}

	// path is part of the forward open we've previously received.

	return h.sendUnitDataReply(eip.CIPService_Write)
}

func (h *serverTCPHandler) connectedMulti(items []eip.CIPItem) error {
	items[0].Reset()
	var connID uint32
	err := items[0].DeSerialize(&connID)
	if err != nil {
		return fmt.Errorf("couldn't get connection ID from item 0: %w", err)
	}
	connection, err := h.server.ConnMgr.GetByOT(connID)
	if err != nil {
		return fmt.Errorf("couldn't get connection with ID %v: %w", connID, err)
	}

	path := connection.Path

	provider, err := h.server.Router.ResolveTags(path)
	if err != nil {
		return fmt.Errorf("problem finding tag provider for %v. %w", path, err)
	}
	p := provider

	items[1].Reset()
	item := items[1]

	var seq uint16
	err = item.DeSerialize(&seq)
	if err != nil {
		return fmt.Errorf("error getting sequence ID: %w", err)
	}
	var service eip.CIPService
	err = item.DeSerialize(&service)
	if err != nil {
		return fmt.Errorf("error getting service: %w", err)
	}
	var pathlen byte
	err = item.DeSerialize(&pathlen)
	if err != nil {
		return fmt.Errorf("error getting path len: %w", err)
	}

	// need to handle this differently!
	pb := make([]byte, pathlen*2)
	err = item.DeSerialize(&pb)
	if err != nil {
		return fmt.Errorf("problem dumping path bytes from multi-svc header")
	}
	qty, err := item.Uint16()
	if err != nil {
		return fmt.Errorf("problem getting multisvc item count: %w", err)
	}
	offsets := make([]int16, qty)
	results := make([][]byte, qty)
	for i := range offsets {
		offsets[i], err = item.Int16()
		if err != nil {
			return fmt.Errorf("problem getting multisvc offset for item %d: %w", i, err)
		}
	}

	for i := range results {
		item.Pos = int(offsets[i]) + 8 // seek to the start of the multi-service payload data.
		var svc eip.CIPService
		err = item.DeSerialize(&svc)
		if err != nil {
			return fmt.Errorf("problem getting multiread service for item %d: %w", i, err)
		}

		svcReqSize, err := item.Byte()
		if err != nil {
			return fmt.Errorf("problem getting service req payload size for item %d: %w", i, err)
		}
		_ = svcReqSize // don't need this yet.  It is in 16 bit words.

		errReply := func(status eip.CIPStatus) []byte {
			return []byte{byte(svc.AsResponse()), 0x00, byte(status), 0x00}
		}

		switch svc {
		case eip.CIPService_FragRead,
			eip.CIPService_Read:
			ref, err := eip.ReadTagRef(&item)
			if err != nil {
				return fmt.Errorf("problem getting multiread tagname for item %d: %w", i, err)
			}
			qty, err := item.Uint16()
			if err != nil {
				return fmt.Errorf("error getting write qty: %w", err)
			}
			tagname, ok := resolveTagRef(ref, p)
			if !ok {
				results[i] = errReply(eip.CIPStatus_PathDestinationUnknown)
				continue
			}

			result, err := p.TagRead(tagname, int16(qty))
			if err != nil {
				return fmt.Errorf("problem getting data for %s from provider. %w", tagname, err)
			}

			// build this portion of the response msg

			typ, _ := eip.GoVarToCIPType(result)
			rhdr := eip.MsgMultiReadResult{Service: svc.AsResponse(), Status: 0, Type: typ}
			b, err := eip.Serialize(rhdr)
			if err != nil {
				return fmt.Errorf("problem serializing header for %s: %w", tagname, err)
			}
			if typ == eip.CIPTypeSTRING {
				res_str, ok := result.(string)
				if !ok {
					return errors.New("expected a string but didn't get one")
				}
				b_dat, err := eip.Serialize(cipStringPacker(res_str))
				if err != nil {
					return fmt.Errorf("problem serializing data for %s: %w", tagname, err)
				}
				b.Truncate(4)
				_, err = b_dat.WriteTo(b)
				if err != nil {
					return fmt.Errorf("problem combining header and data for %s: %w", tagname, err)
				}
			} else {
				b_dat, err := eip.Serialize(result)
				if err != nil {
					return fmt.Errorf("problem serializing data for %s: %w", tagname, err)
				}
				_, err = b_dat.WriteTo(b)
				if err != nil {
					return fmt.Errorf("problem combining header and data for %s: %w", tagname, err)
				}
			}

			results[i] = b.Bytes()
		case eip.CIPService_Write,
			eip.CIPService_FragWrite:

			ref, err := eip.ReadTagRef(&item)
			if err != nil {
				return fmt.Errorf("problem deserializing tag bytes %w", err)
			}

			var typ eip.CIPType
			err = item.DeSerialize(&typ)
			if err != nil {
				return fmt.Errorf("problem deserializing cip type %w", err)
			}
			var reserved byte
			err = item.DeSerialize(&reserved)
			if err != nil {
				return fmt.Errorf("problem deserializing reserved byte %w", err)
			}
			var qty uint16
			err = item.DeSerialize(&qty)
			if err != nil {
				return fmt.Errorf("problem deserializing element count %w", err)
			}

			writeTags := make([]any, qty)
			for i := 0; i < int(qty); i++ {
				writeTags[i], err = typ.ReadValue(&item)
				if err != nil {
					return fmt.Errorf("problem getting write element %d: %w", i, err)
				}
			}
			h.server.Logger.Debug("Write", "tag", ref, "value", writeTags)
			tag, ok := resolveTagRef(ref, p)
			if !ok {
				results[i] = errReply(eip.CIPStatus_PathDestinationUnknown)
				continue
			}

			if qty > 1 {
				err = p.TagWrite(tag, writeTags)
				if err != nil {
					return fmt.Errorf("problem writing tag %v. %w", tag, err)
				}
			} else {
				err = p.TagWrite(tag, writeTags[0])
				if err != nil {
					return fmt.Errorf("problem writing tag %v. %w", tag, err)
				}
			}

			results[i] = []byte{byte(svc.AsResponse()), 0x00, 0x00, 0x00}

		case eip.CIPService_GetInstanceAttributeList:
			item.Pos-- // these parsers read the path size byte themselves
			req, err := readSymbolListRequest(&item)
			if err != nil {
				return fmt.Errorf("problem reading symbol list request for item %d: %w", i, err)
			}
			payload, status := h.symbolListReply(req, path)
			results[i] = append(errReply(status), payload...)

		case eip.CIPService_GetAttributeSingle:
			item.Pos--
			payload, status, err := h.getAttrSingleReply(&item, path)
			if err != nil {
				return fmt.Errorf("problem reading get attribute single for item %d: %w", i, err)
			}
			results[i] = append(errReply(status), payload...)

		case eip.CIPService_SetAttributeSingle:
			item.Pos--
			ap, status, err := readAttrPath(&item)
			if err != nil {
				return fmt.Errorf("problem reading set attribute single for item %d: %w", i, err)
			}
			// the value runs to the start of the next embedded request
			end := len(item.Data)
			if i+1 < len(offsets) {
				end = int(offsets[i+1]) + 8
			}
			if status == eip.CIPStatus_OK {
				if end < item.Pos || end > len(item.Data) {
					status = eip.CIPStatus_NotEnoughData
				} else {
					status = h.setAttribute(path, ap, item.Data[item.Pos:end])
				}
			}
			results[i] = errReply(status)

		default:
			h.server.Logger.Warn("multi service: unsupported embedded service", "service", svc)
			results[i] = errReply(eip.CIPStatus_ServiceNotSupported)
		}

	}

	response := make([]any, qty+2)
	response[0] = qty

	pos := (int(qty) + 1) * 2
	jump_table := make([]uint16, qty)
	for i := range jump_table {
		jump_table[i] = uint16(pos)
		pos += len(results[i])
	}
	response[1] = jump_table
	for i := range results {
		response[2+i] = results[i]
	}

	return h.sendConnectedReply(eip.CIPService_MultipleService, seq, connection.TO, response...)
}

// connectedRead handles both CIPService_Read (0x4C) and CIPService_FragRead
// (0x52). Callers MUST pass the request service so reply and error frames
// echo the matching response code (0xCC for Read, 0xD2 for FragRead) — some
// CIP clients (pylogix on older firmware paths) tolerate a mismatched code,
// but Logix MSG instructions and stricter SCADA stacks reject it.
func (h *serverTCPHandler) connectedRead(reqSvc eip.CIPService, items []eip.CIPItem) error {
	items[0].Reset()
	var connID uint32
	err := items[0].DeSerialize(&connID)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, 0, 0, eip.CIPStatus_InvalidParameter, 0)
		return fmt.Errorf("couldn't get connection ID from item 0: %w / %v", err, err2)
	}
	connection, err := h.server.ConnMgr.GetByOT(connID)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, 0, 0, eip.CIPStatus_ConnectionLost, 0)
		return fmt.Errorf("couldn't get connection with ID %v: %w /%v", connID, err, err2)
	}

	items[1].Reset()
	item := items[1]

	var seq uint16
	err = item.DeSerialize(&seq)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_InvalidParameter, 0)
		return fmt.Errorf("error getting sequence ID: %w / %v", err, err2)
	}
	var pathlen uint16
	err = item.DeSerialize(&pathlen)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_InvalidParameter, 0)
		return fmt.Errorf("error getting path len: %w / %v", err, err2)
	}
	ref, err := eip.ReadTagRef(&item)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_InvalidParameter, 0)
		return fmt.Errorf("couldn't parse path: %w / %v", err, err2)
	}
	var qty uint16
	err = item.DeSerialize(&qty)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_InvalidParameter, 0)
		return fmt.Errorf("error getting write qty: %w / %v", err, err2)
	}

	path := connection.Path

	provider, err := h.server.Router.ResolveTags(path)
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_PathDestinationUnknown, 0)
		return fmt.Errorf("problem finding tag provider for %v. %w: %v", path, err, err2)
	}
	p := provider
	tag, ok := resolveTagRef(ref, p)
	if !ok {
		return h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_PathDestinationUnknown, 0)
	}
	result, err := p.TagRead(tag, int16(qty))
	if err != nil {
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_InvalidMemberID, 0)
		return fmt.Errorf("problem getting data from provider. %w / %v", err, err2)
	}
	typ, _ := eip.GoVarToCIPType(result)

	if typ == eip.CIPTypeSTRING {
		// Single STRING — the common case for atomic tag reads.
		if res_str, ok := result.(string); ok {
			return h.sendConnectedReply(reqSvc, seq, connection.TO, cipStringPacker(res_str))
		}
		// STRING array — emit one cipStringPacker block per element, back
		// to back. The L24ER MSG and pylogix both unpack the wire as N×90
		// contiguous STRING slots when the request asks for multiple
		// elements of a STRING tag. Without this branch, full-array reads
		// of `strarr` failed with "Invalid Attribute" because the generic
		// fallback below tried binary.Write on a Go `[]string`, which is
		// not fixed-size and explodes inside the serializer.
		if res_strs, ok := result.([]string); ok {
			payloads := make([]any, 0, len(res_strs))
			for _, s := range res_strs {
				payloads = append(payloads, cipStringPacker(s))
			}
			return h.sendConnectedReply(reqSvc, seq, connection.TO, payloads...)
		}
		err2 := h.sendConnectedError(reqSvc, seq, connection.TO, eip.CIPStatus_InvalidAttributeValue, 0)
		return fmt.Errorf("was expecting a string but didn't get one: %w", err2)
	} else {
		return h.sendConnectedReply(reqSvc, seq, connection.TO, typ, byte(0), result)
	}
}

// cipStringTagDataLen is the in-memory size of a Logix STRING as the
// controller reports it via the data type template — equal to the value
// of structure_size in the controller's data-type registry.
const cipStringTagDataLen = 4 + eip.CIPStringDataLen + eip.CIPStringStructPad

// cipStringSlotLen is the full per-element wire footprint of a STRING:
// 4-byte type segment (0xA0 0x02 + StructTypeCRC LE) + 88-byte Tag Data
// = 92 bytes.
const cipStringSlotLen = 4 + cipStringTagDataLen

type cipStringPacker string

func (c cipStringPacker) Len() int {
	return cipStringSlotLen
}
func (c cipStringPacker) Bytes() []byte {
	b := make([]byte, cipStringSlotLen)
	b[0] = 0xA0
	b[1] = 0x02
	binary.LittleEndian.PutUint16(b[2:], eip.CIPStringStructCRC)
	// LEN reflects the real string length, clamped to the 82-byte payload
	// so the header never claims more bytes than the slot can carry.
	l := len(c)
	if l > eip.CIPStringDataLen {
		l = eip.CIPStringDataLen
	}
	binary.LittleEndian.PutUint32(b[4:], uint32(l))
	// Copy at most CIPStringDataLen bytes into the DATA region. The 2
	// alignment-padding bytes that follow DATA stay zero (their fixed
	// position is enforced by TestCipStringPackerShape).
	copy(b[8:8+eip.CIPStringDataLen], c)
	return b
}

// parseWriteValues decodes the payload portion of a CIP write request after
// the path has been consumed. The wire is laid out as:
//
//	[typ: byte] [type_info_length_bytes: byte]
//	[type_info: type_info_length_bytes bytes]      -- only for struct types
//	[qty: uint16]
//	for each element:
//	    atomic: typ.ReadValue
//	    STRING struct (CRC 0x0FCE): [LEN: uint32] [DATA: 82 bytes]
//
// For atomic writes type_info_length_bytes is 0 — the field doubles as the
// high byte of the uint16 DataType the gologix client serializes — so the
// parser falls back to the historic ReadValue loop. For structured writes
// (typ == CIPTypeStruct) the segment carries 2 bytes of StructTypeCRC; only
// the Logix STRING UDT (0x0FCE) is supported here. Other UDTs return an
// error rather than the previous silent success or ReadValue panic.
//
// Both cipConnectedWrite and unconnectedServiceWrite go through this helper
// so the wire format stays in one place.
func parseWriteValues(item *eip.CIPItem) ([]any, error) {
	var typ eip.CIPType
	if err := item.DeSerialize(&typ); err != nil {
		return nil, fmt.Errorf("error reading write type: %w", err)
	}
	var typeInfoLen byte
	if err := item.DeSerialize(&typeInfoLen); err != nil {
		return nil, fmt.Errorf("error reading type-info length: %w", err)
	}

	// Read whatever type info bytes the segment declares before qty.
	var structCRC uint16
	if typeInfoLen > 0 {
		typeInfo := make([]byte, int(typeInfoLen))
		if err := item.DeSerialize(&typeInfo); err != nil {
			return nil, fmt.Errorf("error reading %d bytes of type info: %w", len(typeInfo), err)
		}
		if typ == eip.CIPTypeStruct && len(typeInfo) >= 2 {
			structCRC = binary.LittleEndian.Uint16(typeInfo[0:2])
		}
	}

	var qty uint16
	if err := item.DeSerialize(&qty); err != nil {
		return nil, fmt.Errorf("error reading element count: %w", err)
	}

	results := make([]any, qty)
	if typ == eip.CIPTypeStruct {
		if structCRC != eip.CIPStringStructCRC {
			return nil, fmt.Errorf("server only supports STRING struct writes (CRC 0x%04X); got CRC 0x%04X", eip.CIPStringStructCRC, structCRC)
		}
		for i := 0; i < int(qty); i++ {
			var slen uint32
			if err := item.DeSerialize(&slen); err != nil {
				return nil, fmt.Errorf("error reading STRING LEN for element %d: %w", i, err)
			}
			data := make([]byte, eip.CIPStringDataLen)
			if err := item.DeSerialize(&data); err != nil {
				return nil, fmt.Errorf("error reading STRING DATA for element %d: %w", i, err)
			}
			if slen > eip.CIPStringDataLen {
				slen = eip.CIPStringDataLen
			}
			results[i] = string(data[:slen])
		}
		return results, nil
	}

	for i := 0; i < int(qty); i++ {
		val, err := typ.ReadValue(item)
		if err != nil {
			return nil, fmt.Errorf("error reading element %d: %w", i, err)
		}
		results[i] = val
	}
	return results, nil
}

func (h *serverTCPHandler) sendConnectedReply(s eip.CIPService, seq uint16, connID uint32, payload ...any) error {
	items := make([]eip.CIPItem, 2)
	items[0] = eip.NewItem(eip.CIPItem_ConnectionAddress, connID)
	items[1] = eip.NewItem(eip.CIPItem_ConnectedData, seq)
	resp := eip.MsgUnconnWriteResultHeader{
		Service: s.AsResponse(),
	}
	err := items[1].Serialize(resp)
	if err != nil {
		return fmt.Errorf("couldn't serialize error response: %w", err)
	}
	for i := range payload {
		err = items[1].Serialize(payload[i])
		if err != nil {
			return fmt.Errorf("problem serializing unconnected data payload. %w", err)
		}
	}
	itemdata, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("could not serialize items: %w", err)
	}
	return h.send(eip.CIPCommandSendUnitData, itemdata)
}

func (h *serverTCPHandler) sendConnectedError(s eip.CIPService, seq uint16, connID uint32, status eip.CIPStatus, statusExtended byte) error {
	items := make([]eip.CIPItem, 2)
	items[0] = eip.NewItem(eip.CIPItem_ConnectionAddress, connID)
	items[1] = eip.NewItem(eip.CIPItem_ConnectedData, seq)
	resp := eip.MsgUnconnWriteResultHeader{
		Service:        s.AsResponse(),
		Status:         status,
		StatusExtended: statusExtended,
	}
	err := items[1].Serialize(resp)
	if err != nil {
		return fmt.Errorf("couldn't serialize error response: %w", err)
	}
	itemdata, err := eip.SerializeItems(items)
	if err != nil {
		return fmt.Errorf("could not serialize items: %w", err)
	}
	return h.send(eip.CIPCommandSendUnitData, itemdata)
}

func (h *serverTCPHandler) connectedGetAttr(items []eip.CIPItem) error {
	connection, err := h.connectionFor(items)
	if err != nil {
		return err
	}
	items[1].Reset()
	return h.getAttrSingle(connection, items[1])
}

func (h *serverTCPHandler) connectionFor(items []eip.CIPItem) (*serverConnection, error) {
	items[0].Reset()
	var connID uint32
	if err := items[0].DeSerialize(&connID); err != nil {
		return nil, fmt.Errorf("couldn't get connection ID from item 0: %w", err)
	}
	connection, err := h.server.ConnMgr.GetByOT(connID)
	if err != nil {
		return nil, fmt.Errorf("couldn't get connection with ID %v: %w", connID, err)
	}
	return connection, nil
}

func (h *serverTCPHandler) connectedSetAttr(items []eip.CIPItem) error {
	connection, err := h.connectionFor(items)
	if err != nil {
		return err
	}
	items[1].Reset()
	item := items[1]
	var seq uint16
	if err := item.DeSerialize(&seq); err != nil {
		return fmt.Errorf("error getting sequence ID: %w", err)
	}
	if _, err := item.Byte(); err != nil {
		return fmt.Errorf("couldn't read service: %w", err)
	}
	p, status, err := readAttrPath(&item)
	if err != nil {
		return err
	}
	if status == eip.CIPStatus_OK {
		status = h.setAttribute(connection.Path, p, item.Data[item.Pos:])
	}
	if status != eip.CIPStatus_OK {
		return h.sendConnectedError(eip.CIPService_SetAttributeSingle, seq, connection.TO, status, 0)
	}
	return h.sendConnectedReply(eip.CIPService_SetAttributeSingle, seq, connection.TO)
}

func (h *serverTCPHandler) getAttrSingle(connection *serverConnection, item eip.CIPItem) error {
	var seq uint16
	err := item.DeSerialize(&seq)
	if err != nil {
		return fmt.Errorf("error getting sequence ID: %w", err)
	}

	_, err = item.Byte()
	if err != nil {
		return fmt.Errorf("couldn't read cmd type: %w", err)
	}

	payload, status, err := h.getAttrSingleReply(&item, connection.Path)
	if err != nil {
		return err
	}
	if status != eip.CIPStatus_OK {
		return h.sendConnectedError(eip.CIPService_GetAttributeSingle, seq, connection.TO, status, 0)
	}
	return h.sendConnectedReply(eip.CIPService_GetAttributeSingle, seq, connection.TO, payload)
}
