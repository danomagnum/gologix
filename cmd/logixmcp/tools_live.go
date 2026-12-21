package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/danomagnum/gologix/canned"
	"github.com/danomagnum/gologix/client"
	"github.com/danomagnum/gologix/project"
)

func (a *app) registerLiveTools(s *mcpServer) {
	s.add(&Tool{
		Name:  "plc_status",
		Title: "Controller status",
		Description: "Read the live controller's identity and health: product, firmware revision, status word " +
			"(major/minor fault bits, I/O connection state), the major/minor fault summary with the last major " +
			"faults and their descriptions, and whether I/O forces are installed. Check this first when a machine " +
			"has stopped.",
		InputSchema: obj(map[string]any{}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			out := map[string]any{}
			err := a.plc.with(func(c *client.Client) error {
				id, err := c.ListIdentityWithContext(ctx)
				if err != nil {
					out["identity_error"] = err.Error()
				} else {
					out["identity"] = map[string]any{
						"product_name":  strings.TrimRight(id.ProductName, "\x00"),
						"vendor":        fmt.Sprint(id.Vendor),
						"product_code":  id.ProductCode,
						"revision":      fmt.Sprintf("%d.%d", id.Revision&0xFF, id.Revision>>8),
						"serial_number": fmt.Sprintf("%08X", id.SerialNumber),
						"status_word":   fmt.Sprintf("0x%04X", id.Status),
						"status":        decodeIdentityStatus(id.Status),
					}
				}
				f, err := canned.GetFaults(c)
				if err != nil {
					out["faults_error"] = err.Error()
				} else {
					out["faults"] = faultSummary(f)
				}
				forces, err := canned.GetForces(c)
				if err != nil {
					out["forces_error"] = err.Error()
				} else {
					out["forces"] = map[string]any{"raw": uint16(forces), "enabled": forces&1 != 0, "installed": forces&2 != 0}
				}
				return nil
			})
			return out, err
		},
	})

	s.add(&Tool{
		Name:  "read_tags",
		Title: "Read live tag values",
		Description: "Read current values from the controller. Accepts tags, members, array elements and bits " +
			"(\"Motor.Run\", \"Data[4]\", \"Status.3\", \"Program:Main.Step\", \"Local:1:I.Data.0\"). With a project " +
			"loaded, a structure or array is expanded into its members/elements (up to 200 values); a bare program " +
			"tag name can be resolved with scope. Read-only.",
		InputSchema: obj(map[string]any{
			"tags":  strList("Tag references to read."),
			"scope": str("Program to resolve bare tag names in."),
		}, "tags"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Tags  []string
				Scope string
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			if len(in.Tags) == 0 {
				return nil, fmt.Errorf("tags is empty")
			}
			proj := a.projectOrNil()
			var names []string
			for _, t := range in.Tags {
				q := t
				if proj != nil {
					q = proj.QualifyOperand(t, in.Scope)
				}
				names = append(names, expand(proj, q, in.Scope)...)
			}
			if len(names) > 500 {
				return nil, fmt.Errorf("that is %d values; ask for fewer tags or specific members", len(names))
			}
			res, err := a.plc.read(ctx, names)
			if err != nil {
				return nil, err
			}
			ordered := make([]map[string]any, 0, len(names))
			for _, n := range dedupe(names) {
				r := res[n]
				row := map[string]any{"tag": n}
				if r.Error != "" {
					row["error"] = r.Error
				} else {
					row["value"] = r.Value
				}
				ordered = append(ordered, row)
			}
			return map[string]any{"read_at": time.Now().Format(time.RFC3339Nano), "values": ordered}, nil
		},
	})

	s.add(&Tool{
		Name:  "evaluate_rung",
		Title: "Evaluate rung live",
		Description: "Read the live value of every operand in a ladder rung and work out power flow: each " +
			"condition is marked TRUE/FALSE, outputs show whether power reaches them, and conditions that are " +
			"false while power reaches them are listed as blocking. This answers \"which contact is stopping this " +
			"output\". Give program/routine/rung from the project, or raw rung text with a scope. Timer and counter " +
			"operands also show PRE/ACC/DN. A snapshot: fast-changing bits and one-shots may differ scan to scan.",
		InputSchema: obj(map[string]any{
			"program": str("Program name."),
			"routine": str("Routine name (default: main routine)."),
			"rung":    integer("Rung number."),
			"text":    str("Rung text to evaluate instead of a project rung, e.g. XIC(a)OTE(b);"),
		}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Program, Routine, Text string
				Rung                   *int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			text, comment := in.Text, ""
			if text == "" {
				p, err := a.project()
				if err != nil {
					return nil, err
				}
				r, _, err := findRoutine(p, in.Program, "", in.Routine)
				if err != nil {
					return nil, err
				}
				if in.Rung == nil {
					return nil, fmt.Errorf("rung is required")
				}
				rung, ok := rungByNumber(r, *in.Rung)
				if !ok {
					return nil, fmt.Errorf("routine %s has %d rungs", r.Name, len(r.Rungs))
				}
				text, comment = rung.Text, rung.Comment
			}
			res, err := a.evalRung(ctx, text, in.Program)
			if err != nil {
				return nil, err
			}
			out := map[string]any{"evaluation": res}
			if comment != "" {
				out["rung_comment"] = comment
			}
			return out, nil
		},
	})

	s.add(&Tool{
		Name:  "evaluate_fbd",
		Title: "Read a function block diagram live",
		Description: "Read a function block diagram routine's wires and blocks against live values: each wire's " +
			"source and destination value, and each block's EnableIn/EnableOut. Use it to follow a signal through " +
			"FBD logic (e.g. which input is holding a BAND false, or what a PIDE is being fed). A wire whose ends " +
			"differ usually means the block hasn't run since (EnableIn false, routine not scanned) or the " +
			"destination is also written elsewhere.",
		InputSchema: obj(map[string]any{
			"program": str("Program name."),
			"routine": str("FBD routine name."),
			"sheet":   integer("Only this sheet (default: all)."),
		}, "program", "routine"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Program, Routine string
				Sheet            *int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			r, _, err := findRoutine(p, in.Program, "", in.Routine)
			if err != nil {
				return nil, err
			}
			if len(r.Sheets) == 0 {
				return nil, fmt.Errorf("routine %s has no FBD sheets (type %s)", r.Name, r.Type)
			}
			var wires []sheetWire
			type block struct {
				Sheet     int    `json:"sheet"`
				Type      string `json:"type"`
				Operand   string `json:"operand"`
				EnableIn  any    `json:"enable_in,omitempty"`
				EnableOut any    `json:"enable_out,omitempty"`
			}
			var blocks []block
			var names []string
			for _, sh := range r.Sheets {
				if in.Sheet != nil && sh.Number != *in.Sheet {
					continue
				}
				for _, w := range sh.Wires {
					wires = append(wires, sheetWire{sh.Number, w})
				}
				for _, e := range sh.Elements {
					if e.Kind != "IRef" && e.Kind != "ORef" && project.IsTagOperand(e.Operand) {
						blocks = append(blocks, block{Sheet: sh.Number, Type: e.Type, Operand: e.Operand})
						q := p.QualifyOperand(e.Operand, in.Program)
						names = append(names, q+".EnableIn", q+".EnableOut")
					}
				}
			}
			if len(wires) == 0 && len(blocks) == 0 {
				return nil, fmt.Errorf("no wires or blocks on that sheet")
			}
			if len(wires) > 300 {
				wires = wires[:300]
			}
			live, err := a.liveWires(ctx, p, wires, in.Program, names)
			if err != nil {
				return nil, err
			}
			for i := range blocks {
				q := p.QualifyOperand(blocks[i].Operand, in.Program)
				blocks[i].EnableIn = live.extra[q+".EnableIn"]
				blocks[i].EnableOut = live.extra[q+".EnableOut"]
			}
			out := map[string]any{"routine": r.Name, "wires": live.wires}
			if len(blocks) > 0 {
				out["blocks"] = blocks
			}
			return out, nil
		},
	})

	s.add(&Tool{
		Name:  "trace_tag",
		Title: "Trace why a tag has its value",
		Description: "Explain a tag's current value: read it live, find every rung and ST line in the project that " +
			"writes it, and evaluate each writing rung against live values, showing which conditions are blocking. " +
			"Start here for \"why isn't the motor running\": trace the output or run command, then trace the " +
			"blocking conditions in turn (permissives, faults, interlocks) until you reach a root cause such as an " +
			"input, a fault bit, or an operator command.",
		InputSchema: obj(map[string]any{
			"tag":   str("Tag reference, e.g. Conveyor.Run or Program:Main.Motor_Start."),
			"scope": str("Program to resolve a bare tag name in."),
			"limit": integer("Maximum writing locations to evaluate (default 10)."),
		}, "tag"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Tag, Scope string
				Limit      int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			tag := p.QualifyOperand(in.Tag, in.Scope)
			limit := in.Limit
			if limit <= 0 {
				limit = 10
			}
			out := map[string]any{"tag": tag}
			if def := p.FindTag(tag, in.Scope); def != nil {
				out["definition"] = def
				if def.AliasFor != "" {
					out["note"] = "this is an alias; writers of " + def.AliasFor + " also change it — trace that too"
				}
			}
			cur, err := a.plc.read(ctx, []string{tag})
			if err != nil {
				return nil, err
			}
			out["current_value"] = cur[tag]

			writers := filterRefs(p.FindReferences(tag), "write")
			if len(writers) == 0 {
				out["writers"] = "nothing in the logic writes this tag; it is set by I/O, HMI/SCADA, a MSG/produced-consumed connection, a COP/FLL/file instruction over a parent tag, or not at all"
				return out, nil
			}
			type writer struct {
				Location    string              `json:"location"`
				Instruction string              `json:"instruction,omitempty"`
				Comment     string              `json:"rung_comment,omitempty"`
				Evaluation  *project.EvalResult `json:"evaluation,omitempty"`
				Wire        *liveWire           `json:"fbd_wire,omitempty"`
				Line        string              `json:"st_line,omitempty"`
				LineValues  map[string]any      `json:"st_values,omitempty"`
				Error       string              `json:"error,omitempty"`
			}
			var ws []writer
			seen := map[string]bool{}
			for _, r := range writers {
				key := r.Location.String()
				if seen[key] {
					continue
				}
				seen[key] = true
				if len(ws) >= limit {
					break
				}
				w := writer{Location: key, Instruction: r.Instruction, Comment: r.Comment}
				if r.AOI != "" {
					w.Error = "inside an AOI definition; evaluate the calling rung instead"
				} else if r.Sheet != nil {
					w0 := project.ParseFBDWire(r.Text)
					live, err := a.liveWires(ctx, p, []sheetWire{{*r.Sheet, w0}}, r.Program, nil)
					if err != nil {
						w.Error = err.Error()
					} else if len(live.wires) == 1 {
						w.Wire = &live.wires[0]
					}
				} else if r.Rung != nil {
					ev, err := a.evalRung(ctx, r.Text, r.Program)
					if err != nil {
						w.Error = err.Error()
					}
					w.Evaluation = ev
				} else {
					w.Line = r.Text
					var names []string
					for _, t := range project.ExprTags(r.Text) {
						names = append(names, p.QualifyOperand(t, r.Program))
					}
					vals, err := a.plc.read(ctx, names)
					if err != nil {
						w.Error = err.Error()
					}
					w.LineValues = map[string]any{}
					for k, v := range vals {
						if v.Error != "" {
							w.LineValues[k] = "error: " + v.Error
						} else {
							w.LineValues[k] = v.Value
						}
					}
				}
				ws = append(ws, w)
			}
			out["writers"] = ws
			if len(seen) > len(ws) {
				out["more_writers"] = len(seen) - len(ws)
			}
			return out, nil
		},
	})

	s.add(&Tool{
		Name:  "sample_tags",
		Title: "Sample tags over time",
		Description: "Poll tags repeatedly for a while and summarise each: min/max (and when), mean, first/last, " +
			"number of changes, and a thinned time series. Use for dynamic problems such as a position " +
			"overshooting its setpoint, a value oscillating, a bit chattering, or a timer that never completes. " +
			"Include the setpoint, actual value, and the output/command in the same call so they line up in time. " +
			"Samples are spaced by network reads, not scan synchronous.",
		InputSchema: obj(map[string]any{
			"tags":        strList("Tag references (atomic values; up to 40)."),
			"duration_s":  num("How long to sample, seconds (default 5, max 120)."),
			"interval_ms": integer("Time between samples, ms (default 100, min 20)."),
			"scope":       str("Program to resolve bare tag names in."),
			"max_points":  integer("Maximum series points returned per tag (default 60)."),
		}, "tags"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Tags       []string
				Duration   float64 `json:"duration_s"`
				IntervalMS int     `json:"interval_ms"`
				Scope      string
				MaxPoints  int `json:"max_points"`
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			proj := a.projectOrNil()
			var names []string
			for _, t := range in.Tags {
				if proj != nil {
					t = proj.QualifyOperand(t, in.Scope)
				}
				names = append(names, t)
			}
			names = dedupe(names)
			if len(names) == 0 || len(names) > 40 {
				return nil, fmt.Errorf("give 1 to 40 tags")
			}
			dur := time.Duration(in.Duration * float64(time.Second))
			if dur <= 0 {
				dur = 5 * time.Second
			}
			dur = min(dur, 120*time.Second)
			iv := time.Duration(in.IntervalMS) * time.Millisecond
			if iv <= 0 {
				iv = 100 * time.Millisecond
			}
			iv = max(iv, 20*time.Millisecond)
			maxPts := in.MaxPoints
			if maxPts <= 1 {
				maxPts = 60
			}

			times := map[string][]int64{}
			vals := map[string][]any{}
			errs := map[string]int{}
			lastErr := map[string]string{}
			start := time.Now()
			tick := time.NewTicker(iv)
			defer tick.Stop()
			rounds := 0
			for {
				res, err := a.plc.read(ctx, names)
				if err != nil {
					if rounds == 0 {
						return nil, err
					}
					break
				}
				ms := time.Since(start).Milliseconds()
				for _, n := range names {
					r := res[n]
					if r.Error != "" {
						errs[n]++
						lastErr[n] = r.Error
						continue
					}
					times[n] = append(times[n], ms)
					vals[n] = append(vals[n], r.Value)
				}
				rounds++
				if time.Since(start) >= dur {
					break
				}
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-tick.C:
				}
			}
			stats := map[string]sampleStats{}
			for _, n := range names {
				stats[n] = summarize(times[n], vals[n], errs[n], lastErr[n], maxPts)
			}
			elapsed := time.Since(start)
			return map[string]any{
				"started":          start.Format(time.RFC3339Nano),
				"duration_ms":      elapsed.Milliseconds(),
				"rounds":           rounds,
				"mean_interval_ms": float64(elapsed.Milliseconds()) / float64(max(rounds-1, 1)),
				"tags":             stats,
			}, nil
		},
	})

	s.add(&Tool{
		Name:  "list_plc_tags",
		Title: "List tags in the controller",
		Description: "Browse the tag list stored in the running controller (controller and program scope), with " +
			"types. Use it when no project file is available, or to check that the controller matches the file. " +
			"Filter by substring or glob.",
		InputSchema: obj(map[string]any{
			"filter": str("Substring or glob matched against the tag name."),
			"limit":  integer("Maximum tags to return (default 300)."),
		}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Filter string
				Limit  int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			type row struct {
				Name string `json:"name"`
				Type string `json:"type"`
				Dims string `json:"dims,omitempty"`
			}
			var rows []row
			total := 0
			match := matcher(in.Filter)
			limit := in.Limit
			if limit <= 0 {
				limit = 300
			}
			err := a.plc.with(func(c *client.Client) error {
				if len(c.KnownTags) == 0 {
					if err := c.ListAllTagsWithContext(ctx, 0); err != nil {
						return err
					}
				}
				names := make([]string, 0, len(c.KnownTags))
				for n := range c.KnownTags {
					names = append(names, n)
				}
				sort.Strings(names)
				for _, n := range names {
					kt := c.KnownTags[n]
					if !match(n) {
						continue
					}
					total++
					if len(rows) >= limit {
						continue
					}
					typ := kt.Info.Type.String()
					if kt.UDT != nil {
						typ = kt.UDT.Name
					}
					var d []string
					for _, x := range []uint32{kt.Info.Dimension1, kt.Info.Dimension2, kt.Info.Dimension3} {
						if x != 0 {
							d = append(d, fmt.Sprint(x))
						}
					}
					rows = append(rows, row{kt.Name, typ, strings.Join(d, ",")})
				}
				return nil
			})
			if err != nil {
				return nil, err
			}
			return map[string]any{"total_matches": total, "returned": len(rows), "tags": rows}, nil
		},
	})
}

