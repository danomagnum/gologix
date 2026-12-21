package acd

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/danomagnum/gologix/project"
)

// Function block diagrams are stored twice in an ACD file.
//
// The drawing lives in Nameless.Dat under the routine: sheet records (kind 3,
// sheet number at 0x28) each own an element container (kind 7), a wire
// container (kind 9) and a text box container (kind 0x83). Element records
// hold kind (0x0E input reference, 0x0D output reference, other values
// blocks) at 0x10, element id at 0x14, X/Y at 0x18/0x1C and the operand as
// an FF FE FF string. Wire records (kind 0x11) hold the source element's
// object id and pin at 0x18/0x1C and the destination's at 0x20/0x24;
// feedback wires (drawn looping back) are kind 0x12. Connectors (0x10
// output, 0x0F input) point at 0x20 to a record holding their name. Pin
// numbers are not consistently member indexes, so they are not used when the
// compiled form is available.
//
// The compiled form is ladder-like text in SbRegion.Dat ("REGION NT"),
// reached through the region map from records under the routine. Each wire
// becomes XIC(src)OTE(dst)ATI() for BOOLs or MOV(src,dst) otherwise; input
// references are first copied into hidden __l... tags; a block runs as
// XIC(blk.EnableIn)BAND(blk), or as start_block(...)AND(...)end_block(...)
// for instructions used as blocks. Wires are taken from the compiled form,
// which names every pin exactly, and placed on the sheet of their
// destination element.

const (
	fbdSheetKind        = 0x03
	fbdElementsKind     = 0x07
	fbdWiresKind        = 0x09
	fbdTextBoxesKind    = 0x83
	fbdIRefKind         = 0x0E
	fbdORefKind         = 0x0D
	fbdWireKind         = 0x11
	fbdFeedbackWireKind = 0x12
	fbdOConKind         = 0x10 // output connector
	fbdIConKind         = 0x0F // input connector
)

type fbdLayoutElement struct {
	sheet int // sheet number
	elem  project.FBDElement
}

type fbdLayoutWire struct {
	sheet          int
	from, to       uint32
	fromPin, toPin uint32
	feedback       bool
}

