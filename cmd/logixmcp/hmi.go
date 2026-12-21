package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/danomagnum/gologix/project"
)

// HMI controls are the only writes this server can make: a fixed list of
// buttons, knobs and selectors loaded from a JSON file given with -hmi. The
// agent names a control; it never gives a tag address, so the file is the
// complete list of what can be written and to what values.

// controlFile is the -hmi JSON file.
type controlFile struct {
	Buttons   []*button   `json:"buttons"`
	Knobs     []*knob     `json:"knobs"`
	Selectors []*selector `json:"selectors"`
}

type controlCommon struct {
	Name        string `json:"name"`
	Tag         string `json:"tag"`
	Description string `json:"description,omitempty"`
}

// button writes a BOOL: a fixed value ("set"), or true then false after
// pulse_ms ("pulse", a momentary pushbutton).
type button struct {
	controlCommon
	Action  string `json:"action"`
	Value   *bool  `json:"value,omitempty"`    // set: the value written, default true
	PulseMS int    `json:"pulse_ms,omitempty"` // pulse: how long it is held, default 500
}

// knob writes a number within [Min, Max], moving at most MaxStep from the
// current value in one write when MaxStep is set.
type knob struct {
	controlCommon
	Min     *float64 `json:"min"`
	Max     *float64 `json:"max"`
	MaxStep float64  `json:"max_step,omitempty"`
	Units   string   `json:"units,omitempty"`
}

// selector writes one of a list of integer values, each with a label.
type selector struct {
	controlCommon
	Values []selectorValue `json:"values"`
}

type selectorValue struct {
	Value int64  `json:"value"`
	Label string `json:"label"`
}

const (
	defaultPulse = 500 * time.Millisecond
	maxPulse     = 10 * time.Second
)

var controlName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)

// loadControls reads and checks a control file. With a project, every tag
// must exist, be writable and have a fitting type.
func loadControls(path string, p *project.Project) (*controlFile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var cf controlFile
	if err := dec.Decode(&cf); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if errs := cf.check(p); len(errs) > 0 {
		return nil, fmt.Errorf("%s:\n  %s", path, strings.Join(errs, "\n  "))
	}
	return &cf, nil
}

func (cf *controlFile) count() int { return len(cf.Buttons) + len(cf.Knobs) + len(cf.Selectors) }

// check returns every problem with the file.
func (cf *controlFile) check(p *project.Project) []string {
	var errs []string
	bad := func(kind, name, f string, args ...any) {
		errs = append(errs, fmt.Sprintf("%s %q: %s", kind, name, fmt.Sprintf(f, args...)))
	}
	if cf.count() == 0 {
		errs = append(errs, "no buttons, knobs or selectors")
	}
	names := map[string]string{}
	common := func(kind string, c *controlCommon, types func(string) bool, want string) {
		if !controlName.MatchString(c.Name) {
			bad(kind, c.Name, "name must be lower case letters, digits and _, starting with a letter")
		}
		if other, dup := names[c.Name]; dup {
			bad(kind, c.Name, "name already used by a %s", other)
		}
		names[c.Name] = kind
		c.Tag = strings.TrimSpace(c.Tag)
		if c.Tag == "" {
			bad(kind, c.Name, "no tag")
			return
		}
		if err := writableTag(c.Tag, p, types, want); err != nil {
			bad(kind, c.Name, "%v", err)
		}
	}
	for _, b := range cf.Buttons {
		common("button", &b.controlCommon, isBoolType, "BOOL")
		switch b.Action {
		case "set":
			if b.PulseMS != 0 {
				bad("button", b.Name, "pulse_ms only applies to action pulse")
			}
		case "pulse":
			if b.Value != nil {
				bad("button", b.Name, "value only applies to action set (a pulse writes true then false)")
			}
			if d := time.Duration(b.PulseMS) * time.Millisecond; b.PulseMS < 0 || d > maxPulse {
				bad("button", b.Name, "pulse_ms must be between 1 and %d", maxPulse.Milliseconds())
			}
		default:
			bad("button", b.Name, `action must be "set" or "pulse"`)
		}
	}
	for _, k := range cf.Knobs {
		common("knob", &k.controlCommon, isNumericType, "a number")
		switch {
		case k.Min == nil || k.Max == nil:
			bad("knob", k.Name, "min and max are required")
		case !(*k.Min < *k.Max):
			bad("knob", k.Name, "min must be below max")
		}
		if k.MaxStep < 0 {
			bad("knob", k.Name, "max_step can't be negative")
		}
	}
	for _, s := range cf.Selectors {
		common("selector", &s.controlCommon, isIntegerType, "an integer")
		if len(s.Values) < 2 {
			bad("selector", s.Name, "needs at least two values")
		}
		seenV, seenL := map[int64]bool{}, map[string]bool{}
		for _, v := range s.Values {
			l := strings.ToLower(strings.TrimSpace(v.Label))
			if l == "" {
				bad("selector", s.Name, "value %d has no label", v.Value)
			}
			if seenV[v.Value] || seenL[l] {
				bad("selector", s.Name, "value %d / label %q repeated", v.Value, v.Label)
			}
			seenV[v.Value], seenL[l] = true, true
		}
	}
	return errs
}

