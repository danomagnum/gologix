package main

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danomagnum/gologix/client"
	"github.com/danomagnum/gologix/eip"
	"github.com/danomagnum/gologix/project"
)

// plc is a lazily opened connection to a controller.
//
// Only read services are sent (Read Tag, Get Attribute, List Identity and
// the tag/template browsing services), except by write, which only the HMI
// controls of an -hmi file call (see hmi.go).
type plc struct {
	address string
	path    string
	timeout time.Duration
	log     *slog.Logger

	mu     sync.Mutex
	client *client.Client
}

func (p *plc) configured() bool { return p != nil && p.address != "" }

// conn returns a connected client, connecting on first use.
func (p *plc) conn() (*client.Client, error) {
	if !p.configured() {
		return nil, fmt.Errorf("no PLC configured: start logixmcp with -plc <address> (and -path, default 1,0)")
	}
	if p.client != nil && p.client.Connected() {
		return p.client, nil
	}
	if p.client != nil {
		p.client.Disconnect()
		p.client = nil
	}
	c := client.New(p.address)
	if p.log != nil {
		c.Logger = p.log
	}
	if p.path != "" {
		path, err := eip.ParsePath(p.path)
		if err != nil {
			return nil, fmt.Errorf("bad -path %q: %w", p.path, err)
		}
		c.Controller.Path = path
	}
	if p.timeout > 0 {
		c.SocketTimeout = p.timeout
	}
	if err := c.Connect(); err != nil {
		return nil, fmt.Errorf("connect to %s: %w", p.address, err)
	}
	p.client = c
	return c, nil
}

func (p *plc) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.client != nil {
		p.client.Disconnect()
		p.client = nil
	}
}

// with runs fn with the connection held, reconnecting once if it fails.
func (p *plc) with(fn func(c *client.Client) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, err := p.conn()
	if err != nil {
		return err
	}
	err = fn(c)
	if err != nil && !c.Connected() {
		p.client = nil
		if c, err2 := p.conn(); err2 == nil {
			err = fn(c)
		}
	}
	return err
}

// readTyped reads one tag and returns its value with its Go type intact
// (bool, int32, float32, ...), for converting a value to write.
func (p *plc) readTyped(ctx context.Context, tag string) (any, error) {
	var v any
	err := p.with(func(c *client.Client) error { return c.ReadWithContext(ctx, tag, &v) })
	return v, err
}

// write writes one tag. Only HMI controls call it.
func (p *plc) write(ctx context.Context, tag string, value any) error {
	return p.with(func(c *client.Client) error { return c.WriteWithContext(ctx, tag, value) })
}

// readResult is one tag's value or the reason it couldn't be read.
type readResult struct {
	Value any    `json:"value,omitempty"`
	Error string `json:"error,omitempty"`
}

const readBatch = 40

// read reads tags by name. A failing tag doesn't fail the others.
func (p *plc) read(ctx context.Context, names []string) (map[string]readResult, error) {
	out := make(map[string]readResult, len(names))
	uniq := dedupe(names)
	p.mu.Lock()
	defer p.mu.Unlock()
	for start := 0; start < len(uniq); start += readBatch {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		c, err := p.conn()
		if err != nil {
			return out, err
		}
		end := min(start+readBatch, len(uniq))
		m := make(map[string]any, end-start)
		for _, n := range uniq[start:end] {
			m[n] = nil
		}
		if err := c.ReadMapWithContext(ctx, m); err == nil {
			for k, v := range m {
				out[k] = readResult{Value: jsonValue(v)}
			}
			continue
		}
		// one bad name fails a whole batch (and some devices drop the
		// connection over it); read them one at a time
		for _, n := range uniq[start:end] {
			c, err := p.conn()
			if err != nil {
				return out, err
			}
			var v any
			if err := c.ReadWithContext(ctx, n, &v); err != nil {
				out[n] = readResult{Error: err.Error()}
				if !c.Connected() {
					p.client = nil
				}
				continue
			}
			out[n] = readResult{Value: jsonValue(v)}
		}
	}
	return out, nil
}

// values adapts read results to a project.ValueFunc.
func values(res map[string]readResult) map[string]any {
	m := map[string]any{}
	for k, r := range res {
		if r.Error == "" {
			m[k] = r.Value
		}
	}
	return m
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

// jsonValue makes a read value JSON friendly.
func jsonValue(v any) any {
	switch x := v.(type) {
	case []byte:
		return map[string]any{"raw_hex": hex.EncodeToString(x), "note": "structure read as raw bytes; load the project file to have members read individually"}
	case float32:
		f := float64(x)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return fmt.Sprint(f)
		}
		return f
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return fmt.Sprint(x)
		}
	}
	return v
}

var atomic = map[string]bool{
	"BOOL": true, "SINT": true, "INT": true, "DINT": true, "LINT": true, "USINT": true, "UINT": true,
	"UDINT": true, "ULINT": true, "REAL": true, "LREAL": true, "BIT": true, "STRING": true,
	"DT": true, "LDT": true, "TIME": true, "LTIME": true, "TIME32": true,
}

// builtinMembers covers common predefined structures whose members the
// project file may not list.
var builtinMembers = map[string][]string{
	"TIMER":   {"PRE", "ACC", "EN", "TT", "DN"},
	"COUNTER": {"PRE", "ACC", "CU", "CD", "DN", "OV", "UN"},
	"CONTROL": {"LEN", "POS", "EN", "EU", "DN", "EM", "ER", "UL", "IN", "FD"},
}

const maxExpand = 200

// expand turns a tag reference into the atomic reads that show its value:
// itself if atomic, its members if a structure, its elements if an array.
// Without a project (or for an unknown type) it returns the name as is.
func expand(proj *project.Project, ref, scope string) []string {
	if proj == nil {
		return []string{ref}
	}
	typ, dims := resolveType(proj, ref, scope)
	var out []string
	expandType(proj, ref, typ, dims, 0, &out)
	if len(out) == 0 {
		return []string{ref}
	}
	return out
}

