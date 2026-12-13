package gologix

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"sort"
)

func (h *serverTCPHandler) unconnectedData(item CIPItem) error {
	var service CIPService
	var err error
	err = item.DeSerialize(&service)
	if err != nil {
		return fmt.Errorf("problem unmarshling service %w", err)
	}
	switch service {
	case CIPService_ForwardOpen:
		item.Reset()
		err = h.forwardOpen(item)
		if err != nil {
			return fmt.Errorf("problem handling forward open. %w", err)
		}

	case CIPService_LargeForwardOpen:
		item.Reset()
		err = h.largeForwardOpen(item)
		if err != nil {
			return fmt.Errorf("problem handling large forward open. %w", err)
		}
	case CIPService_ForwardClose:
		item.Reset()
		err = h.forwardClose(item)
		if err != nil {
			return fmt.Errorf("problem handling forward close. %w", err)
		}

	// CIPService_GetAttributeAll arrives as a direct UCMM request (not wrapped
	// in an UnconnectedSend) from clients such as FactoryTalk Linx and
	// pycomm3.LogixDriver, which probe Identity Class 0x01 Instance 1 before
	// they accept further communication with the device.
	case CIPService_GetAttributeAll:
		err = h.unconnectedGetAttributeAll(item)
		if err != nil {
			return fmt.Errorf("problem handling get attributes all. %w", err)
		}

	// Direct UCMM Get_Attribute_Single — FactoryTalk Linx fires this against
	// Identity (and a handful of other classes) right after Get_Attributes_All
	// to validate the peer. Routing it here avoids the silent-drop trap.
	case CIPService_GetAttributeSingle:
		err = h.unconnectedServiceGetAttrSingle(item)
		if err != nil {
			return fmt.Errorf("problem handling get attribute single. %w", err)
		}
	// Direct UCMM Set_Attribute_Single — used by SCADA clients writing back
	// through the custom Class 0xC8 tag-attribute bridge. FactoryTalk View
	// in CIP Object mode emits Service 0x10 when a numeric/string input
	// pushes a new value to a bound CIA expression.
	case CIPService_SetAttributeSingle:
		err = h.unconnectedServiceSetAttrSingle(item)
		if err != nil {
			return fmt.Errorf("problem handling set attribute single. %w", err)
		}

	// Direct UCMM tag browse. There is no route, so the default local
	// provider answers - the same one the 0xC8 bridge uses.
	case CIPService_GetInstanceAttributeList:
		req, err := readSymbolListRequest(&item)
		if err != nil {
			return fmt.Errorf("problem handling get instance attribute list. %w", err)
		}
		payload, status := h.symbolListReply(req, defaultLocalPath)
		return h.sendUnconnectedStatusReply(CIPService_GetInstanceAttributeList, status, payload)

	case 0x52:
		// unconnected send?
		var pathsize byte
		err = item.DeSerialize(&pathsize)
		if err != nil {
			return fmt.Errorf("error getting path size 305. %w", err)
		}
		path := make([]byte, pathsize*2)
		err = item.DeSerialize(&path)
		if err != nil {
			return fmt.Errorf("error getting path. %w", err)
		}
		var timeout uint16
		err = item.DeSerialize(&timeout)
		if err != nil {
			return fmt.Errorf("error getting timeout. %w", err)
		}
		var embedded_size uint16
		err = item.DeSerialize(&embedded_size)
		if err != nil {
			return fmt.Errorf("error getting embedded size. %w", err)
		}
		var emService CIPService
		err = item.DeSerialize(&emService)
		if err != nil {
			return fmt.Errorf("error getting embedded service. %w", err)
		}
		switch emService {
		case CIPService_Write:
			return h.unconnectedServiceWrite(item)
		case CIPService_Read:
			return h.unconnectedServiceRead(item)
		case CIPService_GetAttributeSingle:
			return h.unconnectedServiceGetAttrSingle(item)
		case CIPService_SetAttributeSingle:
			// Reached via FactoryTalk View's CIP Object write path: the
			// request is wrapped in UnconnectedSend (0x52) instead of going
			// straight as a direct UCMM SetAttributeSingle. Without this
			// case the wrapped write fell through to the default branch and
			// FT View saw "Service not supported", which surfaced in its
			// Diagnostics List as "Problem writing value ... to item ...".
			return h.unconnectedServiceSetAttrSingle(item)
		case CIPService_GetAttributeAll:
			return h.unconnectedGetAttributeAll(item)
		case CIPService_GetInstanceAttributeList:
			return h.unconnectedSymbolList(item)
		default:
			// Reply with an explicit ServiceNotSupported CIP error so the
			// originator knows the device is alive but the service isn't
			// implemented. Returning a Go error here used to bubble up to
			// the connection loop and silently drop the reply, which made
			// FactoryTalk Linx (and any other strict client) interpret the
			// device as dead and tear down the shortcut bind. See upstream
			// issue danomagnum/gologix#13.
			h.server.Logger.Warn("unsupported embedded service in UnconnectedSend", "service", emService)
			return h.sendUnconnectedErrorReply(emService, CIPStatus_ServiceNotSupported)
		}

	default:
		// Top-level service code that we don't recognize — same rule as the
		// embedded-service default above: reply with ServiceNotSupported
		// instead of silently dropping. Without this, FactoryTalk Linx
		// retries forever waiting for a response that never comes.
		h.server.Logger.Warn("unsupported unconnected service", "service", service)
		return h.sendUnconnectedErrorReply(service, CIPStatus_ServiceNotSupported)
	}
	return nil
}