func rungByNumber(r *project.Routine, n int) (project.Rung, bool) {
	for _, x := range r.Rungs {
		if x.Number == n {
			return x, true
		}
	}
	return project.Rung{}, false
}

// evalRung reads a rung's operands and evaluates it. Operands are resolved
// in scope (a program name) when a project is loaded.
func (a *app) evalRung(ctx context.Context, text, scope string) (*project.EvalResult, error) {
	series, err := project.ParseRung(text)
	if err != nil {
		return nil, fmt.Errorf("can't parse rung: %w", err)
	}
	proj := a.projectOrNil()
	ops := project.RungOperands(series)
	qualified := map[string]string{}
	var names []string
	for _, o := range ops {
		q := o
		if proj != nil {
			q = proj.QualifyOperand(o, scope)
		}
		qualified[o] = q
		names = append(names, q)
	}
	res, err := a.plc.read(ctx, names)
	if err != nil {
		return nil, err
	}
	vals := values(res)
	ev, err := project.Evaluate(text, func(op string) (any, bool) {
		q, ok := qualified[op]
		if !ok {
			q = op
			if proj != nil {
				q = proj.QualifyOperand(op, scope)
			}
		}
		v, ok := vals[q]
		return v, ok
	})
	if err != nil {
		return nil, err
	}
	// say why unread operands failed
	for i, u := range ev.Unread {
		if r, ok := res[qualified[u]]; ok && r.Error != "" {
			ev.Unread[i] = u + ": " + r.Error
		}
	}
	return ev, nil
}

