package project

import (
	"fmt"
	"strings"
)

// FBDSheet is one sheet of a function block diagram routine.
type FBDSheet struct {
	Number      int          `json:"number"`
	Description string       `json:"description,omitempty"`
	Elements    []FBDElement `json:"elements,omitempty"`
	// Wires are the sheet's connections, with each end named as the
	// operand it reads or writes: an input or output reference's tag
	// ("Level.PV"), or a block's pin ("PIDE_01.CVEU"). Wires through
	// connectors are followed, so From is always the real source.
	Wires     []FBDWire `json:"wires,omitempty"`
	TextBoxes []string  `json:"text_boxes,omitempty"`
}

// FBDElement is a block, reference or connector on a sheet.
type FBDElement struct {
	ID int `json:"id"`
	// Kind is IRef (input reference), ORef (output reference), ICon/OCon
	// (connectors), Block, AddOnInstruction, JSR, ...
	Kind string `json:"kind"`
	// Type is the instruction of a block, e.g. PIDE, or an AOI's name.
	Type string `json:"type,omitempty"`
	// Operand is the tag a reference reads or writes, or a block's backing
	// tag.
	Operand string `json:"operand,omitempty"`
	// Name is a connector's name.
	Name string `json:"name,omitempty"`
	X    int    `json:"x,omitempty"`
	Y    int    `json:"y,omitempty"`
}

// FBDWire carries a value from one operand to another.
type FBDWire struct {
	From string `json:"from"`
	To   string `json:"to"`
	// Via names the connector a wire passes through.
	Via string `json:"via,omitempty"`
	// Feedback marks a wire that loops back to an earlier block: its
	// destination gets the source's value from the previous execution.
	Feedback bool `json:"feedback,omitempty"`
}

func (w FBDWire) String() string {
	s := w.From + " -> " + w.To
	if w.Via != "" {
		s += " (via connector " + w.Via + ")"
	}
	if w.Feedback {
		s += " (feedback)"
	}
	return s
}

// ParseFBDWire reverses FBDWire.String.
func ParseFBDWire(s string) FBDWire {
	var w FBDWire
	if t, ok := strings.CutSuffix(s, " (feedback)"); ok {
		s, w.Feedback = t, true
	}
	if i := strings.Index(s, " (via connector "); i >= 0 && strings.HasSuffix(s, ")") {
		w.Via = s[i+len(" (via connector ") : len(s)-1]
		s = s[:i]
	}
	w.From, w.To, _ = strings.Cut(s, " -> ")
	return w
}

// IsTagOperand reports whether an FBD wire end names a tag (rather than an
// unnamed function such as ADD#4.Dest).
func IsTagOperand(s string) bool {
	return s != "" && !strings.ContainsAny(s, "#? ")
}

// Wires lists every wire in a routine.
func (r *Routine) Wires() []FBDWire {
	var out []FBDWire
	for _, s := range r.Sheets {
		out = append(out, s.Wires...)
	}
	return out
}

// fbdReferences finds the uses of tag in a routine's FBD sheets: the source
// end of a wire is read, the destination written. Blocks whose backing tag
// matches are listed as Unknown access.
func (p *Project) fbdReferences(rr RoutineRef, scope, tag string) []Reference {
	var out []Reference
	for _, s := range rr.Routine.Sheets {
		n := s.Number
		add := func(op, instr string, acc Access, text string) {
			l := rr.loc()
			sheet := n
			l.Sheet = &sheet
			out = append(out, Reference{Location: l, Instruction: instr, Operand: op, Access: acc, Text: text})
		}
		for _, w := range s.Wires {
			if IsTagOperand(w.From) && p.matchesTag(w.From, scope, tag) {
				add(w.From, "wire", Read, w.String())
			}
			if IsTagOperand(w.To) && p.matchesTag(w.To, scope, tag) {
				add(w.To, "wire", Write, w.String())
			}
		}
		for _, e := range s.Elements {
			if e.Operand == "" || e.Kind == "IRef" || e.Kind == "ORef" {
				continue
			}
			if p.matchesTag(e.Operand, scope, tag) {
				add(e.Operand, e.Type, Unknown, fmt.Sprintf("%s block %s(%s)", e.Kind, e.Type, e.Operand))
			}
		}
	}
	return out
}

// fbdSearch returns the FBD wires, blocks and text boxes matching match.
func fbdSearch(rr RoutineRef, match func(string) bool) []Reference {
	var out []Reference
	for _, s := range rr.Routine.Sheets {
		n := s.Number
		add := func(text string) {
			l := rr.loc()
			sheet := n
			l.Sheet = &sheet
			out = append(out, Reference{Location: l, Text: text})
		}
		for _, w := range s.Wires {
			if t := w.String(); match(t) {
				add(t)
			}
		}
		for _, e := range s.Elements {
			if e.Kind == "IRef" || e.Kind == "ORef" {
				continue // covered by the wires
			}
			if t := strings.TrimSpace(fmt.Sprintf("%s %s(%s)%s", e.Kind, e.Type, e.Operand, e.Name)); match(t) {
				add(t)
			}
		}
		for _, t := range s.TextBoxes {
			if match(t) {
				add("text box: " + t)
			}
		}
	}
	return out
}