// unconnectedGetAttributeAll handles CIP Get_Attributes_All (service 0x01).
// External CIP clients (FactoryTalk Linx shortcut bind, pycomm3
// LogixDriver.open(), RSLogix MSG path browse) probe Identity Object
// (Class 0x01 Instance 1) immediately after RegisterSession and refuse to
// proceed if no response arrives. The caller has already consumed the
// service byte; the remaining wire layout is `pathSize:byte` followed by
// `pathSize*2` bytes of EPATH segments.
func (h *serverTCPHandler) unconnectedGetAttributeAll(item CIPItem) error {
	var pathSize byte
	if err := item.DeSerialize(&pathSize); err != nil {
		return fmt.Errorf("get_attributes_all: read path size: %w", err)
	}
	pathBytes := make([]byte, int(pathSize)*2)
	if err := item.DeSerialize(&pathBytes); err != nil {
		return fmt.Errorf("get_attributes_all: read path: %w", err)
	}

	class, instance, err := parseClassInstancePath(bytes.NewBuffer(pathBytes))
	if err != nil {
		// The path is malformed (or uses segment types we don't decode).
		// Treat it as a path error rather than a silent drop.
		h.server.Logger.Warn("get_attributes_all: malformed path", "bytes", pathBytes)
		return h.sendUnconnectedErrorReply(CIPService_GetAttributeAll, CIPStatus_PathSegmentError)
	}

	switch class {
	case CipObject_Identity:
		if instance != 1 {
			return h.sendUnconnectedErrorReply(CIPService_GetAttributeAll, CIPStatus_PathDestinationUnknown)
		}
		payload, err := buildIdentityGetAttributesAllResponse(h.server.Attributes)
		if err != nil {
			return fmt.Errorf("get_attributes_all: build identity response: %w", err)
		}
		return h.sendUnconnectedRRDataReply(CIPService_GetAttributeAll, payload)

	case 0x64:
		// Class 0x64 = Logix Program Object. pycomm3.LogixDriver.get_plc_name()
		// probes Instance 1 of this class immediately after Identity to learn
		// the controller name. The Logix wire layout starts with a uint32
		// ProgramNumber followed by a SHORT_STRING ProgramName. We expose the
		// product name from the Identity attributes as the program name so
		// the same Server.Attributes map remains the single source of truth.
		if instance != 1 {
			return h.sendUnconnectedErrorReply(CIPService_GetAttributeAll, CIPStatus_PathDestinationUnknown)
		}
		payload, err := buildProgramObjectGetAttributesAllResponse(h.server.Attributes)
		if err != nil {
			return fmt.Errorf("get_attributes_all: build program response: %w", err)
		}
		return h.sendUnconnectedRRDataReply(CIPService_GetAttributeAll, payload)

	default:
		// Class isn't implemented at all — answer formally so the originator
		// keeps the session alive instead of timing out on silence.
		h.server.Logger.Warn("get_attributes_all: class not implemented", "class", class, "instance", instance)
		return h.sendUnconnectedErrorReply(CIPService_GetAttributeAll, CIPStatus_PathDestinationUnknown)
	}
}

// symbolListMaxPayload bounds one Get_Instance_Attribute_List reply so it
// fits inside a standard (504 byte) Forward Open connection along with the
// reply headers. Larger tag sets are paged with CIPStatus_PartialTransfer.
const symbolListMaxPayload = 480

// Symbol Object (Class 0x6B) instance attributes we can render. Sizes and
// meanings per 1756-PM020 "Symbol Object Instance Attributes".
const (
	symbolAttr_Name           uint16 = 1  // UINT length + chars
	symbolAttr_Type           uint16 = 2  // UINT
	symbolAttr_Address        uint16 = 3  // UDINT
	symbolAttr_ObjectAddress  uint16 = 5  // UDINT
	symbolAttr_SoftwareCtrl   uint16 = 6  // UDINT
	symbolAttr_ElementSize    uint16 = 7  // UINT
	symbolAttr_Dimensions     uint16 = 8  // 3 x UDINT
	symbolAttr_ExternalAccess uint16 = 10 // USINT
)

