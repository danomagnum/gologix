package project

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// Element is one item of a ladder rung: an instruction or a parallel branch.
type Element struct {
	// Instruction fields
	Name string   `json:"name,omitempty"`
	Args []string `json:"args,omitempty"`
	// Branch: each leg is a series of elements
	Legs [][]*Element `json:"legs,omitempty"`
}

// IsBranch reports whether the element is a parallel branch.
func (e *Element) IsBranch() bool { return e.Legs != nil }

// String renders the element back to neutral text.
func (e *Element) String() string {
	if e.IsBranch() {
		legs := make([]string, len(e.Legs))
		for i, l := range e.Legs {
			legs[i] = SeriesString(l)
		}
		return "[" + strings.Join(legs, ",") + "]"
	}
	return e.Name + "(" + strings.Join(e.Args, ",") + ")"
}

// SeriesString renders a series of elements.
func SeriesString(s []*Element) string {
	var b strings.Builder
	for _, e := range s {
		b.WriteString(e.String())
	}
	return b.String()
}

// ParseRung parses neutral rung text such as
// "XIC(a)[XIO(b),XIC(c)]OTE(d);" into a series of elements.
func ParseRung(text string) ([]*Element, error) {
	p := &rungParser{s: strings.TrimSpace(text)}
	p.s = strings.TrimSuffix(p.s, ";")
	series, err := p.series()
	if err != nil {
		return nil, err
	}
	p.skipSpace()
	if p.i < len(p.s) {
		return series, fmt.Errorf("unexpected %q at %d", p.s[p.i], p.i)
	}
	return series, nil
}

type rungParser struct {
	s string
	i int
}

func (p *rungParser) skipSpace() {
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t' || p.s[p.i] == '\r' || p.s[p.i] == '\n') {
		p.i++
	}
}

func (p *rungParser) series() ([]*Element, error) {
	out := []*Element{}
	for {
		p.skipSpace()
		if p.i >= len(p.s) || p.s[p.i] == ',' || p.s[p.i] == ']' {
			return out, nil
		}
		if p.s[p.i] == '[' {
			p.i++
			br := &Element{Legs: [][]*Element{}}
			for {
				leg, err := p.series()
				if err != nil {
					return nil, err
				}
				br.Legs = append(br.Legs, leg)
				p.skipSpace()
				if p.i >= len(p.s) {
					return nil, fmt.Errorf("unterminated branch")
				}
				if p.s[p.i] == ',' {
					p.i++
					continue
				}
				p.i++ // ']'
				break
			}
			out = append(out, br)
			continue
		}
		e, err := p.instruction()
		if err != nil {
			return nil, err
		}
		out = append(out, e)
	}
}

func (p *rungParser) instruction() (*Element, error) {
	start := p.i
	for p.i < len(p.s) && p.s[p.i] != '(' && p.s[p.i] != '[' && p.s[p.i] != ',' && p.s[p.i] != ']' && p.s[p.i] != ' ' {
		p.i++
	}
	name := p.s[start:p.i]
	if name == "" {
		return nil, fmt.Errorf("expected instruction at %d", start)
	}
	e := &Element{Name: name, Args: []string{}}
	if p.i >= len(p.s) || p.s[p.i] != '(' {
		return e, nil
	}
	p.i++
	depth, argStart := 0, p.i
	inStr := byte(0)
	for p.i < len(p.s) {
		c := p.s[p.i]
		switch {
		case inStr != 0:
			if c == inStr {
				inStr = 0
			}
		case c == '\'' || c == '"':
			inStr = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			if depth == 0 && c == ')' {
				e.Args = append(e.Args, strings.TrimSpace(p.s[argStart:p.i]))
				p.i++
				if len(e.Args) == 1 && e.Args[0] == "" {
					e.Args = []string{}
				}
				return e, nil
			}
			depth--
		case c == ',' && depth == 0:
			e.Args = append(e.Args, strings.TrimSpace(p.s[argStart:p.i]))
			argStart = p.i + 1
		}
		p.i++
	}
	return nil, fmt.Errorf("unterminated instruction %s", name)
}