func decodeIdentityStatus(s uint16) map[string]any {
	ext := map[uint16]string{
		0: "self-testing or unknown", 1: "firmware update in progress", 2: "at least one faulted I/O connection",
		3: "no I/O connections established", 4: "non-volatile configuration bad", 5: "major fault",
		6: "at least one I/O connection in run mode", 7: "at least one I/O connection established, all in idle mode",
	}
	e := (s >> 4) & 0xF
	es, ok := ext[e]
	if !ok {
		es = fmt.Sprintf("vendor specific (%d)", e)
	}
	return map[string]any{
		"owned":                     s&0x0001 != 0,
		"configured":                s&0x0004 != 0,
		"extended_device_status":    es,
		"minor_recoverable_fault":   s&0x0100 != 0,
		"minor_unrecoverable_fault": s&0x0200 != 0,
		"major_recoverable_fault":   s&0x0400 != 0,
		"major_unrecoverable_fault": s&0x0800 != 0,
	}
}

func faultSummary(f canned.FaultSummary) map[string]any {
	types := func(t canned.FaultType) []string {
		var out []string
		named := []struct {
			ok   bool
			name string
		}{
			{t.PowerupFault(), "power-up"}, {t.IOFault(), "I/O"}, {t.ProgramFault(), "program"},
			{t.WatchdogFault(), "watchdog"}, {t.NVMemoryFault(), "nonvolatile memory"},
			{t.ModeChangeFault(), "mode change"}, {t.SerialPortFault(), "serial port"},
			{t.EnergyStorageFault(), "energy storage"}, {t.MotionFault(), "motion"},
			{t.RedundancyFault(), "redundancy"}, {t.RTCFault(), "real time clock"},
			{t.NonRecoverableFault(), "nonrecoverable"}, {t.CommunicationFault(), "communication"},
			{t.DiagnosticsFault(), "diagnostics"}, {t.CIPMotionFault(), "CIP motion"},
			{t.EthernetFault(), "Ethernet"}, {t.LicenseFault(), "license"}, {t.AlarmFault(), "alarm"},
			{t.OPCUAFault(), "OPC UA"},
		}
		for _, n := range named {
			if n.ok {
				out = append(out, n.name)
			}
		}
		return out
	}
	var events []map[string]any
	for _, e := range f.Events {
		if e.FaultClass == 0 && e.FaultCode == 0 {
			continue
		}
		d := e.Description()
		events = append(events, map[string]any{
			"type": e.FaultClass, "code": e.FaultCode, "display": d.Display,
			"description": d.Description, "corrective_action": d.CorrectiveAction,
		})
	}
	return map[string]any{
		"major_fault_types": types(f.MajorType), "minor_fault_types": types(f.MinorType),
		"major_fault_count": f.MajorCount, "minor_fault_count": f.MinorCount,
		"recent_major_faults": events,
	}
}