// symbolListRequest is a parsed Get_Instance_Attribute_List request.
type symbolListRequest struct {
	path  []byte
	attrs []uint16
}

// readSymbolListRequest parses a Get_Instance_Attribute_List request starting
// at the path size byte (the service byte has already been consumed).
func readSymbolListRequest(item *CIPItem) (symbolListRequest, error) {
	var req symbolListRequest
	pathSize, err := item.Byte()
	if err != nil {
		return req, fmt.Errorf("symbol list: read path size: %w", err)
	}
	req.path = make([]byte, int(pathSize)*2)
	if err := item.DeSerialize(&req.path); err != nil {
		return req, fmt.Errorf("symbol list: read path: %w", err)
	}
	var count uint16
	if err := item.DeSerialize(&count); err != nil {
		return req, fmt.Errorf("symbol list: read attribute count: %w", err)
	}
	req.attrs = make([]uint16, count)
	if err := item.DeSerialize(&req.attrs); err != nil {
		return req, fmt.Errorf("symbol list: read attribute list: %w", err)
	}
	return req, nil
}

// symbolListReply renders the reply payload for the tags exposed at
// routePath. A status other than OK or PartialTransfer comes with no payload.
func (h *serverTCPHandler) symbolListReply(req symbolListRequest, routePath []byte) ([]byte, CIPStatus) {
	// Only the controller scoped Symbol Object is browsable. Program scoped
	// requests (a symbolic "Program:X" segment ahead of the class) and other
	// classes such as the Program Object (0x64) aren't implemented.
	cls, inst, err := parseClassInstancePath(bytes.NewReader(req.path))
	if err != nil || cls != CipObject_Symbol {
		h.server.Logger.Debug("symbol list: unsupported path", "bytes", req.path)
		return nil, CIPStatus_PathDestinationUnknown
	}

	provider, err := h.server.Router.Resolve(routePath)
	if err != nil {
		return nil, CIPStatus_PathDestinationUnknown
	}
	// A provider that doesn't implement TagLister can still serve point
	// reads/writes but looks empty to a tag browser - same as a Logix
	// controller whose tags are all flagged ExternalAccess=None.
	lister, ok := provider.(TagLister)
	if !ok {
		h.server.Logger.Debug("symbol list: provider does not implement TagLister; returning empty list")
		return nil, CIPStatus_OK
	}
	return buildSymbolObjectInstanceListResponse(lister.TagList(), uint32(inst), req.attrs, symbolListMaxPayload)
}

// buildSymbolObjectInstanceListResponse renders the payload for the
// Symbol Object (Class 0x6B) Get_Instance_Attribute_List service (0x55).
// Logix exposes every tag as one instance of Class 0x6B. Each entry is the
// UDINT instance ID followed by the requested attributes in request order.
// Instance IDs come from the alphabetical position of the tag name so the
// same provider produces the same IDs across restarts - clients cache them.
//
// Entries before startInstance are skipped. If the next entry would push the
// payload past maxLen the reply stops there with CIPStatus_PartialTransfer
// and the client continues from the last instance it received + 1. An
// unknown attribute fails the whole request with
// CIPStatus_AttributeNotSupported since this service has no per-attribute
// status.
func buildSymbolObjectInstanceListResponse(tags []ServerTagInfo, startInstance uint32, attrs []uint16, maxLen int) ([]byte, CIPStatus) {
	for _, a := range attrs {
		switch a {
		case symbolAttr_Name, symbolAttr_Type, symbolAttr_Address, symbolAttr_ObjectAddress,
			symbolAttr_SoftwareCtrl, symbolAttr_ElementSize, symbolAttr_Dimensions, symbolAttr_ExternalAccess:
		default:
			return nil, CIPStatus_AttributeNotSupported
		}
	}

	// Stable ordering keeps instance IDs deterministic across reads.
	sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })

	var buf bytes.Buffer
	var entry bytes.Buffer
	for i, tag := range tags {
		instanceID := uint32(i + 1) // CIP instances are 1-based
		if instanceID < startInstance {
			continue
		}
		entry.Reset()
		writeSymbolEntry(&entry, instanceID, tag, attrs)
		if buf.Len() > 0 && buf.Len()+entry.Len() > maxLen {
			return buf.Bytes(), CIPStatus_PartialTransfer
		}
		buf.Write(entry.Bytes())
	}
	return buf.Bytes(), CIPStatus_OK
}

