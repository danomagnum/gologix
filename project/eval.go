package project

import (
	"fmt"
	"math"
	"strings"
)

// Tri is a three state logic value: a rung condition is true, false, or
// can't be determined (an operand couldn't be read, or the instruction isn't
// one we evaluate).
type Tri int

const (
	TriUnknown Tri = iota
	TriFalse
	TriTrue
)

func (t Tri) String() string {
	switch t {
	case TriTrue:
		return "TRUE"
	case TriFalse:
		return "FALSE"
	}
	return "?"
}

// MarshalText makes Tri encode as TRUE/FALSE/? in JSON.
func (t Tri) MarshalText() ([]byte, error) { return []byte(t.String()), nil }

// UnmarshalText decodes TRUE/FALSE/?.
func (t *Tri) UnmarshalText(b []byte) error {
	switch strings.ToUpper(string(b)) {
	case "TRUE":
		*t = TriTrue
	case "FALSE":
		*t = TriFalse
	default:
		*t = TriUnknown
	}
	return nil
}

func triOf(b bool) Tri {
	if b {
		return TriTrue
	}
	return TriFalse
}

func and(a, b Tri) Tri {
	if a == TriFalse || b == TriFalse {
		return TriFalse
	}
	if a == TriTrue && b == TriTrue {
		return TriTrue
	}
	return TriUnknown
}

func or(a, b Tri) Tri {
	if a == TriTrue || b == TriTrue {
		return TriTrue
	}
	if a == TriFalse && b == TriFalse {
		return TriFalse
	}
	return TriUnknown
}

// EvalStep is one instruction's state in an evaluated rung.
type EvalStep struct {
	Instruction string         `json:"instruction"`
	Path        string         `json:"path"` // position, e.g. "3" or "2.b1.0"
	In          Tri            `json:"rung_in"`
	Out         Tri            `json:"rung_out"`
	Values      map[string]any `json:"values,omitempty"`
	Note        string         `json:"note,omitempty"`
	// Cond is a condition instruction's own result, whatever reaches it.
	Cond *Tri `json:"condition,omitempty"`
	// Blocking marks a false condition that has to become true for the
	// rung to be true: every false condition in series with the output,
	// and the false conditions of a parallel branch none of whose legs is
	// true.
	Blocking bool `json:"blocking,omitempty"`
}

// EvalResult is a rung evaluated against live values.
type EvalResult struct {
	Rung      string     `json:"rung"`
	Annotated string     `json:"annotated"`
	Result    Tri        `json:"rung_result"`
	Steps     []EvalStep `json:"instructions"`
	Blocking  []string   `json:"blocking_conditions,omitempty"`
	Unread    []string   `json:"unread_operands,omitempty"`
}

// ValueFunc returns an operand's live value.
type ValueFunc func(operand string) (any, bool)

// timerMembers are the status members worth showing for structure operands.
var timerMembers = map[string][]string{
	"TON": {"PRE", "ACC", "EN", "TT", "DN"}, "TOF": {"PRE", "ACC", "EN", "TT", "DN"},
	"RTO": {"PRE", "ACC", "EN", "TT", "DN"}, "CTU": {"PRE", "ACC", "CU", "DN", "OV"},
	"CTD": {"PRE", "ACC", "CD", "DN", "UN"}, "MSG": {"EN", "DN", "ER", "ERR", "EXERR"},
	"PID": {"SP", "PV", "CV", "KP", "KI", "KD"},
}

// operandsToRead returns, for each instruction in order, the operand names
// whose values Evaluate needs.
func operandsToRead(e *Element) []string {
	var out []string
	args := e.Args
	switch strings.ToUpper(e.Name) {
	case "JMP", "LBL":
		return nil // a label
	case "JSR", "FOR", "SFR", "SFP":
		// a routine name, then (for JSR) the parameters passed
		if len(args) > 0 {
			args = args[1:]
		}
		for _, a := range args {
			out = append(out, OperandTags(a)...)
		}
		return out
	}
	if m, ok := timerMembers[strings.ToUpper(e.Name)]; ok && len(e.Args) > 0 {
		for _, mem := range m {
			out = append(out, e.Args[0]+"."+mem)
		}
		for _, a := range e.Args[1:] {
			out = append(out, OperandTags(a)...)
		}
		return out
	}
	for _, a := range e.Args {
		out = append(out, OperandTags(a)...)
	}
	return out
}

