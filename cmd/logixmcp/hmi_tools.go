package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// hmi carries out control writes, one at a time, and records each one.
type hmi struct {
	cf  *controlFile
	plc *plc
	log *slog.Logger

	mu      sync.Mutex // one write (or pulse) at a time; guards logFile
	logFile *os.File   // optional JSON lines record of every write
}

// writeRecord is one write, as reported to the agent and logged.
type writeRecord struct {
	Time    time.Time `json:"time"`
	Kind    string    `json:"kind"`
	Control string    `json:"control"`
	Tag     string    `json:"tag"`
	Reason  string    `json:"reason"`
	Before  any       `json:"before"`
	Written any       `json:"written,omitempty"`
	After   any       `json:"after,omitempty"`
	OK      bool      `json:"ok"`
	Note    string    `json:"note,omitempty"`
	Error   string    `json:"error,omitempty"`
}

func (h *hmi) record(r *writeRecord) {
	attrs := []any{"kind", r.Kind, "control", r.Control, "tag", r.Tag, "before", r.Before, "written", r.Written, "after", r.After, "ok", r.OK, "reason", r.Reason}
	if r.Error != "" {
		attrs = append(attrs, "err", r.Error)
	}
	h.log.Info("hmi write", attrs...)
	if h.logFile != nil {
		b, _ := json.Marshal(r)
		if _, err := h.logFile.Write(append(b, '\n')); err != nil {
			h.log.Error("hmi write log", "err", err)
		}
	}
}

func checkReason(r string) (string, error) {
	r = strings.TrimSpace(r)
	if r == "" {
		return "", fmt.Errorf("reason is required: say why this write is being made (it is logged)")
	}
	if len(r) > 500 {
		r = r[:500]
	}
	return r, nil
}

// readBack reads a tag after a write. ok is false when it doesn't hold the
// value written.
func (h *hmi) readBack(ctx context.Context, r *writeRecord, tag string, want any) {
	v, err := h.plc.readTyped(context.WithoutCancel(ctx), tag)
	if err != nil {
		r.Note = "written, but reading it back failed: " + err.Error()
		return
	}
	r.After = jsonValue(v)
	a, ok1 := toNumber(v)
	b, ok2 := toNumber(want)
	if ok1 && ok2 && a != b {
		r.Note = "the tag doesn't hold the value written: the logic (or another HMI) is writing it too; " +
			"find_tag_references with access=write shows where"
	}
}

