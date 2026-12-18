package server

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"reflect"

	"github.com/danomagnum/gologix/eip"
)

// AttributeProvider serves Get_Attribute_Single and Set_Attribute_Single for
// one CIP object class registered with PathRouter.HandleClass. Values are
// plain Go values; the server encodes and decodes them:
//
//   - fixed-size values (int16, float32, structs of those, ...) are little endian
//   - string is a SHORT_STRING (length byte + characters)
//   - []byte is sent and received as-is
//
// SetAttribute receives the new value decoded as the same Go type that
// GetAttribute currently returns for that attribute. Return a *CIPError
// (optionally wrapped), such as the Err* values below, to answer with that
// general status; other errors answer 0x1F (vendor specific).
type AttributeProvider interface {
	GetAttribute(instance uint32, attr uint16) (any, error)
	SetAttribute(instance uint32, attr uint16, value any) error
}

var (
	ErrInstanceNotFound      = &eip.CIPError{Code: byte(eip.CIPStatus_PathDestinationUnknown)}
	ErrAttributeNotSupported = &eip.CIPError{Code: byte(eip.CIPStatus_AttributeNotSupported)}
	ErrAttributeNotSettable  = &eip.CIPError{Code: byte(eip.CIPStatus_AttributeNotSettable)}
	ErrInvalidAttributeValue = &eip.CIPError{Code: byte(eip.CIPStatus_InvalidAttributeValue)}
)

// attributeErrorStatus maps a provider error to a general status. The
// extended status of a CIPError isn't sent.
func attributeErrorStatus(err error) eip.CIPStatus {
	var cipErr *eip.CIPError
	if errors.As(err, &cipErr) && cipErr.Code != byte(eip.CIPStatus_OK) {
		return eip.CIPStatus(cipErr.Code)
	}
	return eip.CIPStatus_VendorSpecificError
}

type attrPath struct {
	cls  eip.CIPClass
	inst eip.CIPInstance
	attr eip.CIPAttribute
}

// readAttrPath reads the path size byte and a class/instance/attribute path.
// A non-OK status means the path is malformed; a Go error means the request
// itself is truncated.
func readAttrPath(item *eip.CIPItem) (attrPath, eip.CIPStatus, error) {
	var p attrPath
	pathSize, err := item.Byte()
	if err != nil {
		return p, 0, fmt.Errorf("couldn't read path size: %w", err)
	}
	pathBytes := make([]byte, int(pathSize)*2)
	if err := item.DeSerialize(&pathBytes); err != nil {
		return p, 0, fmt.Errorf("couldn't read path: %w", err)
	}
	r := bytes.NewReader(pathBytes)
	p.cls, p.inst, err = parseClassInstancePath(r)
	if err != nil {
		return p, eip.CIPStatus_PathSegmentError, nil
	}
	if err := p.attr.Read(r); err != nil {
		return p, eip.CIPStatus_PathSegmentError, nil
	}
	return p, eip.CIPStatus_OK, nil
}

// classProvider finds the provider for cls: one registered on route, then
// for requests without a route (direct UCMM) the empty path and the default
// local path, then the server's built-in classes.
func (h *serverTCPHandler) classProvider(route []byte, cls eip.CIPClass) (AttributeProvider, bool) {
	routes := [][]byte{route}
	if len(route) == 0 {
		routes = append(routes, defaultLocalPath)
	}
	for _, r := range routes {
		if p, err := h.server.Router.ResolveClass(r, cls); err == nil {
			return p, true
		}
	}
	switch cls {
	case eip.CipObject_Identity:
		return identityObject{h.server}, true
	case 0xC8:
		return tagAttributeBridge{h}, true
	}
	return nil, false
}

func (h *serverTCPHandler) getAttribute(route []byte, p attrPath) ([]byte, eip.CIPStatus) {
	provider, ok := h.classProvider(route, p.cls)
	if !ok {
		h.server.Logger.Debug("get attribute: class not implemented", "class", p.cls, "instance", p.inst, "attr", p.attr)
		return nil, eip.CIPStatus_PathDestinationUnknown
	}
	val, err := provider.GetAttribute(uint32(p.inst), uint16(p.attr))
	if err != nil {
		return nil, attributeErrorStatus(err)
	}
	raw, err := encodeAttributeValue(val)
	if err != nil {
		h.server.Logger.Warn("get attribute: can't encode value", "class", p.cls, "attr", p.attr, "type", fmt.Sprintf("%T", val), "error", err)
		return nil, eip.CIPStatus_VendorSpecificError
	}
	return raw, eip.CIPStatus_OK
}