// RungOperands lists the distinct operands of a rung that Evaluate would
// read, in rung order.
func RungOperands(series []*Element) []string {
	// operandsToRead skips program control instructions, whose first
	// operand names a routine or label
	var out []string
	seen := map[string]bool{}
	Walk(series, func(e *Element) {
		for _, o := range operandsToRead(e) {
			if !seen[o] {
				seen[o] = true
				out = append(out, o)
			}
		}
	})
	return out
}

// Evaluate works out power flow through a rung from live operand values.
func Evaluate(text string, values ValueFunc) (*EvalResult, error) {
	series, err := ParseRung(text)
	if err != nil {
		return nil, err
	}
	ev := &evaluator{values: values, unread: map[string]bool{}}
	res := &EvalResult{Rung: text}
	res.Result, _ = ev.series(series, TriTrue, "")
	idx := 0
	res.Annotated = ev.render(series, &idx) + ";"
	res.Steps = ev.steps
	for _, s := range ev.steps {
		if s.Blocking {
			res.Blocking = append(res.Blocking, fmt.Sprintf("%s at %s", s.Instruction, s.Path))
		}
	}
	for _, o := range ev.unreadOrder {
		res.Unread = append(res.Unread, o)
	}
	return res, nil
}

type evaluator struct {
	values      ValueFunc
	steps       []EvalStep
	unread      map[string]bool
	unreadOrder []string
}

// series evaluates a series of elements. It returns the power out of the
// series and the series' own truth: the AND of its conditions, ignoring
// what reaches it.
func (ev *evaluator) series(s []*Element, in Tri, path string) (Tri, Tri) {
	cur, local := in, TriTrue
	for i, e := range s {
		p := fmt.Sprint(i)
		if path != "" {
			p = path + "." + p
		}
		if e.IsBranch() {
			out, own := TriFalse, TriFalse
			first := len(ev.steps)
			for li, leg := range e.Legs {
				o, l := ev.series(leg, cur, fmt.Sprintf("%s.b%d", p, li))
				out, own = or(out, o), or(own, l)
			}
			if own == TriTrue {
				// a leg is true, so false conditions in the other legs
				// don't stop the rung
				for i := first; i < len(ev.steps); i++ {
					ev.steps[i].Blocking = false
				}
			}
			cur, local = out, and(local, own)
			continue
		}
		var c Tri
		cur, c = ev.instruction(e, cur, p)
		local = and(local, c)
	}
	return cur, local
}

func (ev *evaluator) get(op string) (any, bool) {
	v, ok := ev.values(op)
	if !ok && !ev.unread[op] {
		ev.unread[op] = true
		ev.unreadOrder = append(ev.unreadOrder, op)
	}
	return v, ok
}

// num returns an operand's numeric value: a literal or a read value.
func (ev *evaluator) num(op string, vals map[string]any) (float64, bool) {
	if f, ok := ParseNumber(op); ok {
		return f, true
	}
	v, ok := ev.get(op)
	if !ok {
		return 0, false
	}
	vals[op] = v
	return toFloat(v)
}

func (ev *evaluator) bit(op string, vals map[string]any) Tri {
	v, ok := ev.get(op)
	if !ok {
		return TriUnknown
	}
	vals[op] = v
	f, ok := toFloat(v)
	if !ok {
		return TriUnknown
	}
	return triOf(f != 0)
}