func isBoolType(t string) bool { return t == "BOOL" || t == "BIT" }

func isIntegerType(t string) bool {
	switch t {
	case "SINT", "INT", "DINT", "LINT", "USINT", "UINT", "UDINT", "ULINT":
		return true
	}
	return false
}

func isNumericType(t string) bool { return isIntegerType(t) || t == "REAL" || t == "LREAL" }

// ioTag reports whether ref addresses module I/O data (Local:1:O.Data,
// Drive:O.Speed), which controls may not write: writes go to the tags the
// logic reads, so they still pass through the program's interlocks.
func ioTag(ref string) bool {
	prog, base := project.SplitTagRef(ref)
	return prog == "" && strings.Contains(base, ":")
}

// writableTag checks a control's tag against the rules, and against the
// project when one is loaded.
func writableTag(ref string, p *project.Project, types func(string) bool, want string) error {
	if ioTag(ref) {
		return fmt.Errorf("%s is module I/O; point the control at the tag the logic reads instead", ref)
	}
	if p == nil {
		return nil
	}
	orig := p.FindTag(ref, "")
	if orig == nil {
		return fmt.Errorf("tag %s isn't in the project", ref)
	}
	// follow aliases to what is really written
	t := orig
	for i := 0; t.AliasFor != "" && i < 8; i++ {
		if ioTag(t.AliasFor) {
			return fmt.Errorf("%s is an alias for module I/O %s", ref, t.AliasFor)
		}
		next := p.FindTag(t.AliasFor, t.Scope)
		if next == nil {
			break
		}
		t = next
	}
	if t.Constant {
		return fmt.Errorf("%s is a constant", t.FullName())
	}
	if t.TagType == "Consumed" {
		return fmt.Errorf("%s is a consumed tag; its producer would overwrite the write", t.FullName())
	}
	if t.ExternalAccess == "Read Only" || t.ExternalAccess == "None" {
		return fmt.Errorf("%s has external access %s", t.FullName(), t.ExternalAccess)
	}
	// the type can only be checked when the control names a whole,
	// non-alias, non-array tag; members, bits and aliases are checked
	// against the live value when written
	if strings.EqualFold(refAfterProgram(ref), orig.Name) && orig.AliasFor == "" && orig.Dimensions == "" {
		if !types(strings.ToUpper(orig.DataType)) {
			return fmt.Errorf("%s is %s, want %s", ref, orig.DataType, want)
		}
	}
	return nil
}

// refAfterProgram drops a "Program:Name." prefix.
func refAfterProgram(ref string) string {
	if strings.HasPrefix(strings.ToLower(ref), "program:") {
		if i := strings.Index(ref, "."); i >= 0 {
			return ref[i+1:]
		}
	}
	return ref
}

// convertFor converts v to the Go type of current, the tag's live value, so
// it is written with the tag's own CIP type.
func convertFor(current any, v float64) (any, error) {
	integral := v == math.Trunc(v)
	in := func(lo, hi float64) error {
		if !integral {
			return fmt.Errorf("%v isn't a whole number, and the tag is an integer", v)
		}
		if v < lo || v > hi {
			return fmt.Errorf("%v is out of range for the tag's type", v)
		}
		return nil
	}
	switch current.(type) {
	case bool:
		return v != 0, nil
	case int8:
		return int8(v), in(math.MinInt8, math.MaxInt8)
	case int16:
		return int16(v), in(math.MinInt16, math.MaxInt16)
	case int32:
		return int32(v), in(math.MinInt32, math.MaxInt32)
	case int64:
		return int64(v), in(math.MinInt64, math.MaxInt64)
	case uint8:
		return uint8(v), in(0, math.MaxUint8)
	case uint16:
		return uint16(v), in(0, math.MaxUint16)
	case uint32:
		return uint32(v), in(0, math.MaxUint32)
	case uint64:
		return uint64(v), in(0, math.MaxUint64)
	case float32:
		return float32(v), nil
	case float64:
		return v, nil
	}
	return nil, fmt.Errorf("the tag's live value is %T, not a BOOL or number", current)
}

func toNumber(v any) (float64, bool) {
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
	case uint8:
		return float64(x), true
	case uint16:
		return float64(x), true
	case uint32:
		return float64(x), true
	case uint64:
		return float64(x), true
	case float32:
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}