// Walk calls fn for every instruction in a series, depth first, in rung order.
func Walk(s []*Element, fn func(*Element)) {
	for _, e := range s {
		if e.IsBranch() {
			for _, l := range e.Legs {
				Walk(l, fn)
			}
			continue
		}
		fn(e)
	}
}

// Access is how an instruction uses an operand.
type Access string

const (
	Read    Access = "read"
	Write   Access = "write"
	Unknown Access = "unknown" // e.g. AOI calls, where it depends on the parameter
)

// destinations lists, per instruction, the operand positions it writes.
var destinations = map[string][]int{
	"OTE": {0}, "OTL": {0}, "OTU": {0}, "ONS": {0}, "OSR": {0, 1}, "OSF": {0, 1},
	"TON": {0}, "TOF": {0}, "RTO": {0}, "CTU": {0}, "CTD": {0}, "RES": {0},
	"TONR": {0}, "TOFR": {0}, "RTOR": {0}, "CTUD": {0},
	"MOV": {1}, "MVM": {2}, "BTD": {3}, "CLR": {0}, "SWPB": {2}, "COP": {1}, "CPS": {1}, "FLL": {1},
	"CPT": {0}, "ADD": {2}, "SUB": {2}, "MUL": {2}, "DIV": {2}, "MOD": {2}, "SQR": {1}, "SQRT": {1},
	"NEG": {1}, "ABS": {1}, "AND": {2}, "OR": {2}, "XOR": {2}, "NOT": {1}, "BAND": {0}, "BOR": {0},
	"TOD": {1}, "FRD": {1}, "DEG": {1}, "RAD": {1}, "SIN": {1}, "COS": {1}, "TAN": {1},
	"ASN": {1}, "ACS": {1}, "ATN": {1}, "LN": {1}, "LOG": {1}, "XPY": {2}, "TRN": {1}, "TRUNC": {1},
	"BSL": {0, 1}, "BSR": {0, 1}, "FFL": {1, 2}, "FFU": {0, 1, 2}, "LFL": {1, 2}, "LFU": {0, 1, 2},
	"SQO": {2, 3}, "SQI": {2}, "SQL": {1, 2}, "FAL": {0}, "FSC": {0}, "FBC": {3, 4, 5}, "DDT": {3, 4, 5},
	"AVE": {2, 3}, "SRT": {1}, "STD": {2, 3}, "SIZE": {2},
	"GSV": {3}, "MSG": {0}, "PID": {0, 3}, "PIDE": {0}, "SCL": {0}, "SCP": {5},
	"CONCAT": {2}, "MID": {3}, "DTOS": {1}, "STOD": {1}, "RTOS": {1}, "STOR": {1},
	"UPPER": {1}, "LOWER": {1}, "FIND": {4}, "INSERT": {3}, "DELETE": {3},
	"ARD": {1}, "ARL": {1}, "AWA": {2}, "AWT": {2}, "ABL": {1}, "ACB": {1}, "ACL": {}, "AHL": {4},
	"SFR": {}, "SFP": {}, "JSR": {}, "RET": {}, "SBR": {}, "JMP": {}, "LBL": {}, "NOP": {}, "AFI": {},
	"MCR": {}, "TND": {}, "UID": {}, "UIE": {}, "EOT": {}, "EVENT": {}, "IOT": {}, "FOR": {}, "BRK": {},
	"XIC": {}, "XIO": {}, "EQU": {}, "NEQ": {}, "LES": {}, "LEQ": {}, "GRT": {}, "GEQ": {}, "LIM": {},
	"MEQ": {}, "CMP": {}, "SSV": {},
	"ALMD": {0}, "ALMA": {0},
}

// motion instructions write their motion control tag (operand 1).
var motion = map[string]bool{
	"MSO": true, "MSF": true, "MASD": true, "MASR": true, "MAFR": true, "MAS": true, "MAH": true,
	"MAJ": true, "MAM": true, "MAG": true, "MCD": true, "MRP": true, "MAPC": true, "MATC": true,
	"MAOC": true, "MDO": true, "MDF": true, "MDS": true, "MCS": true, "MCLM": true, "MCCM": true,
	"MCCD": true, "MCSD": true, "MCSR": true, "MDCC": true, "MCT": true, "MCTP": true, "MAW": true,
	"MAR": true, "MDR": true, "MDW": true, "MGS": true, "MGSD": true, "MGSR": true, "MGSP": true,
}

