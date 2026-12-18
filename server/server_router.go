package server

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"

	"github.com/danomagnum/gologix/eip"
)

// The Server uses PathRouter to resolve paths to providers.
// Its use is similar to a mux in an HTTP server where you add endpoints with
// the Handle methods.  Instead of an http path you use a CIP route byte slice and
// instead of a handler function you use a TagProvider (class 3 tag reads/writes)
// and/or an IOHandler (class 1 IO). A path can have one of each, and they may
// be different objects. Other CIP object classes are served by
// AttributeProviders registered per path and class with HandleClass.
type PathRouter struct {
	Tags    map[string]TagProvider
	IO      map[string]IOHandler
	Classes map[string]map[eip.CIPClass]AttributeProvider
}

func NewRouter() *PathRouter {
	return &PathRouter{
		Tags:    make(map[string]TagProvider),
		IO:      make(map[string]IOHandler),
		Classes: make(map[string]map[eip.CIPClass]AttributeProvider),
	}
}

// Handle registers p for every role it implements: as the TagProvider and/or
// the IOHandler for path. It panics if p implements neither.
func (router *PathRouter) Handle(path []byte, p any) {
	tp, isTags := p.(TagProvider)
	io, isIO := p.(IOHandler)
	if !isTags && !isIO {
		panic(fmt.Sprintf("gologix: %T implements neither TagProvider nor IOHandler", p))
	}
	if isTags {
		router.HandleTags(path, tp)
	}
	if isIO {
		router.HandleIO(path, io)
	}
}

// HandleTags registers the provider for class 3 tag reads and writes on path.
func (router *PathRouter) HandleTags(path []byte, p TagProvider) {
	if router.Tags == nil {
		router.Tags = make(map[string]TagProvider)
	}
	router.Tags[string(path)] = p
}

// HandleIO registers the handler for class 1 IO connections on path.
func (router *PathRouter) HandleIO(path []byte, p IOHandler) {
	if router.IO == nil {
		router.IO = make(map[string]IOHandler)
	}
	router.IO[string(path)] = p
}

// ResolveTags finds the tag provider for a CIP path.
func (router *PathRouter) ResolveTags(path []byte) (TagProvider, error) {
	tp, ok := router.Tags[string(path)]
	if !ok {
		return nil, fmt.Errorf("no tag provider for path %v", path)
	}
	return tp, nil
}

// ResolveIO finds the IO handler for a CIP path.
func (router *PathRouter) ResolveIO(path []byte) (IOHandler, error) {
	h, ok := router.IO[string(path)]
	if !ok {
		return nil, fmt.Errorf("no IO handler for path %v", path)
	}
	return h, nil
}

// HandleClass registers the provider for Get/Set_Attribute_Single requests to
// class on path. Requests that arrive without a route (direct to this device)
// are looked up on the empty path first, then on "1,0". Registering
// CipObject_Identity or class 0xC8 replaces the server's built-in handling.
func (router *PathRouter) HandleClass(path []byte, class eip.CIPClass, p AttributeProvider) {
	if router.Classes == nil {
		router.Classes = make(map[string]map[eip.CIPClass]AttributeProvider)
	}
	classes, ok := router.Classes[string(path)]
	if !ok {
		classes = make(map[eip.CIPClass]AttributeProvider)
		router.Classes[string(path)] = classes
	}
	classes[class] = p
}

// ResolveClass finds the attribute provider for class on a CIP path.
func (router *PathRouter) ResolveClass(path []byte, class eip.CIPClass) (AttributeProvider, error) {
	p, ok := router.Classes[string(path)][class]
	if !ok {
		return nil, fmt.Errorf("no provider for class %v on path %v", class, path)
	}
	return p, nil
}

// TagProvider serves class 3 tag reads and writes. Tags are addressed by name
// (with any member/element path appended, e.g. "udt.member" or "arr[3]") and
// values are plain Go values; the server handles the CIP encoding.
type TagProvider interface {
	TagRead(tag string, qty int16) (any, error)
	TagWrite(tag string, value any) error
}

// IOHandler serves class 1 IO connections.
type IOHandler interface {
	// IORead is called every time the RPI triggers for an Input (from the PLC's perspective) IO message.
	// It should return the serialized bytes to send to the controller.
	IORead() ([]byte, error)

	// IOWrite is called every time a class 1 IO message comes in.  The CIP items that came in with the message
	// are passed as arguments.  You should check that you have the correct number of items (should be 2?) and
	// that they are the correct type.
	//
	// items[1] has the actual write payload and it should be a connectedData item.
	// it contains the following in the data section which you can deserialize with items[1].deserialize(xxx):
	// SequenceCounter uint32
	// Header uint16
	// Payload [items[1].Header.Length - 6]byte
	IOWrite(items []eip.CIPItem) error
}