func writeSymbolEntry(w *bytes.Buffer, instanceID uint32, tag ServerTagInfo, attrs []uint16) {
	dims := tag.Dimensions
	if len(dims) > 3 {
		dims = dims[:3]
	}
	_ = binary.Write(w, binary.LittleEndian, instanceID)
	for _, a := range attrs {
		switch a {
		case symbolAttr_Name:
			name := tag.Name
			if len(name) > 0xFFFF {
				name = name[:0xFFFF]
			}
			_ = binary.Write(w, binary.LittleEndian, uint16(len(name)))
			w.WriteString(name)
		case symbolAttr_Type:
			// bits 13-14 of the symbol type carry the number of array dimensions.
			_ = binary.Write(w, binary.LittleEndian, uint16(tag.Type)|uint16(len(dims))<<13)
		case symbolAttr_Address, symbolAttr_ObjectAddress, symbolAttr_SoftwareCtrl:
			_ = binary.Write(w, binary.LittleEndian, uint32(0))
		case symbolAttr_ElementSize:
			_ = binary.Write(w, binary.LittleEndian, uint16(tag.Type.Size()))
		case symbolAttr_Dimensions:
			var d [3]uint32
			for i, n := range dims {
				d[i] = uint32(n)
			}
			_ = binary.Write(w, binary.LittleEndian, d)
		case symbolAttr_ExternalAccess:
			w.WriteByte(0) // read/write
		}
	}
}

// buildProgramObjectGetAttributesAllResponse renders the payload for
// Get_Attributes_All on Class 0x64 (Logix Program Object) Instance 1. The
// wire layout that pycomm3.get_plc_name() expects is a SHORT_STRING holding
// the controller name; the gologix server doesn't have programs in the
// Logix sense, so we surface the ProductName from the Identity attributes.
func buildProgramObjectGetAttributesAllResponse(attrs map[CIPAttribute]any) ([]byte, error) {
	name, ok := attrs[7].(string)
	if !ok {
		return nil, fmt.Errorf("program object: identity attribute 7 (ProductName) missing or wrong type: %T", attrs[7])
	}
	if len(name) > 255 {
		name = name[:255]
	}
	var buf bytes.Buffer
	buf.WriteByte(byte(len(name)))
	buf.WriteString(name)
	return buf.Bytes(), nil
}

// parseClassInstancePath decodes an EPATH carrying a Class followed by an
// Instance segment
func parseClassInstancePath(p io.Reader) (CIPClass, CIPInstance, error) {
	var cls CIPClass
	err := cls.Read(p)
	if err != nil {
		return 0, 0, fmt.Errorf("read class: %w", err)
	}
	var inst CIPInstance
	err = inst.Read(p)
	if err != nil {
		return 0, 0, fmt.Errorf("read instance: %w", err)
	}
	return cls, inst, nil
}

// buildIdentityGetAttributesAllResponse renders the payload portion of a
// Get_Attributes_All reply on the Identity Object (attributes 1..7 in the
// order the spec mandates). The Attributes map is the same one the existing
// Get_Attribute_Single handler reads from — the field types match the
// historic int16/uint32/string layout NewServer seeds.
//
// Wire layout:
//
//	VendorID    UINT  (2)
//	DeviceType  UINT  (2)
//	ProductCode UINT  (2)
//	Revision    USINT,USINT (2)
//	Status      WORD  (2)
//	Serial      UDINT (4)
//	ProductName SHORT_STRING (1 + N)
func buildIdentityGetAttributesAllResponse(attrs map[CIPAttribute]any) ([]byte, error) {
	vendor, ok := attrs[1].(int16)
	if !ok {
		return nil, fmt.Errorf("attribute 1 (VendorID) missing or wrong type: %T", attrs[1])
	}
	deviceType, ok := attrs[2].(int16)
	if !ok {
		return nil, fmt.Errorf("attribute 2 (DeviceType) missing or wrong type: %T", attrs[2])
	}
	productCode, ok := attrs[3].(int16)
	if !ok {
		return nil, fmt.Errorf("attribute 3 (ProductCode) missing or wrong type: %T", attrs[3])
	}
	revision, ok := attrs[4].(int16)
	if !ok {
		return nil, fmt.Errorf("attribute 4 (Revision) missing or wrong type: %T", attrs[4])
	}
	status, ok := attrs[5].(int16)
	if !ok {
		return nil, fmt.Errorf("attribute 5 (Status) missing or wrong type: %T", attrs[5])
	}
	serial, ok := attrs[6].(uint32)
	if !ok {
		return nil, fmt.Errorf("attribute 6 (SerialNumber) missing or wrong type: %T", attrs[6])
	}
	productName, ok := attrs[7].(string)
	if !ok {
		return nil, fmt.Errorf("attribute 7 (ProductName) missing or wrong type: %T", attrs[7])
	}
	if len(productName) > 255 {
		productName = productName[:255]
	}

	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, vendor); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, deviceType); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, productCode); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, revision); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, status); err != nil {
		return nil, err
	}
	if err := binary.Write(&buf, binary.LittleEndian, serial); err != nil {
		return nil, err
	}
	buf.WriteByte(byte(len(productName)))
	buf.WriteString(productName)
	return buf.Bytes(), nil
}