// Known reports whether name is a built in instruction this package knows.
func Known(name string) bool {
	_, ok := destinations[strings.ToUpper(name)]
	return ok || motion[strings.ToUpper(name)]
}

// OperandAccess returns how instruction name uses its operand at position i.
func OperandAccess(name string, i int) Access {
	name = strings.ToUpper(name)
	if motion[name] {
		if i == 1 {
			return Write
		}
		return Read
	}
	d, ok := destinations[name]
	if !ok {
		return Unknown
	}
	for _, x := range d {
		if x == i {
			return Write
		}
	}
	return Read
}

// IsOutput reports whether an instruction is an output (right hand side)
// instruction rather than a condition.
func IsOutput(name string) bool {
	switch strings.ToUpper(name) {
	case "XIC", "XIO", "EQU", "NEQ", "LES", "LEQ", "GRT", "GEQ", "LIM", "MEQ", "CMP", "ONS", "OSR", "OSF", "AFI":
		return false
	}
	return true
}

var (
	reIdent   = regexp.MustCompile(`(?i)(?:program:)?[A-Za-z_][A-Za-z0-9_:]*(?:\[[^\]]*\])*(?:\.[A-Za-z0-9_]+(?:\[[^\]]*\])*)*`)
	reNumeric = regexp.MustCompile(`^[-+]?(?:\d+#[0-9A-Fa-f_]+|\d[\d_]*(?:\.\d*)?(?:[eE][-+]?\d+)?|\.\d+(?:[eE][-+]?\d+)?)$`)
)

// exprKeywords are names that appear in CPT/CMP and ST expressions but are
// not tags.
var exprKeywords = map[string]bool{
	"AND": true, "OR": true, "XOR": true, "NOT": true, "MOD": true, "ABS": true, "SQR": true, "SQRT": true,
	"SIN": true, "COS": true, "TAN": true, "ASN": true, "ACS": true, "ATN": true, "LN": true, "LOG": true,
	"DEG": true, "RAD": true, "TRN": true, "TRUNC": true, "FRD": true, "TOD": true, "IF": true, "THEN": true,
	"ELSE": true, "ELSIF": true, "END_IF": true, "CASE": true, "OF": true, "END_CASE": true, "FOR": true,
	"TO": true, "BY": true, "DO": true, "END_FOR": true, "WHILE": true, "END_WHILE": true, "REPEAT": true,
	"UNTIL": true, "END_REPEAT": true, "EXIT": true, "RETURN": true, "TRUE": true, "FALSE": true,
}

// IsLiteral reports whether an operand is a numeric or string literal.
func IsLiteral(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" || s == "?" {
		return true
	}
	if s[0] == '\'' || s[0] == '"' {
		return true
	}
	return reNumeric.MatchString(s)
}