func (b *builder) fbd(c *compsRecord, r *rx) []project.FBDSheet {
	db := b.db
	// every nameless record under the routine, parents before children
	var all []uint32
	seen := map[uint32]bool{c.ObjectID: true}
	queue := []uint32{c.ObjectID}
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		for _, k := range db.namelessChildren[id] {
			if !seen[k] {
				seen[k] = true
				all = append(all, k)
				queue = append(queue, k)
			}
		}
	}
	kind := func(id uint32) uint16 {
		if n, ok := db.namelessByID[id]; ok {
			return u16(n.Record, 0x10)
		}
		return 0
	}

	// compiled logic
	var texts []string
	for _, id := range all {
		entries := db.regions[id]
		for i := len(entries) - 1; i >= 0; i-- { // stored last-executed first
			if t, ok := db.rungs[entries[i].ObjectID]; ok {
				texts = append(texts, t)
			}
		}
	}
	wires, blockType := compileFBD(texts)

	// drawing
	textBoxes := map[string]string{}
	for _, cm := range b.comments(r) {
		if (cm.RecordType == 0x06 || cm.RecordType == 0x08) && cm.TagRef != "" {
			textBoxes[cm.TagRef] = cm.Text
		}
	}
	var sheets []project.FBDSheet
	elems := map[uint32]fbdLayoutElement{}
	var drawn []fbdLayoutWire
	for _, id := range all {
		if kind(id) != fbdSheetKind {
			continue
		}
		containers := db.namelessChildren[id]
		isSheet := false
		for _, k := range containers {
			if kind(k) == fbdElementsKind {
				isSheet = true
			}
		}
		if !isSheet {
			continue
		}
		rec := db.namelessByID[id].Record
		sh := project.FBDSheet{Number: int(u32(rec, 0x28))}
		if sh.Number == 0 {
			sh.Number = len(sheets) + 1
		}
		sh.Description, _ = fffeffString(rec, 0x2C)
		for _, ct := range containers {
			for _, k := range db.namelessChildren[ct] {
				er := db.namelessByID[k].Record
				switch kind(ct) {
				case fbdElementsKind:
					e := project.FBDElement{ID: int(u32(er, 0x14)), X: int(int32(u32(er, 0x18))), Y: int(int32(u32(er, 0x1C)))}
					if op, ok := findFFFEFF(er); ok {
						e.Operand = resolveRefs(op, db.name)
					}
					switch kc := u16(er, 0x10); kc {
					case fbdIRefKind:
						e.Kind = "IRef"
					case fbdORefKind:
						e.Kind = "ORef"
					case fbdOConKind, fbdIConKind:
						// 0x20 points at the connector's name record, shared
						// by the connector's output and inputs
						e.Kind, e.Operand = "OCon", ""
						if kc == fbdIConKind {
							e.Kind = "ICon"
						}
						if n, ok := db.namelessByID[u32(er, 0x20)]; ok {
							e.Name, _ = findFFFEFF(n.Record)
						}
					default:
						e.Kind = "Block"
						e.Type = blockType[strings.ToLower(e.Operand)]
						if e.Type == "" {
							e.Type = fmt.Sprintf("Element(0x%X)", kc)
						}
					}
					elems[k] = fbdLayoutElement{sheet: sh.Number, elem: e}
					sh.Elements = append(sh.Elements, e)
				case fbdWiresKind:
					if wk := u16(er, 0x10); len(er) >= 0x28 && (wk == fbdWireKind || wk == fbdFeedbackWireKind) {
						drawn = append(drawn, fbdLayoutWire{sh.Number, u32(er, 0x18), u32(er, 0x20), u32(er, 0x1C), u32(er, 0x24), wk == fbdFeedbackWireKind})
					}
				case fbdTextBoxesKind:
					if t := strings.TrimSpace(textBoxes[fmt.Sprintf("MD_%d", u32(er, 0x14))]); t != "" {
						sh.TextBoxes = append(sh.TextBoxes, t)
					}
				}
			}
		}
		sheets = append(sheets, sh)
	}
	sort.SliceStable(sheets, func(i, j int) bool { return sheets[i].Number < sheets[j].Number })
	if len(sheets) == 0 {
		if len(wires) == 0 {
			return nil
		}
		sheets = []project.FBDSheet{{Number: 1}}
	}
	sheetOf := func(n int) *project.FBDSheet {
		for i := range sheets {
			if sheets[i].Number == n {
				return &sheets[i]
			}
		}
		return &sheets[0]
	}

	if len(wires) == 0 {
		// no compiled form: fall back to the drawing, naming pins by number
		end := func(oid, pin uint32) string {
			le, ok := elems[oid]
			if !ok {
				return fmt.Sprintf("?%08x", oid)
			}
			if le.elem.Kind == "IRef" || le.elem.Kind == "ORef" {
				return le.elem.Operand
			}
			return fmt.Sprintf("%s.pin%d", le.elem.Operand, pin)
		}
		for _, w := range drawn {
			sh := sheetOf(w.sheet)
			sh.Wires = append(sh.Wires, project.FBDWire{From: end(w.from, w.fromPin), To: end(w.to, w.toPin), Feedback: w.feedback})
		}
		return sheets
	}

	fixFBDWires(wires, elems, drawn)

	// place each compiled wire on its destination element's sheet
	place := map[string]int{} // lower operand -> sheet number
	for _, le := range elems {
		k := strings.ToLower(le.elem.Operand)
		if n, dup := place[k]; k != "" && (!dup || le.sheet < n) {
			place[k] = le.sheet
		}
	}
	find := func(op string) (int, bool) {
		op = strings.ToLower(op)
		if n, ok := place[op]; ok {
			return n, true
		}
		n, ok := place[baseName(op)]
		return n, ok
	}
	for _, w := range wires {
		n, ok := find(w.To)
		if !ok {
			n, _ = find(w.From)
		}
		sh := sheetOf(n)
		sh.Wires = append(sh.Wires, w)
	}
	return sheets
}

// baseName strips members, bits and indexes from an operand.
func baseName(op string) string {
	if i := strings.IndexAny(op, ".["); i >= 0 {
		return op[:i]
	}
	return op
}

// isFBDTemp reports whether a tag is one of the hidden tags the compiler
// uses to carry wire values.
func isFBDTemp(op string) bool {
	return strings.HasPrefix(baseName(op), "__")
}