func (h *serverTCPHandler) unconnectedServiceWrite(item CIPItem) error {
	var reserved byte
	err := item.DeSerialize(&reserved)
	if err != nil {
		return fmt.Errorf("error getting reserved byte. %w", err)
	}
	ref, err := readTagRef(&item)
	if err != nil {
		return fmt.Errorf("couldn't parse path. %w", err)
	}
	results, err := parseWriteValues(&item)
	if err != nil {
		return fmt.Errorf("problem parsing write values for tag %v: %w", ref, err)
	}
	qty := uint16(len(results))
	var path_size uint16
	err = item.DeSerialize(&path_size)
	if err != nil {
		return fmt.Errorf("couldn't get path size 374. %w", err)
	}
	path := make([]byte, 2*path_size)
	err = item.DeSerialize(&path)
	if err != nil {
		return fmt.Errorf("couldn't get path. %w", err)
	}

	provider, err := h.server.Router.Resolve(path)
	if err != nil {
		h.server.Logger.Warn("write: unknown route", "path", path, "error", err)
		return h.sendUnconnectedErrorReply(CIPService_Write, CIPStatus_PathDestinationUnknown)
	}
	p := provider
	tag, ok := ref.resolve(p)
	if !ok {
		return h.sendUnconnectedErrorReply(CIPService_Write, CIPStatus_PathDestinationUnknown)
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

	return h.sendUnconnectedRRDataReply(CIPService_Write)

}

func (h *serverTCPHandler) unconnectedServiceGetAttrSingle(item CIPItem) error {
	payload, status, err := h.getAttrSingleReply(&item)
	if err != nil {
		return err
	}
	if status != CIPStatus_OK {
		return h.sendUnconnectedErrorReply(CIPService_GetAttributeSingle, status)
	}
	return h.sendUnconnectedRRDataReply(CIPService_GetAttributeSingle, payload...)
}

// getAttrSingleReply parses a Get_Attribute_Single request starting at the
// path size byte (the service byte has already been consumed) and returns the
// reply payload. A non-OK status means the caller should send a CIP error
// reply instead; a Go error means the request itself could not be read.
//
// Standard objects reply with the raw attribute bytes only. The Logix
// "type code + pad" prefix belongs to Read Tag replies, not to this service.
func (h *serverTCPHandler) getAttrSingleReply(item *CIPItem) ([]any, CIPStatus, error) {
	pathSize, err := item.Byte()
	if err != nil {
		return nil, 0, fmt.Errorf("couldn't read path size: %w", err)
	}
	pathBytes := make([]byte, int(pathSize)*2)
	if err := item.DeSerialize(&pathBytes); err != nil {
		return nil, 0, fmt.Errorf("couldn't read path: %w", err)
	}
	path := bytes.NewReader(pathBytes)
	cls, inst, err := parseClassInstancePath(path)
	if err != nil {
		h.server.Logger.Debug("getattrsingle: malformed path", "bytes", pathBytes, "error", err)
		return nil, CIPStatus_PathSegmentError, nil
	}
	var attr CIPAttribute
	if err := attr.Read(path); err != nil {
		h.server.Logger.Debug("getattrsingle: missing attribute segment", "bytes", pathBytes, "error", err)
		return nil, CIPStatus_PathSegmentError, nil
	}

	// Custom class 0xC8: per-tag attribute container - see
	// resolveSymbolicTagFromCustomClass. This is the bridge that lets
	// FactoryTalk View (and any other Get_Attribute_Single client) read
	// the gologix server's symbolic tags through plain CIA notation
	// (`CIA:C8:<instance>:1`). Its payload mirrors Set_Attribute_Single's
	// [type][pad][data] layout.
	if cls == 0xC8 {
		tagName, found := h.resolveSymbolicTagFromCustomClass(uint16(inst))
		if !found {
			return nil, CIPStatus_PathDestinationUnknown, nil
		}
		if attr != 1 {
			return nil, CIPStatus_AttributeNotSupported, nil
		}
		provider, err := h.server.Router.Resolve(defaultLocalPath)
		if err != nil {
			return nil, CIPStatus_PathDestinationUnknown, nil
		}
		val, err := provider.TagRead(tagName, 1)
		if err != nil {
			return nil, CIPStatus_ObjectDoesNotExist, nil
		}
		typ, _ := GoVarToCIPType(val)
		if typ == CIPTypeSTRING {
			if s, ok := val.(string); ok {
				return []any{cipStringPacker(s)}, CIPStatus_OK, nil
			}
		}
		return []any{typ, byte(0), val}, CIPStatus_OK, nil
	}

	// Class 0x01 Identity is the only standard class with attribute data
	// in this minimal server. Other classes FactoryTalk Linx probes
	// (0x47 DLR, 0xF4 Port, ...) should produce a formal
	// "PathDestinationUnknown" error so the originator can mark them as
	// not-implemented and proceed.
	if cls != CIPClass(CipObject_Identity) || inst != 1 {
		h.server.Logger.Debug("getattrsingle: class/instance not implemented", "class", cls, "instance", inst, "attr", attr)
		return nil, CIPStatus_PathDestinationUnknown, nil
	}

	val, ok := h.server.Attributes[attr]
	if !ok {
		// Real Logix controllers respond with status 0x14
		// AttributeNotSupported, which FactoryTalk Linx interprets as
		// "device alive but doesn't expose this attribute".
		h.server.Logger.Debug("getattrsingle: identity attribute not supported", "attr", attr)
		return nil, CIPStatus_AttributeNotSupported, nil
	}
	raw, err := encodeAttributeValue(val)
	if err != nil {
		h.server.Logger.Warn("getattrsingle: can't encode attribute", "attr", attr, "error", err)
		return nil, CIPStatus_AttributeNotSupported, nil
	}
	return []any{raw}, CIPStatus_OK, nil
}

// encodeAttributeValue renders a Server.Attributes value as the raw bytes a
// Get_Attribute_Single reply carries. Strings are SHORT_STRINGs (the Identity
// ProductName encoding); everything else is written little endian.
func encodeAttributeValue(val any) ([]byte, error) {
	switch v := val.(type) {
	case string:
		if len(v) > 255 {
			v = v[:255]
		}
		return append([]byte{byte(len(v))}, v...), nil
	case []byte:
		return v, nil
	}
	var buf bytes.Buffer
	if err := binary.Write(&buf, binary.LittleEndian, val); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// unconnectedServiceSetAttrSingle handles CIP Set_Attribute_Single (0x10)
// in the direct UCMM path. The only class we currently surface for write
// is the custom 0xC8 tag-attribute bridge — Identity attributes are
// considered read-only here. SCADA clients writing back to symbolic tags
// via CIA paths land here.
func (h *serverTCPHandler) unconnectedServiceSetAttrSingle(item CIPItem) error {
	pathSize, err := item.Byte()
	if err != nil {
		return fmt.Errorf("couldn't read path size: %w", err)
	}
	if pathSize != 3 {
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_PathSegmentError)
	}
	var cls CIPClass
	if err := cls.Read(&item); err != nil {
		return fmt.Errorf("could not read class: %w", err)
	}
	var inst CIPInstance
	if err := inst.Read(&item); err != nil {
		return fmt.Errorf("could not read instance: %w", err)
	}
	var attr CIPAttribute
	if err := attr.Read(&item); err != nil {
		return fmt.Errorf("could not read attribute ID: %w", err)
	}

	if cls != 0xC8 {
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_PathDestinationUnknown)
	}
	if attr != 1 {
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_AttributeNotSupported)
	}
	tagName, found := h.resolveSymbolicTagFromCustomClass(uint16(inst))
	if !found {
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_PathDestinationUnknown)
	}

	// Parse the incoming value. Layout matches the Get_Attribute_Single
	// response payload: [CIPType:u8][reserved:u8][data ...] for atomic,
	// or the cipStringPacker shape (`0xA0 0x02 <CRC2> <LEN u32> <DATA[82]>
	// <padding[2]>`) for STRING. This is the same wire format the gologix
	// client itself emits for writes, so existing tests cover most of the
	// parsing edge cases via parseWriteValues.
	values, err := parseWriteValues(&item)
	if err != nil {
		return fmt.Errorf("set_attr_single: parse value: %w", err)
	}
	if len(values) == 0 {
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_NotEnoughData)
	}

	provider, err := h.server.Router.Resolve(defaultLocalPath)
	if err != nil {
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_PathDestinationUnknown)
	}
	value := values[0]
	if err := provider.TagWrite(tagName, value); err != nil {
		h.server.Logger.Warn("set_attr_single: tag write failed", "tag", tagName, "err", err)
		return h.sendUnconnectedErrorReply(CIPService_SetAttributeSingle, CIPStatus_InvalidAttributeValue)
	}
	return h.sendUnconnectedRRDataReply(CIPService_SetAttributeSingle)
}