func (a *app) registerHMITools(s *mcpServer, h *hmi) {
	var buttons, knobs, selectors []string
	for _, b := range h.cf.Buttons {
		buttons = append(buttons, b.Name)
	}
	for _, k := range h.cf.Knobs {
		knobs = append(knobs, k.Name)
	}
	for _, sl := range h.cf.Selectors {
		selectors = append(selectors, sl.Name)
	}
	reason := str("Why this write is being made, e.g. what the user asked for. Logged with the write.")

	s.add(&Tool{
		Name:  "list_controls",
		Title: "List HMI controls",
		Description: "List the HMI controls this server may operate (buttons, knobs and selectors from its control file): " +
			"each one's tag, what it does, its allowed values, and its current value. These are the only writes " +
			"possible; the logic still decides what a write does, so read the rungs that use the tag first.",
		InputSchema: obj(map[string]any{}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			if err := bind(args, &struct{}{}); err != nil {
				return nil, err
			}
			var names []string
			for _, c := range h.cf.all() {
				names = append(names, c.Tag)
			}
			cur := map[string]readResult{}
			if h.plc.configured() {
				var err error
				if cur, err = h.plc.read(ctx, names); err != nil {
					return nil, err
				}
			}
			value := func(tag string) any {
				r, ok := cur[tag]
				switch {
				case !ok:
					return nil
				case r.Error != "":
					return "error: " + r.Error
				}
				return r.Value
			}
			type entry struct {
				Name        string          `json:"name"`
				Tag         string          `json:"tag"`
				Description string          `json:"description,omitempty"`
				Action      string          `json:"action,omitempty"`
				Value       *bool           `json:"value,omitempty"`
				PulseMS     int             `json:"pulse_ms,omitempty"`
				Min         *float64        `json:"min,omitempty"`
				Max         *float64        `json:"max,omitempty"`
				MaxStep     float64         `json:"max_step,omitempty"`
				Units       string          `json:"units,omitempty"`
				Values      []selectorValue `json:"values,omitempty"`
				Current     any             `json:"current_value,omitempty"`
			}
			out := map[string][]entry{}
			for _, b := range h.cf.Buttons {
				e := entry{Name: b.Name, Tag: b.Tag, Description: b.Description, Action: b.Action, Value: b.Value, Current: value(b.Tag)}
				if b.Action == "pulse" {
					e.PulseMS = int(b.pulse().Milliseconds())
				} else if b.Value == nil {
					t := true
					e.Value = &t
				}
				out["buttons"] = append(out["buttons"], e)
			}
			for _, k := range h.cf.Knobs {
				out["knobs"] = append(out["knobs"], entry{Name: k.Name, Tag: k.Tag, Description: k.Description, Min: k.Min, Max: k.Max, MaxStep: k.MaxStep, Units: k.Units, Current: value(k.Tag)})
			}
			for _, sl := range h.cf.Selectors {
				out["selectors"] = append(out["selectors"], entry{Name: sl.Name, Tag: sl.Tag, Description: sl.Description, Values: sl.Values, Current: value(sl.Tag)})
			}
			return out, nil
		},
	})

	if len(buttons) > 0 {
		s.addWrite(&Tool{
			Name:  "press_button",
			Title: "Press an HMI button (writes to the PLC)",
			Description: "Operate an HMI button from the control file: a \"set\" button writes its fixed BOOL value; a " +
				"\"pulse\" button writes TRUE, holds it for pulse_ms, then writes FALSE, like a momentary pushbutton. " +
				"This changes the running machine: only press a button the user asked for or agreed to, after saying " +
				"what it will do. Returns the value before and after.",
			InputSchema: obj(map[string]any{"name": enum("Button to press.", buttons...), "reason": reason}, "name", "reason"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct{ Name, Reason string }
				if err := bind(args, &in); err != nil {
					return nil, err
				}
				b := h.cf.button(in.Name)
				if b == nil {
					return nil, fmt.Errorf("no button %q (buttons: %s)", in.Name, strings.Join(buttons, ", "))
				}
				return h.press(ctx, b, in.Reason)
			},
		})
	}
	if len(knobs) > 0 {
		s.addWrite(&Tool{
			Name:  "set_knob",
			Title: "Set an HMI knob (writes to the PLC)",
			Description: "Set an analog HMI value from the control file, such as a setpoint, to a number within its min and " +
				"max. A knob with max_step can only move that far from its current value in one write; step towards a " +
				"larger change and watch the process in between. This changes the running machine: only set what the " +
				"user asked for or agreed to. Returns the value before and after.",
			InputSchema: obj(map[string]any{"name": enum("Knob to set.", knobs...), "value": num("New value, in the knob's units."), "reason": reason}, "name", "value", "reason"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct {
					Name   string
					Value  *float64
					Reason string
				}
				if err := bind(args, &in); err != nil {
					return nil, err
				}
				k := h.cf.knob(in.Name)
				if k == nil {
					return nil, fmt.Errorf("no knob %q (knobs: %s)", in.Name, strings.Join(knobs, ", "))
				}
				if in.Value == nil {
					return nil, fmt.Errorf("value is required")
				}
				return h.turn(ctx, k, *in.Value, in.Reason)
			},
		})
	}
	if len(selectors) > 0 {
		s.addWrite(&Tool{
			Name:  "set_selector",
			Title: "Set an HMI selector (writes to the PLC)",
			Description: "Switch an HMI selector from the control file, such as a mode, to one of its listed values, given " +
				"by label or number. This changes the running machine: only switch what the user asked for or agreed " +
				"to. Returns the value before and after.",
			InputSchema: obj(map[string]any{"name": enum("Selector to set.", selectors...), "value": str("The position's label (e.g. Auto) or its number."), "reason": reason}, "name", "value", "reason"),
			Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
				var in struct{ Name, Value, Reason string }
				if err := bind(args, &in); err != nil {
					return nil, err
				}
				sl := h.cf.selector(in.Name)
				if sl == nil {
					return nil, fmt.Errorf("no selector %q (selectors: %s)", in.Name, strings.Join(selectors, ", "))
				}
				return h.switchTo(ctx, sl, in.Value, in.Reason)
			},
		})
	}
}

func (b *button) pulse() time.Duration {
	if b.PulseMS <= 0 {
		return defaultPulse
	}
	return time.Duration(b.PulseMS) * time.Millisecond
}

// start reads a control's tag before a write and checks its live type.
func (h *hmi) start(ctx context.Context, kind string, c *controlCommon, reason string, check func(any) error) (*writeRecord, any, error) {
	r := &writeRecord{Time: time.Now(), Kind: kind, Control: c.Name, Tag: c.Tag}
	var err error
	if r.Reason, err = checkReason(reason); err != nil {
		return nil, nil, err
	}
	if !h.plc.configured() {
		return nil, nil, fmt.Errorf("no PLC configured: start logixmcp with -plc <address>")
	}
	cur, err := h.plc.readTyped(ctx, c.Tag)
	if err != nil {
		return nil, nil, fmt.Errorf("read %s before writing: %w", c.Tag, err)
	}
	r.Before = jsonValue(cur)
	if err := check(cur); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", c.Tag, err)
	}
	return r, cur, nil
}

// finish logs a write and returns it, or its error.
func (h *hmi) finish(r *writeRecord, err error) (any, error) {
	if err != nil {
		r.Error = err.Error()
	}
	r.OK = err == nil && r.Note == ""
	h.record(r)
	if err != nil {
		return nil, fmt.Errorf("write to %s failed: %w (value before: %v)", r.Tag, err, r.Before)
	}
	return r, nil
}