// compileFBD extracts wires and block instructions from an FBD routine's
// compiled regions. blockType maps a block's lower case backing tag to its
// instruction.
func compileFBD(texts []string) ([]project.FBDWire, map[string]string) {
	type conn struct{ from, to string }
	var conns []conn
	blockType := map[string]string{}
	for _, t := range texts {
		els, err := project.ParseRung(t)
		if err != nil {
			continue
		}
		owner := ""
		for i := 0; i < len(els); i++ {
			e := els[i]
			if e.IsBranch() {
				continue
			}
			arg := func(n int) string {
				if n < len(e.Args) {
					return strings.TrimSpace(e.Args[n])
				}
				return ""
			}
			// the markers may carry a number: end_block1, end_block2, ...
			switch name := strings.ToUpper(e.Name); {
			case strings.HasPrefix(name, "START_BLOCK"):
				owner = baseName(arg(0))
				continue
			case strings.HasPrefix(name, "END_BLOCK"):
				owner = ""
				continue
			}
			if owner != "" {
				blockType[strings.ToLower(owner)] = e.Name
				continue
			}
			switch strings.ToUpper(e.Name) {
			case "XIC":
				if i+1 < len(els) && !els[i+1].IsBranch() && strings.EqualFold(els[i+1].Name, "OTE") && len(els[i+1].Args) > 0 {
					conns = append(conns, conn{arg(0), strings.TrimSpace(els[i+1].Args[0])})
					i++
					if i+1 < len(els) && strings.EqualFold(els[i+1].Name, "ATI") {
						i++
					}
				}
			case "MOV":
				if len(e.Args) == 2 {
					conns = append(conns, conn{arg(0), arg(1)})
				}
			case "OTE", "OTL", "OTU", "ATI", "NOP":
			default:
				if a := arg(0); a != "" {
					blockType[strings.ToLower(baseName(a))] = e.Name
				}
			}
		}
	}
	// hidden tags carry wire values: resolve them back to their source
	alias := map[string]string{}
	for _, c := range conns {
		if isFBDTemp(c.to) {
			alias[strings.ToLower(c.to)] = c.from
		}
	}
	resolve := func(s string) string {
		for range 8 {
			if a, ok := alias[strings.ToLower(s)]; ok {
				s = a
				continue
			}
			b := baseName(s)
			if a, ok := alias[strings.ToLower(b)]; ok && b != s {
				s = a + s[len(b):]
				continue
			}
			break
		}
		return s
	}
	var wires []project.FBDWire
	dup := map[project.FBDWire]bool{}
	for _, c := range conns {
		if isFBDTemp(c.to) {
			continue
		}
		w := project.FBDWire{From: resolve(c.from), To: c.to}
		if !dup[w] {
			dup[w] = true
			wires = append(wires, w)
		}
	}
	return wires, blockType
}

// fixFBDWires uses the drawing to restore what compiling loses: an input
// reference to an alias is compiled as the alias's target
// (DrillPress:I.ActualDir becomes DrillPress:I.DriveStatus.3), and a wire
// through a connector is compiled as a direct wire.
func fixFBDWires(wires []project.FBDWire, elems map[uint32]fbdLayoutElement, drawn []fbdLayoutWire) {
	if len(drawn) == 0 {
		return
	}
	// elements an operand belongs to: references by operand, blocks by
	// their backing tag
	owners := func(op string) []uint32 {
		var out []uint32
		for oid, le := range elems {
			e := le.elem
			switch e.Kind {
			case "IRef", "ORef":
				if strings.EqualFold(e.Operand, op) {
					out = append(out, oid)
				}
			case "Block":
				if e.Operand != "" && strings.EqualFold(e.Operand, baseName(op)) {
					out = append(out, oid)
				}
			}
		}
		return out
	}
	into := func(dst []uint32, kind string) []uint32 {
		var out []uint32
		for _, d := range drawn {
			for _, t := range dst {
				if d.to == t && elems[d.from].elem.Kind == kind {
					out = append(out, d.from)
				}
			}
		}
		return out
	}
	drawnFrom := func(from, to uint32) bool {
		for _, d := range drawn {
			if d.from == from && d.to == to {
				return true
			}
		}
		return false
	}
	sourced := map[string]bool{}
	for _, w := range wires {
		sourced[strings.ToLower(w.From)] = true
	}
	for i := range wires {
		w := &wires[i]
		dst := owners(w.To)
		src := owners(w.From)
		if len(src) == 0 {
			// an input reference whose operand no compiled wire reads
			cand := map[string]bool{}
			for _, oid := range into(dst, "IRef") {
				if op := elems[oid].elem.Operand; !sourced[strings.ToLower(op)] {
					cand[op] = true
				}
			}
			if len(cand) == 1 {
				for op := range cand {
					w.From = op
					src = owners(op)
				}
			}
		}
		for _, d := range drawn {
			if d.feedback && slices.Contains(src, d.from) && slices.Contains(dst, d.to) {
				w.Feedback = true
			}
		}
		// a connector feeding the destination whose output connector the
		// source feeds
		for _, ic := range into(dst, "ICon") {
			name := elems[ic].elem.Name
			for oc, le := range elems {
				if le.elem.Kind != "OCon" || !strings.EqualFold(le.elem.Name, name) {
					continue
				}
				for _, s := range src {
					if drawnFrom(s, oc) {
						w.Via = name
					}
				}
			}
		}
	}
}