type sheetWire struct {
	sheet int
	project.FBDWire
}

// liveWire is an FBD wire with the live values at both ends.
type liveWire struct {
	Sheet     int    `json:"sheet"`
	From      string `json:"from"`
	FromValue any    `json:"from_value,omitempty"`
	To        string `json:"to"`
	ToValue   any    `json:"to_value,omitempty"`
	Via       string `json:"via,omitempty"`
	Feedback  bool   `json:"feedback,omitempty"`
	Note      string `json:"note,omitempty"`
}

type liveWireResult struct {
	wires []liveWire
	extra map[string]any // values of the extra names asked for
}

// liveWires reads both ends of FBD wires, plus any extra tags, in scope.
func (a *app) liveWires(ctx context.Context, p *project.Project, wires []sheetWire, scope string, extra []string) (*liveWireResult, error) {
	names := append([]string(nil), extra...)
	for _, w := range wires {
		for _, op := range []string{w.From, w.To} {
			if project.IsTagOperand(op) {
				names = append(names, p.QualifyOperand(op, scope))
			}
		}
	}
	res, err := a.plc.read(ctx, names)
	if err != nil {
		return nil, err
	}
	val := func(op string) any {
		if !project.IsTagOperand(op) {
			return nil
		}
		r, ok := res[p.QualifyOperand(op, scope)]
		if !ok {
			return nil
		}
		if r.Error != "" {
			return "error: " + r.Error
		}
		return r.Value
	}
	out := &liveWireResult{extra: map[string]any{}}
	for _, n := range extra {
		if r, ok := res[n]; ok && r.Error == "" {
			out.extra[n] = r.Value
		}
	}
	for _, w := range wires {
		lw := liveWire{Sheet: w.sheet, From: w.From, To: w.To, Via: w.Via, Feedback: w.Feedback, FromValue: val(w.From), ToValue: val(w.To)}
		switch {
		case !project.IsTagOperand(w.From):
			lw.Note = "source is an unnamed function; its value can't be read"
		case w.Feedback:
			lw.Note = "feedback wire: the destination gets the source's value from the previous execution"
		case lw.FromValue != nil && lw.ToValue != nil && fmt.Sprint(lw.FromValue) != fmt.Sprint(lw.ToValue):
			lw.Note = "ends differ: the destination block may not have run since (check EnableIn), or it is also written elsewhere"
		}
		out.wires = append(out.wires, lw)
	}
	return out, nil
}