// defaultLocalPath is the routing path that the gologix sample server uses
// to register its in-process tag provider. We use it as the canonical
// lookup key whenever a CIP request for the custom Class 0xC8 arrives,
// since these requests don't carry a backplane path of their own.
var defaultLocalPath = []byte{1, 0}

// resolveSymbolicTagFromCustomClass returns the symbolic tag name that
// maps to a given CIP instance of the custom Class 0xC8. The mapping is
// derived from the active TagProvider's TagList() output in stable
// alphabetical order so the same tag always lands on the same instance
// across restarts — clients need this stability to wire SCADA tags
// against CIA paths.
//
// Returns ok=false if the provider doesn't implement TagLister (no
// browsable tag set), if the instance is out of range, or if the index
// arithmetic underflows.
func (h *serverTCPHandler) resolveSymbolicTagFromCustomClass(instance uint16) (string, bool) {
	provider, err := h.server.Router.Resolve(defaultLocalPath)
	if err != nil {
		return "", false
	}
	return symbolInstanceName(provider, uint32(instance))
}

// symbolInstanceName maps a Symbol Object instance to its tag name using the
// same numbering as buildSymbolObjectInstanceListResponse.
func symbolInstanceName(provider CIPEndpoint, instance uint32) (string, bool) {
	lister, ok := provider.(TagLister)
	if !ok {
		return "", false
	}
	tags := lister.TagList()
	sort.Slice(tags, func(i, j int) bool { return tags[i].Name < tags[j].Name })
	if instance == 0 || uint64(instance) > uint64(len(tags)) {
		return "", false
	}
	return tags[instance-1].Name, true
}