// Deprecated: use TagProvider and/or IOHandler. Kept so code that names this type still compiles.  Will be removed in a future version.
type CIPEndpoint interface {
	TagProvider
	IOHandler
}

// This is a generic tag provider that can handle bi-directional class 3 tag reads and writes.
// If a tag is written that does not exist, that will create it.
// if a tag is read that does not exist, that will result in an error
// it does not handle IO messages.
//
// The built-in MapTagProvider type also only provides rudimentary tag access.
// It doesn't support addressing arrays directly
//
//	It interprets "testtag[3]" as a tag with a literal "[3]" as a string at the end of the map key.
//	Same thing for nested UDT tags - it interprets the dots as literals in the map keys.
//
// So if you need those for testing you'll have to kind of fake out the tag mapping on the server end by
// creating an individual entry in the map for each nested tag with the key being the full access path.
type MapTagProvider struct {
	Mutex sync.Mutex
	Data  map[string]any
}

// this is a thread-safe way to get the value for a tag. Supports
// element addressing of the form `name[N]` — the path parser in
// ioi.go already extracts the index segment and rebuilds it as a
// suffix on the tag name, so when an external client asks for
// `realarr[2]` we look up `realarr` here and return the third
// element rather than failing with "tag not in map".
func (p *MapTagProvider) TagRead(tag string, qty int16) (any, error) {
	tag = strings.ToLower(tag)
	p.Mutex.Lock()
	defer p.Mutex.Unlock()
	if p.Data == nil {
		p.Data = make(map[string]any)
	}

	baseName, elemIdx, hasElem := parseElementTag(tag)

	val, ok := p.Data[baseName]
	if !ok {
		return nil, fmt.Errorf("tag %v not in map", tag)
	}

	t := reflect.ValueOf(val)

	if hasElem {
		if t.Kind() != reflect.Slice {
			return nil, fmt.Errorf("tag %v: element access on non-slice (%T)", tag, val)
		}
		if elemIdx < 0 || elemIdx >= t.Len() {
			return nil, fmt.Errorf("tag %v: element index %d out of range [0..%d)", tag, elemIdx, t.Len())
		}
		// Read a contiguous slice starting at elemIdx for `qty` elements,
		// matching how CIP Read Tag handles array element addressing.
		end := elemIdx + int(qty)
		if end > t.Len() {
			return nil, fmt.Errorf("tag %v: requested %d elements from index %d but array has %d total", tag, qty, elemIdx, t.Len())
		}
		if qty == 1 {
			return t.Index(elemIdx).Interface(), nil
		}
		return t.Slice(elemIdx, end).Interface(), nil
	}

	if t.Kind() == reflect.Slice {
		if int(qty) <= t.Len() {
			values := reflect.Indirect(t)
			v := values.Slice(0, int(qty))
			return v.Interface(), nil
		}
		return nil, fmt.Errorf("too many elements requested %v > %v", qty, t.Len())
	}

	return val, nil
}

// this is a thread-safe way to write a value to a tag. Like TagRead, it
// supports element addressing (`name[N]`) AND preserves the underlying
// element type of an existing typed slice when the caller hands us a
// `[]any` from a CIP write (pylogix and pycomm3 both deserialize array
// payloads as []any in their generic encoding paths). Without that
// conversion, the next read of the tag explodes with
// `binary.Write: some values are not fixed-sized in type []interface {}`.
func (p *MapTagProvider) TagWrite(tag string, value any) error {

	tag = strings.ToLower(tag)
	p.Mutex.Lock()
	defer p.Mutex.Unlock()
	if p.Data == nil {
		p.Data = make(map[string]any)
	}

	baseName, elemIdx, hasElem := parseElementTag(tag)

	if hasElem {
		existing, ok := p.Data[baseName]
		if !ok {
			return fmt.Errorf("tag %v: cannot write element of non-existent array", tag)
		}
		ev := reflect.ValueOf(existing)
		if ev.Kind() != reflect.Slice {
			return fmt.Errorf("tag %v: element write on non-slice (%T)", tag, existing)
		}
		if elemIdx < 0 || elemIdx >= ev.Len() {
			return fmt.Errorf("tag %v: element index %d out of range [0..%d)", tag, elemIdx, ev.Len())
		}
		converted, err := convertToElement(value, ev.Type().Elem())
		if err != nil {
			return fmt.Errorf("tag %v: %w", tag, err)
		}
		// Slices are reference types — mutating in place is safe under the
		// lock and matches the in-place semantics of a Logix array write.
		ev.Index(elemIdx).Set(reflect.ValueOf(converted))
		return nil
	}

	// Full-tag write. If the new value is `[]any` AND the existing tag is a
	// typed slice, coerce element-by-element to preserve the original type
	// so subsequent reads still serialize cleanly.
	if existing, ok := p.Data[baseName]; ok {
		ev := reflect.ValueOf(existing)
		nv := reflect.ValueOf(value)
		if ev.Kind() == reflect.Slice && nv.Kind() == reflect.Slice &&
			nv.Type().Elem().Kind() == reflect.Interface {
			elemType := ev.Type().Elem()
			out := reflect.MakeSlice(reflect.SliceOf(elemType), nv.Len(), nv.Len())
			for i := 0; i < nv.Len(); i++ {
				converted, err := convertToElement(nv.Index(i).Interface(), elemType)
				if err != nil {
					return fmt.Errorf("tag %v element %d: %w", tag, i, err)
				}
				out.Index(i).Set(reflect.ValueOf(converted))
			}
			p.Data[baseName] = out.Interface()
			return nil
		}
	}

	p.Data[baseName] = value
	return nil
}