// instruction evaluates one instruction, returning the power out and its
// own truth (TRUE for instructions that aren't conditions).
func (ev *evaluator) instruction(e *Element, in Tri, path string) (Tri, Tri) {
	name := strings.ToUpper(e.Name)
	st := EvalStep{Instruction: e.String(), Path: path, In: in, Values: map[string]any{}}
	arg := func(i int) string {
		if i < len(e.Args) {
			return e.Args[i]
		}
		return ""
	}
	cond := TriUnknown
	isCond := true
	switch name {
	case "XIC":
		cond = ev.bit(arg(0), st.Values)
	case "XIO":
		c := ev.bit(arg(0), st.Values)
		switch c {
		case TriTrue:
			cond = TriFalse
		case TriFalse:
			cond = TriTrue
		}
	case "EQU", "NEQ", "LES", "LEQ", "GRT", "GEQ":
		a, okA := ev.num(arg(0), st.Values)
		c, okB := ev.num(arg(1), st.Values)
		if okA && okB {
			switch name {
			case "EQU":
				cond = triOf(a == c)
			case "NEQ":
				cond = triOf(a != c)
			case "LES":
				cond = triOf(a < c)
			case "LEQ":
				cond = triOf(a <= c)
			case "GRT":
				cond = triOf(a > c)
			case "GEQ":
				cond = triOf(a >= c)
			}
		}
	case "LIM":
		lo, ok1 := ev.num(arg(0), st.Values)
		t, ok2 := ev.num(arg(1), st.Values)
		hi, ok3 := ev.num(arg(2), st.Values)
		if ok1 && ok2 && ok3 {
			if lo <= hi {
				cond = triOf(lo <= t && t <= hi)
			} else {
				cond = triOf(t >= lo || t <= hi)
			}
		}
	case "MEQ":
		s, ok1 := ev.num(arg(0), st.Values)
		m, ok2 := ev.num(arg(1), st.Values)
		c, ok3 := ev.num(arg(2), st.Values)
		if ok1 && ok2 && ok3 {
			cond = triOf(int64(s)&int64(m) == int64(c)&int64(m))
		}
	case "AFI":
		cond = TriFalse
	case "ONS", "OSR", "OSF":
		isCond = false
		st.Note = "one-shot: true for a single scan on a transition, so a snapshot usually shows it false"
		for _, o := range operandsToRead(e) {
			if v, ok := ev.get(o); ok {
				st.Values[o] = v
			}
		}
	case "CMP":
		st.Note = "expression not evaluated; values shown"
		for _, o := range operandsToRead(e) {
			if v, ok := ev.get(o); ok {
				st.Values[o] = v
			}
		}
	default:
		isCond = false
		if !Known(name) {
			st.Note = "AOI or unrecognised instruction; assumed to pass rung state through"
		}
		for _, o := range operandsToRead(e) {
			if v, ok := ev.get(o); ok {
				st.Values[o] = v
			}
		}
	}

	out, own := in, TriTrue
	switch {
	case isCond:
		out, own = and(in, cond), cond
		c := cond
		st.Cond = &c
		st.Blocking = cond == TriFalse
	case name == "ONS":
		// passes power for one scan only
		out = and(in, TriUnknown)
	}
	st.Out = out
	if len(st.Values) == 0 {
		st.Values = nil
	}
	ev.steps = append(ev.steps, st)

	return out, own
}

// render writes the rung with each instruction's state after it, e.g.
// XIC(a){TRUE}XIO(b){FALSE<-blocking}OTE(c){in=FALSE}.
func (ev *evaluator) render(s []*Element, idx *int) string {
	var b strings.Builder
	for _, e := range s {
		if e.IsBranch() {
			b.WriteString("[")
			for li, leg := range e.Legs {
				if li > 0 {
					b.WriteString(" , ")
				}
				b.WriteString(ev.render(leg, idx))
			}
			b.WriteString("]")
			continue
		}
		st := ev.steps[*idx]
		*idx++
		b.WriteString(e.String())
		switch {
		case st.Cond != nil:
			fmt.Fprintf(&b, "{%s}", condTag(*st.Cond, st.Blocking))
		case IsOutput(e.Name):
			fmt.Fprintf(&b, "{in=%s}", st.In)
		}
	}
	return b.String()
}

func condTag(c Tri, blocking bool) string {
	if blocking {
		return "FALSE<-blocking"
	}
	return c.String()
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int8:
		return float64(x), true
	case int16:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		if math.IsNaN(float64(x)) {
			return 0, false
		}
		return float64(x), true
	case float64:
		return x, !math.IsNaN(x)
	}
	return 0, false
}