func (h *serverTCPHandler) unconnectedServiceRead(item CIPItem) error {
	var reserved byte
	err := item.DeSerialize(&reserved)
	if err != nil {
		return fmt.Errorf("error getting reserved byte. %w", err)
	}
	ref, err := readTagRef(&item)
	if err != nil {
		return fmt.Errorf("couldn't parse path. %w", err)
	}
	var qty uint16
	err = item.DeSerialize(&qty)
	if err != nil {
		return fmt.Errorf("error getting write qty. %w", err)
	}
	var path_size uint16
	err = item.DeSerialize(&path_size)
	if err != nil {
		return fmt.Errorf("couldn't get path size 374. %w", err)
	}
	path := make([]byte, 2*path_size)
	err = item.DeSerialize(&path)
	if err != nil {
		return fmt.Errorf("couldn't get path. %w", err)
	}
	h.server.Logger.Debug("read", "tag", ref, "path", path, "qty", qty)

	provider, err := h.server.Router.Resolve(path)
	if err != nil {
		h.server.Logger.Warn("read: unknown route", "path", path, "error", err)
		return h.sendUnconnectedErrorReply(CIPService_Read, CIPStatus_PathDestinationUnknown)
	}
	p := provider
	tag, ok := ref.resolve(p)
	if !ok {
		return h.sendUnconnectedErrorReply(CIPService_Read, CIPStatus_PathDestinationUnknown)
	}
	result, err := p.TagRead(tag, int16(qty))
	if err != nil {
		return fmt.Errorf("problem getting data from provider. %w", err)
	}
	h.server.Logger.Debug("Read", "tag", tag, "path", path, "qty", qty, "results", result)
	typ, _ := GoVarToCIPType(result)

	// STRING values need the Logix STRING UDT wire format (type segment
	// `0xA0 0x02 0x0FCE` + LEN + DATA[82] + alignment padding) instead of
	// raw bytes, otherwise external clients (pylogix, FT Linx, MSG read on
	// a real Logix controller) can't decode the reply. Mirror the special
	// branch the connected read path already had, so a single STRING tag
	// and a STRING element of an array both deserialize cleanly.
	if typ == CIPTypeSTRING {
		if s, ok := result.(string); ok {
			return h.sendUnconnectedRRDataReply(CIPService_Read, cipStringPacker(s))
		}
		if ss, ok := result.([]string); ok {
			payloads := make([]any, 0, len(ss))
			for _, s := range ss {
				payloads = append(payloads, cipStringPacker(s))
			}
			return h.sendUnconnectedRRDataReply(CIPService_Read, payloads...)
		}
	}

	return h.sendUnconnectedRRDataReply(CIPService_Read, typ, byte(0), result)

}