func (h *serverTCPHandler) setAttribute(route []byte, p attrPath, data []byte) eip.CIPStatus {
	provider, ok := h.classProvider(route, p.cls)
	if !ok {
		return eip.CIPStatus_PathDestinationUnknown
	}
	current, err := provider.GetAttribute(uint32(p.inst), uint16(p.attr))
	if err != nil {
		return attributeErrorStatus(err)
	}
	val, status := decodeAttributeValue(current, data)
	if status != eip.CIPStatus_OK {
		return status
	}
	if err := provider.SetAttribute(uint32(p.inst), uint16(p.attr), val); err != nil {
		return attributeErrorStatus(err)
	}
	return eip.CIPStatus_OK
}

// encodeAttributeValue renders an attribute value as the raw bytes a
// Get_Attribute_Single reply carries.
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

// decodeAttributeValue decodes Set_Attribute_Single data as the Go type of current.
func decodeAttributeValue(current any, data []byte) (any, eip.CIPStatus) {
	switch current.(type) {
	case []byte:
		return append([]byte(nil), data...), eip.CIPStatus_OK
	case string:
		if len(data) < 1 || len(data) < 1+int(data[0]) {
			return nil, eip.CIPStatus_NotEnoughData
		}
		if len(data) > 1+int(data[0]) {
			return nil, eip.CIPStatus_TooMuchData
		}
		return string(data[1:]), eip.CIPStatus_OK
	}
	size := binary.Size(current)
	if size < 0 {
		return nil, eip.CIPStatus_InvalidAttributeValue
	}
	if len(data) < size {
		return nil, eip.CIPStatus_NotEnoughData
	}
	if len(data) > size {
		return nil, eip.CIPStatus_TooMuchData
	}
	v := reflect.New(reflect.TypeOf(current))
	if err := binary.Read(bytes.NewReader(data), binary.LittleEndian, v.Interface()); err != nil {
		return nil, eip.CIPStatus_InvalidAttributeValue
	}
	return v.Elem().Interface(), eip.CIPStatus_OK
}

// identityObject serves the Identity object (class 0x01) instance 1 from Server.Attributes.
type identityObject struct{ srv *Server }

func (o identityObject) GetAttribute(instance uint32, attr uint16) (any, error) {
	if instance != 1 {
		return nil, ErrInstanceNotFound
	}
	val, ok := o.srv.Attributes[eip.CIPAttribute(attr)]
	if !ok {
		return nil, ErrAttributeNotSupported
	}
	return val, nil
}

func (o identityObject) SetAttribute(instance uint32, attr uint16, value any) error {
	return ErrAttributeNotSettable
}

// tagAttributeBridge is the custom class 0xC8 that exposes the default local
// provider's tags as instances (alphabetical, 1-based) with the value at
// attribute 1. FactoryTalk View and similar clients reach tags through CIA
// paths (`CIA:C8:<instance>:1`) this way. The value uses the Read/Write Tag
// layout: [type][pad][data], or the Logix STRING structure.
type tagAttributeBridge struct{ h *serverTCPHandler }

func (b tagAttributeBridge) tag(instance uint32, attr uint16) (TagProvider, string, error) {
	if instance > 0xFFFF {
		return nil, "", ErrInstanceNotFound
	}
	name, ok := b.h.resolveSymbolicTagFromCustomClass(uint16(instance))
	if !ok {
		return nil, "", ErrInstanceNotFound
	}
	if attr != 1 {
		return nil, "", ErrAttributeNotSupported
	}
	provider, err := b.h.server.Router.ResolveTags(defaultLocalPath)
	if err != nil {
		return nil, "", ErrInstanceNotFound
	}
	return provider, name, nil
}

func (b tagAttributeBridge) GetAttribute(instance uint32, attr uint16) (any, error) {
	provider, name, err := b.tag(instance, attr)
	if err != nil {
		return nil, err
	}
	val, err := provider.TagRead(name, 1)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInstanceNotFound, err)
	}
	if s, ok := val.(string); ok {
		return cipStringPacker(s).Bytes(), nil
	}
	typ, _ := eip.GoVarToCIPType(val)
	buf, err := eip.Serialize(typ, byte(0), val)
	if err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (b tagAttributeBridge) SetAttribute(instance uint32, attr uint16, value any) error {
	provider, name, err := b.tag(instance, attr)
	if err != nil {
		return err
	}
	raw, _ := value.([]byte)
	values, err := parseWriteValues(&eip.CIPItem{Data: raw})
	if err != nil || len(values) == 0 {
		return fmt.Errorf("%w: %v", ErrInvalidAttributeValue, err)
	}
	if err := provider.TagWrite(name, values[0]); err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidAttributeValue, err)
	}
	return nil
}