// ExprTags returns the tag references in an expression (a CPT/CMP operand
// or a line of structured text).
func ExprTags(expr string) []string {
	// drop string literals and comments
	expr = stripSTComments(expr)
	var out []string
	seen := map[string]bool{}
	for _, loc := range reIdent.FindAllStringIndex(expr, -1) {
		m := expr[loc[0]:loc[1]]
		// skip function names: identifier immediately followed by "("
		rest := strings.TrimLeft(expr[loc[1]:], " ")
		if strings.HasPrefix(rest, "(") && !strings.ContainsAny(m, ".[") {
			continue
		}
		if exprKeywords[strings.ToUpper(m)] {
			continue
		}
		if loc[0] > 0 && (expr[loc[0]-1] == '#' || (expr[loc[0]-1] >= '0' && expr[loc[0]-1] <= '9')) {
			continue // part of a number like 16#FF or 1.5e3
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
	}
	return out
}

func stripSTComments(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case strings.HasPrefix(s[i:], "//"):
			return b.String()
		case s[i] == '\'' || s[i] == '"':
			q := s[i]
			j := strings.IndexByte(s[i+1:], q)
			if j < 0 {
				return b.String()
			}
			i += j + 1
			b.WriteByte(' ')
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// OperandTags returns the tags an operand refers to: the operand itself for
// a plain reference, the identifiers in it for an expression, nothing for a
// literal.
func OperandTags(op string) []string {
	op = strings.TrimSpace(op)
	if IsLiteral(op) {
		return nil
	}
	if loc := reIdent.FindStringIndex(op); loc != nil && loc[0] == 0 && loc[1] == len(op) {
		return []string{op}
	}
	return ExprTags(op)
}

// Location identifies a place in the logic.
type Location struct {
	Program string `json:"program,omitempty"`
	AOI     string `json:"aoi,omitempty"`
	Routine string `json:"routine"`
	Rung    *int   `json:"rung,omitempty"`
	Line    *int   `json:"line,omitempty"`
	Sheet   *int   `json:"sheet,omitempty"` // FBD
}

func (l Location) String() string {
	owner := l.Program
	if l.AOI != "" {
		owner = "AOI " + l.AOI
	}
	switch {
	case l.Rung != nil:
		return fmt.Sprintf("%s/%s rung %d", owner, l.Routine, *l.Rung)
	case l.Line != nil:
		return fmt.Sprintf("%s/%s line %d", owner, l.Routine, *l.Line)
	case l.Sheet != nil:
		return fmt.Sprintf("%s/%s sheet %d", owner, l.Routine, *l.Sheet)
	}
	return owner + "/" + l.Routine
}

// Reference is one use of a tag in the logic.
type Reference struct {
	Location
	Instruction string `json:"instruction,omitempty"`
	Operand     string `json:"operand"`
	Access      Access `json:"access"`
	Text        string `json:"text"` // the rung or line
	Comment     string `json:"comment,omitempty"`
}

// RoutineRef pairs a routine with its owner.
type RoutineRef struct {
	Program *Program
	AOI     *AOI
	Routine *Routine
}

// Routines lists every routine in the project, program routines first.
func (p *Project) Routines() []RoutineRef {
	var out []RoutineRef
	for _, pr := range p.Programs {
		for _, r := range pr.Routines {
			out = append(out, RoutineRef{Program: pr, Routine: r})
		}
	}
	for _, a := range p.AOIs {
		for _, r := range a.Routines {
			out = append(out, RoutineRef{AOI: a, Routine: r})
		}
	}
	return out
}

func (rr RoutineRef) loc() Location {
	l := Location{Routine: rr.Routine.Name}
	if rr.Program != nil {
		l.Program = rr.Program.Name
	}
	if rr.AOI != nil {
		l.AOI = rr.AOI.Name
	}
	return l
}

// matchesTag reports whether operand refers to tag (or a member, bit or
// element of it), resolving program scope. tag may itself carry a member
// path; then only operands at or below that path match.
func (p *Project) matchesTag(operand, scope, tag string) bool {
	op := strings.ToLower(strings.TrimSpace(operand))
	want := strings.ToLower(strings.TrimSpace(tag))
	opProg, _ := SplitTagRef(op)
	wantProg, wantBase := SplitTagRef(want)
	// normalise both to "program:x." form or bare
	if opProg == "" && scope != "" {
		// a bare operand in a program resolves to the program tag if one
		// exists, else the controller tag
		_, base := SplitTagRef(op)
		if pr := p.Program(scope); pr != nil && findTag(pr.Tags, base) != nil {
			op = "program:" + strings.ToLower(scope) + "." + op
			opProg = strings.ToLower(scope)
		}
	}
	if wantProg == "" && opProg != "" {
		// asked for a controller tag; program operands don't match
		return false
	}
	_ = wantBase
	if !strings.HasPrefix(op, want) {
		return false
	}
	if len(op) == len(want) {
		return true
	}
	next := op[len(want)]
	return next == '.' || next == '['
}

// FindReferences finds every use of tag in the logic. tag may be a base
// name ("Motor"), a member or bit ("Motor.Run", "Bits[0].3"), or a program
// tag ("Program:Main.Step"). Only uses at or below the given path match.
func (p *Project) FindReferences(tag string) []Reference {
	var out []Reference
	for _, rr := range p.Routines() {
		scope := ""
		if rr.Program != nil {
			scope = rr.Program.Name
		}
		r := rr.Routine
		for i := range r.Rungs {
			rung := r.Rungs[i]
			series, err := ParseRung(rung.Text)
			if err != nil {
				// fall back to a plain text match
				for _, t := range ExprTags(rung.Text) {
					if p.matchesTag(t, scope, tag) {
						l := rr.loc()
						n := rung.Number
						l.Rung = &n
						out = append(out, Reference{Location: l, Operand: t, Access: Unknown, Text: rung.Text, Comment: rung.Comment})
					}
				}
				continue
			}
			Walk(series, func(e *Element) {
				for ai, a := range e.Args {
					for _, t := range OperandTags(a) {
						if !p.matchesTag(t, scope, tag) {
							continue
						}
						acc := OperandAccess(e.Name, ai)
						if t != strings.TrimSpace(a) {
							acc = Read // identifier inside an expression
						}
						l := rr.loc()
						n := rung.Number
						l.Rung = &n
						out = append(out, Reference{Location: l, Instruction: e.Name, Operand: a, Access: acc, Text: rung.Text, Comment: rung.Comment})
					}
				}
			})
		}
		for i, line := range r.Lines {
			for _, t := range ExprTags(line) {
				if !p.matchesTag(t, scope, tag) {
					continue
				}
				l := rr.loc()
				n := i + 1
				l.Line = &n
				out = append(out, Reference{Location: l, Operand: t, Access: stAccess(line, t), Text: line})
			}
		}
		out = append(out, p.fbdReferences(rr, scope, tag)...)
	}
	return out
}

// stAccess guesses whether a structured text line assigns to tag.
func stAccess(line, tag string) Access {
	code := stripSTComments(line)
	i := strings.Index(code, ":=")
	if i < 0 {
		// function block call like TONR(timer) or a condition
		if strings.Contains(code, "("+tag) {
			return Unknown
		}
		return Read
	}
	lhs := strings.TrimSpace(code[:i])
	if j := strings.LastIndexAny(lhs, " \t;"); j >= 0 {
		lhs = strings.TrimSpace(lhs[j+1:])
	}
	if strings.EqualFold(lhs, tag) || strings.HasPrefix(strings.ToLower(lhs), strings.ToLower(tag)+".") || strings.HasPrefix(strings.ToLower(lhs), strings.ToLower(tag)+"[") {
		return Write
	}
	return Read
}

// SearchLogic returns rungs and ST lines matching re.
func (p *Project) SearchLogic(re *regexp.Regexp) []Reference {
	var out []Reference
	for _, rr := range p.Routines() {
		for _, rung := range rr.Routine.Rungs {
			if re.MatchString(rung.Text) || (rung.Comment != "" && re.MatchString(rung.Comment)) {
				l := rr.loc()
				n := rung.Number
				l.Rung = &n
				out = append(out, Reference{Location: l, Text: rung.Text, Comment: rung.Comment})
			}
		}
		for i, line := range rr.Routine.Lines {
			if re.MatchString(line) {
				l := rr.loc()
				n := i + 1
				l.Line = &n
				out = append(out, Reference{Location: l, Text: line})
			}
		}
		out = append(out, fbdSearch(rr, re.MatchString)...)
	}
	return out
}

// QualifyOperand turns an operand used in a program's logic into the name a
// client must read: program tags get a "Program:Name." prefix.
func (p *Project) QualifyOperand(op, scope string) string {
	op = strings.TrimSpace(op)
	prog, base := SplitTagRef(op)
	if prog != "" || scope == "" {
		return op
	}
	if pr := p.Program(scope); pr != nil && findTag(pr.Tags, base) != nil {
		return "Program:" + pr.Name + "." + op
	}
	return op
}

// ParseNumber parses a Logix numeric literal (decimal, float, 16#, 8#, 2#).
func ParseNumber(s string) (float64, bool) {
	s = strings.ReplaceAll(strings.TrimSpace(s), "_", "")
	if i := strings.IndexByte(s, '#'); i > 0 {
		base, err := strconv.Atoi(s[:i])
		if err != nil {
			return 0, false
		}
		v, err := strconv.ParseInt(s[i+1:], base, 64)
		if err != nil {
			return 0, false
		}
		return float64(v), true
	}
	v, err := strconv.ParseFloat(s, 64)
	return v, err == nil
}