// sendUnconnectedErrorReply emits a CIP error response carrying a non-zero
// General Status. Used whenever the dispatcher receives a service / class /
// attribute it doesn't implement: instead of returning a Go error (which
// leaves the wire silent and makes the originator think the device died),
// we respond with the appropriate CIP status code so strict clients like
// FactoryTalk Linx, Studio 5000 path browser, and pycomm3 can mark the
// peer as alive-but-unsupported and continue gracefully.
//
// Reference: ODVA Vol 1 §2-4.5 General Status Codes; upstream issue
// danomagnum/gologix#13 documents the user-visible impact of silent drops.
func (h *serverTCPHandler) sendUnconnectedErrorReply(s CIPService, status CIPStatus) error {
	items := make([]CIPItem, 2)
	items[0] = newItem(cipItem_Null, nil)
	items[1] = newItem(cipItem_UnconnectedData, nil)
	resp := msgUnconnWriteResultHeader{
		Service: s.AsResponse(),
		Status:  status,
	}
	if err := items[1].Serialize(resp); err != nil {
		return fmt.Errorf("serialize error reply header: %w", err)
	}
	itemdata, err := serializeItems(items)
	if err != nil {
		return fmt.Errorf("serialize error reply items: %w", err)
	}
	return h.send(cipCommandSendRRData, itemdata)
}

// unconnectedSymbolList answers a Get_Instance_Attribute_List embedded in an
// Unconnected Send. The route path that follows the embedded request picks
// the tag provider, as it does for embedded reads.
func (h *serverTCPHandler) unconnectedSymbolList(item CIPItem) error {
	req, err := readSymbolListRequest(&item)
	if err != nil {
		return fmt.Errorf("problem handling get instance attribute list. %w", err)
	}
	var routeSize uint16
	if err := item.DeSerialize(&routeSize); err != nil {
		return fmt.Errorf("couldn't get route size: %w", err)
	}
	route := make([]byte, 2*routeSize)
	if err := item.DeSerialize(&route); err != nil {
		return fmt.Errorf("couldn't get route: %w", err)
	}
	payload, status := h.symbolListReply(req, route)
	return h.sendUnconnectedStatusReply(CIPService_GetInstanceAttributeList, status, payload)
}

// sendUnconnectedStatusReply sends an unconnected reply that carries both a
// general status and a payload (e.g. PartialTransfer).
func (h *serverTCPHandler) sendUnconnectedStatusReply(s CIPService, status CIPStatus, payload []byte) error {
	items := make([]CIPItem, 2)
	items[0] = newItem(cipItem_Null, nil)
	items[1] = newItem(cipItem_UnconnectedData, nil)
	resp := msgUnconnWriteResultHeader{
		Service: s.AsResponse(),
		Status:  status,
	}
	if err := items[1].Serialize(resp); err != nil {
		return fmt.Errorf("serialize unconnected reply header: %w", err)
	}
	if err := items[1].Serialize(payload); err != nil {
		return fmt.Errorf("serialize unconnected reply payload: %w", err)
	}
	itemdata, err := serializeItems(items)
	if err != nil {
		return err
	}
	return h.send(cipCommandSendRRData, itemdata)
}

func (h *serverTCPHandler) sendUnconnectedRRDataReply(s CIPService, payload ...any) error {
	items := make([]CIPItem, 2)
	items[0] = newItem(cipItem_Null, nil)
	items[1] = newItem(cipItem_UnconnectedData, nil)
	resp := msgUnconnWriteResultHeader{
		Service: s.AsResponse(),
	}
	err := items[1].Serialize(resp)
	if err != nil {
		return fmt.Errorf("problem serializing unconnected data header. %w", err)
	}
	for i := range payload {
		err = items[1].Serialize(payload[i])
		if err != nil {
			return fmt.Errorf("problem serializing unconnected data payload. %w", err)
		}
	}
	itemdata, err := serializeItems(items)
	if err != nil {
		return err
	}
	return h.send(cipCommandSendRRData, itemdata)
}

func (h *serverTCPHandler) sendUnconnectedUnitDataReply(s CIPService) error {
	items := make([]CIPItem, 2)
	items[0] = newItem(cipItem_Null, nil)
	items[1] = newItem(cipItem_UnconnectedData, nil)
	resp := msgWriteResultHeader{
		SequenceCount: h.UnitDataSequencer,
		Service:       s.AsResponse(),
	}
	err := items[1].Serialize(resp)
	if err != nil {
		return fmt.Errorf("problem serializing unconnected data header. %w", err)
	}
	itemdata, err := serializeItems(items)
	if err != nil {
		return err
	}
	return h.send(cipCommandSendUnitData, itemdata)
}