func (h *hmi) press(ctx context.Context, b *button, reason string) (any, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r, _, err := h.start(ctx, "button", &b.controlCommon, reason, func(v any) error {
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("live value is %T, not a BOOL", v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if b.Action == "set" {
		v := true
		if b.Value != nil {
			v = *b.Value
		}
		r.Written = v
		if err := h.plc.write(ctx, b.Tag, v); err != nil {
			return h.finish(r, err)
		}
		h.readBack(ctx, r, b.Tag, v)
		return h.finish(r, nil)
	}
	// pulse: once TRUE is written, FALSE must follow whatever happens to
	// the request
	r.Written = fmt.Sprintf("TRUE for %v, then FALSE", b.pulse())
	if err := h.plc.write(ctx, b.Tag, true); err != nil {
		return h.finish(r, err)
	}
	time.Sleep(b.pulse())
	if err := h.plc.write(context.WithoutCancel(ctx), b.Tag, false); err != nil {
		return h.finish(r, fmt.Errorf("TRUE was written but writing FALSE after the pulse failed, so the button may still be pressed: %w", err))
	}
	h.readBack(ctx, r, b.Tag, false)
	if r.Note != "" {
		r.Note = "after the pulse " + r.Note + " (a PLC that clears the bit itself also shows this)"
	}
	return h.finish(r, nil)
}

func (h *hmi) turn(ctx context.Context, k *knob, v float64, reason string) (any, error) {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < *k.Min || v > *k.Max {
		return nil, fmt.Errorf("%v is outside %s's range %v to %v %s", v, k.Name, *k.Min, *k.Max, k.Units)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out any
	r, _, err := h.start(ctx, "knob", &k.controlCommon, reason, func(cur any) error {
		c, ok := toNumber(cur)
		if _, isBool := cur.(bool); !ok || isBool {
			return fmt.Errorf("live value is %T, not a number", cur)
		}
		if k.MaxStep > 0 && math.Abs(v-c) > k.MaxStep {
			return fmt.Errorf("moving from %v to %v is more than max_step %v; step towards it instead", c, v, k.MaxStep)
		}
		var err error
		out, err = convertFor(cur, v)
		return err
	})
	if err != nil {
		return nil, err
	}
	r.Written = jsonValue(out)
	if err := h.plc.write(ctx, k.Tag, out); err != nil {
		return h.finish(r, err)
	}
	h.readBack(ctx, r, k.Tag, out)
	return h.finish(r, nil)
}

func (h *hmi) switchTo(ctx context.Context, sl *selector, want, reason string) (any, error) {
	pos, ok := sl.position(want)
	if !ok {
		var opts []string
		for _, v := range sl.Values {
			opts = append(opts, fmt.Sprintf("%d=%s", v.Value, v.Label))
		}
		return nil, fmt.Errorf("%q isn't a position of %s (%s)", want, sl.Name, strings.Join(opts, ", "))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var out any
	r, _, err := h.start(ctx, "selector", &sl.controlCommon, reason, func(cur any) error {
		if _, isBool := cur.(bool); isBool {
			return fmt.Errorf("live value is a BOOL, not an integer")
		}
		var err error
		out, err = convertFor(cur, float64(pos.Value))
		return err
	})
	if err != nil {
		return nil, err
	}
	r.Written = fmt.Sprintf("%d (%s)", pos.Value, pos.Label)
	if err := h.plc.write(ctx, sl.Tag, out); err != nil {
		return h.finish(r, err)
	}
	h.readBack(ctx, r, sl.Tag, out)
	return h.finish(r, nil)
}

func (sl *selector) position(s string) (selectorValue, bool) {
	s = strings.TrimSpace(s)
	for _, v := range sl.Values {
		if strings.EqualFold(v.Label, s) {
			return v, true
		}
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		for _, v := range sl.Values {
			if v.Value == n {
				return v, true
			}
		}
	}
	return selectorValue{}, false
}

func (cf *controlFile) all() []*controlCommon {
	var out []*controlCommon
	for _, b := range cf.Buttons {
		out = append(out, &b.controlCommon)
	}
	for _, k := range cf.Knobs {
		out = append(out, &k.controlCommon)
	}
	for _, s := range cf.Selectors {
		out = append(out, &s.controlCommon)
	}
	return out
}

func (cf *controlFile) button(name string) *button {
	for _, b := range cf.Buttons {
		if b.Name == name {
			return b
		}
	}
	return nil
}

func (cf *controlFile) knob(name string) *knob {
	for _, k := range cf.Knobs {
		if k.Name == name {
			return k
		}
	}
	return nil
}

func (cf *controlFile) selector(name string) *selector {
	for _, s := range cf.Selectors {
		if s.Name == name {
			return s
		}
	}
	return nil
}