// parseElementTag splits a tag name on the trailing `[N]` element
// indexer that ioi.go's GetTagFromPath appends when a CIP request
// addresses a specific array element. Returns hasElem=false when the
// tag name has no element suffix or it doesn't parse as an integer.
func parseElementTag(tag string) (base string, idx int, hasElem bool) {
	if !strings.HasSuffix(tag, "]") {
		return tag, 0, false
	}
	open := strings.LastIndex(tag, "[")
	if open < 0 {
		return tag, 0, false
	}
	n, err := strconv.Atoi(tag[open+1 : len(tag)-1])
	if err != nil {
		return tag, 0, false
	}
	return tag[:open], n, true
}

// convertToElement coerces a CIP-decoded scalar (often arriving as
// int32 / float32 / string regardless of the destination slice type)
// into the element type of an existing typed slice. Returns the
// converted value or an error if the cast isn't representable.
func convertToElement(value any, target reflect.Type) (any, error) {
	v := reflect.ValueOf(value)
	if v.Type() == target {
		return value, nil
	}
	if v.Type().ConvertibleTo(target) {
		return v.Convert(target).Interface(), nil
	}
	return nil, fmt.Errorf("cannot convert %T to %v", value, target)
}

// TagList implements the optional TagLister interface and returns a snapshot
// of every tag this provider exposes, along with its CIP type code. Used by
// the Symbol Object (Class 0x6B) GetInstanceAttributeList handler so external
// clients (pycomm3, FactoryTalk View Tag Browser, Studio 5000) can discover
// tag names without prior knowledge — i.e., what every Logix controller
// exposes by default and what gologix Server_Class3 was missing before.
func (p *MapTagProvider) TagList() []ServerTagInfo {
	p.Mutex.Lock()
	defer p.Mutex.Unlock()
	if p.Data == nil {
		return nil
	}
	tags := make([]ServerTagInfo, 0, len(p.Data))
	for name, val := range p.Data {
		typ, n := eip.GoVarToCIPType(val)
		info := ServerTagInfo{Name: name, Type: typ}
		if reflect.ValueOf(val).Kind() == reflect.Slice {
			info.Dimensions = []int{n}
		}
		tags = append(tags, info)
	}
	return tags
}

// ServerTagInfo is the minimum metadata the server needs to render a Symbol Object
// instance: the user-visible tag name, the wire-level CIP type code and, for
// arrays, up to three dimensions (nil or empty for a scalar).
type ServerTagInfo struct {
	Name       string
	Type       eip.CIPType
	Dimensions []int
}

// TagLister is an optional interface a TagProvider can implement to expose
// its full tag set for Symbol Object enumeration. Providers that don't
// implement it (e.g., handler-style endpoints with no static map) simply
// won't show up in the Tag Browser, which mirrors the behaviour of a real
// Logix controller with all symbols hidden by external-access settings.
type TagLister interface {
	TagList() []ServerTagInfo
}

// Instanceable is an optional interface for providers that keep their own
// Symbol Object (class 0x6B) instance IDs. When implemented, the tag list
// reports these IDs and reads/writes addressed by instance are resolved
// through TagByInstance. Without it, access by instance is refused.
// IDs must be non-zero and should stay stable while clients may cache them.
type Instanceable interface {
	TagInstance(name string) (instance uint32, ok bool)
	TagByInstance(instance uint32) (name string, ok bool)
}