func expandType(proj *project.Project, ref, typ string, dims int, depth int, out *[]string) {
	if len(*out) >= maxExpand {
		return
	}
	if dims > 0 {
		n := min(dims, 32)
		for i := 0; i < n; i++ {
			expandType(proj, fmt.Sprintf("%s[%d]", ref, i), typ, 0, depth+1, out)
		}
		return
	}
	up := strings.ToUpper(typ)
	if typ == "" || atomic[up] || depth > 3 {
		*out = append(*out, ref)
		return
	}
	if m, ok := builtinMembers[up]; ok {
		for _, name := range m {
			*out = append(*out, ref+"."+name)
		}
		return
	}
	dt := proj.DataType(typ)
	if dt == nil || len(dt.Members) == 0 {
		*out = append(*out, ref)
		return
	}
	for _, m := range dt.Members {
		if m.Hidden {
			continue
		}
		expandType(proj, ref+"."+m.Name, m.DataType, m.Dimension, depth+1, out)
	}
}

// resolveType finds the data type and remaining array size of a reference
// like "Tag", "Tag[3]" or "Tag.Member".
func resolveType(proj *project.Project, ref, scope string) (string, int) {
	t := proj.FindTag(ref, scope)
	if t == nil {
		return "", 0
	}
	typ := t.DataType
	dims := 0
	if t.Dimensions != "" {
		dims, _ = strconv.Atoi(strings.Split(t.Dimensions, ",")[0])
	}
	if t.TagType == "Alias" && typ == "" {
		return "", 0
	}
	_, base := project.SplitTagRef(ref)
	i := strings.Index(strings.ToLower(ref), strings.ToLower(base))
	rest := ref[i+len(base):]
	for rest != "" {
		if rest[0] == '[' {
			j := strings.IndexByte(rest, ']')
			if j < 0 {
				return "", 0
			}
			dims = 0
			rest = rest[j+1:]
			continue
		}
		if rest[0] != '.' {
			return "", 0
		}
		rest = rest[1:]
		j := strings.IndexAny(rest, ".[")
		name := rest
		if j >= 0 {
			name, rest = rest[:j], rest[j:]
		} else {
			rest = ""
		}
		if _, err := strconv.Atoi(name); err == nil {
			return "BOOL", 0 // bit of an integer
		}
		dt := proj.DataType(typ)
		if dt == nil {
			if m, ok := builtinMembers[strings.ToUpper(typ)]; ok {
				for _, x := range m {
					if strings.EqualFold(x, name) {
						return "", 0
					}
				}
			}
			return "", 0
		}
		var mem *project.Member
		for _, m := range dt.Members {
			if strings.EqualFold(m.Name, name) {
				mem = m
				break
			}
		}
		if mem == nil {
			return "", 0
		}
		typ, dims = mem.DataType, mem.Dimension
	}
	return typ, dims
}

// sampleStats summarises one tag's samples.
type sampleStats struct {
	Samples int      `json:"samples"`
	First   any      `json:"first"`
	Last    any      `json:"last"`
	Min     *float64 `json:"min,omitempty"`
	Max     *float64 `json:"max,omitempty"`
	Mean    *float64 `json:"mean,omitempty"`
	// MinAtMS and MaxAtMS are when the extremes occurred, ms from start.
	MinAtMS *int64   `json:"min_at_ms,omitempty"`
	MaxAtMS *int64   `json:"max_at_ms,omitempty"`
	Changes int      `json:"changes"`
	Errors  int      `json:"errors,omitempty"`
	LastErr string   `json:"last_error,omitempty"`
	Series  [][2]any `json:"series,omitempty"` // [ms, value], thinned
}

func summarize(times []int64, vals []any, errs int, lastErr string, maxPoints int) sampleStats {
	s := sampleStats{Samples: len(vals), Errors: errs, LastErr: lastErr}
	if len(vals) == 0 {
		return s
	}
	s.First, s.Last = vals[0], vals[len(vals)-1]
	var sum float64
	numeric := true
	for i, v := range vals {
		if i > 0 && fmt.Sprint(v) != fmt.Sprint(vals[i-1]) {
			s.Changes++
		}
		f, ok := toFloat(v)
		if !ok {
			numeric = false
			continue
		}
		if s.Min == nil || f < *s.Min {
			f2, t := f, times[i]
			s.Min, s.MinAtMS = &f2, &t
		}
		if s.Max == nil || f > *s.Max {
			f2, t := f, times[i]
			s.Max, s.MaxAtMS = &f2, &t
		}
		sum += f
	}
	if numeric {
		m := sum / float64(len(vals))
		s.Mean = &m
	} else {
		s.Min, s.Max, s.MinAtMS, s.MaxAtMS = nil, nil, nil, nil
	}
	// thin to maxPoints, always keeping changes when they fit
	idx := make([]int, 0, len(vals))
	for i := range vals {
		if i == 0 || i == len(vals)-1 || fmt.Sprint(vals[i]) != fmt.Sprint(vals[i-1]) {
			idx = append(idx, i)
		}
	}
	if len(idx) > maxPoints {
		step := float64(len(vals)-1) / float64(maxPoints-1)
		idx = idx[:0]
		for k := 0; k < maxPoints; k++ {
			idx = append(idx, int(math.Round(float64(k)*step)))
		}
	}
	sort.Ints(idx)
	for _, i := range idx {
		s.Series = append(s.Series, [2]any{times[i], vals[i]})
	}
	return s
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
		return float64(x), true
	case float64:
		return x, true
	}
	return 0, false
}
