package main

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/danomagnum/gologix/acd"
	"github.com/danomagnum/gologix/project"
)

type app struct {
	mu   sync.RWMutex
	proj *project.Project
	plc  *plc
}

func (a *app) project() (*project.Project, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.proj == nil {
		return nil, fmt.Errorf("no project loaded: call load_project with the path of an .ACD or .L5X file, or start logixmcp with -project")
	}
	return a.proj, nil
}

func (a *app) projectOrNil() *project.Project {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.proj
}

func loadProjectFile(path string) (*project.Project, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".acd":
		return acd.Load(path)
	case ".l5x":
		return project.LoadL5X(path)
	}
	return nil, fmt.Errorf("%s: expected an .ACD or .L5X file", path)
}

func (a *app) registerProjectTools(s *mcpServer) {
	s.add(&Tool{
		Name:  "load_project",
		Title: "Load project file",
		Description: "Load a Logix controller project from an .ACD (Studio 5000 project) or .L5X (export) file so its " +
			"logic, tags and data types can be inspected. Replaces any project already loaded. Returns an overview.",
		InputSchema: obj(map[string]any{"path": str("Path to the .ACD or .L5X file on the machine running this server.")}, "path"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct{ Path string }
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := loadProjectFile(in.Path)
			if err != nil {
				return nil, err
			}
			a.mu.Lock()
			a.proj = p
			a.mu.Unlock()
			return overview(p), nil
		},
	})

	s.add(&Tool{
		Name:  "project_overview",
		Title: "Project overview",
		Description: "Summarise the loaded project: controller, tasks and the programs each runs (with main/fault " +
			"routines and disabled state), every routine with its language and size, unscheduled programs, AOIs, " +
			"I/O modules and any decoding warnings. Start here to learn the program's structure.",
		InputSchema: obj(map[string]any{}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			return overview(p), nil
		},
	})

	s.add(&Tool{
		Name:  "list_tags",
		Title: "List tags",
		Description: "List tags defined in the project with type, dimensions, alias target and description. Filter by " +
			"scope, by a case-insensitive substring or glob (* and ?) matched against the name and description, " +
			"and/or by data type. Use it to find the tags for a machine function, e.g. filter \"conveyor\" or \"*_Fault*\".",
		InputSchema: obj(map[string]any{
			"scope":     str("\"controller\", \"all\" (default), or a program name."),
			"filter":    str("Substring or glob matched against tag name and description."),
			"data_type": str("Only tags of this data type, e.g. TIMER or a UDT name."),
			"limit":     integer("Maximum tags to return (default 200)."),
		}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Scope, Filter string
				DataType      string `json:"data_type"`
				Limit         int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			var tags []*project.Tag
			switch strings.ToLower(in.Scope) {
			case "", "all":
				tags = p.AllTags()
			case "controller":
				tags = p.Tags
			default:
				pr := p.Program(in.Scope)
				if pr == nil {
					return nil, fmt.Errorf("no program %q", in.Scope)
				}
				tags = pr.Tags
			}
			match := matcher(in.Filter)
			limit := in.Limit
			if limit <= 0 {
				limit = 200
			}
			type row struct {
				Name        string `json:"name"`
				DataType    string `json:"data_type,omitempty"`
				Dimensions  string `json:"dimensions,omitempty"`
				AliasFor    string `json:"alias_for,omitempty"`
				TagType     string `json:"tag_type,omitempty"`
				Description string `json:"description,omitempty"`
			}
			var rows []row
			total := 0
			for _, t := range tags {
				if in.DataType != "" && !strings.EqualFold(t.DataType, in.DataType) {
					continue
				}
				if !match(t.FullName()) && !match(t.Description) {
					continue
				}
				total++
				if len(rows) >= limit {
					continue
				}
				tt := t.TagType
				if tt == "Base" {
					tt = ""
				}
				rows = append(rows, row{t.FullName(), t.DataType, t.Dimensions, t.AliasFor, tt, t.Description})
			}
			return map[string]any{"total_matches": total, "returned": len(rows), "tags": rows}, nil
		},
	})

	s.add(&Tool{
		Name:  "describe_tag",
		Title: "Describe tag",
		Description: "Everything the project says about one tag: definition, description, alias target (followed to " +
			"its base tag), member/bit descriptions, the members of its data type, and a count of where the logic " +
			"reads and writes it. Accepts \"Tag\", \"Tag.Member\", \"Tag[3].5\" or \"Program:Name.Tag\".",
		InputSchema: obj(map[string]any{
			"tag":   str("Tag reference."),
			"scope": str("Program to resolve a bare tag name in (program tags shadow controller tags)."),
		}, "tag"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct{ Tag, Scope string }
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			t := p.FindTag(in.Tag, in.Scope)
			if t == nil {
				return nil, fmt.Errorf("no tag %q in the project%s", in.Tag, suggest(p, in.Tag))
			}
			out := map[string]any{"tag": t}
			if t.AliasFor != "" {
				chain := []string{}
				cur := t
				for i := 0; i < 5 && cur != nil && cur.AliasFor != ""; i++ {
					chain = append(chain, cur.AliasFor)
					cur = p.FindTag(cur.AliasFor, cur.Scope)
				}
				out["alias_chain"] = chain
				if cur != nil && cur != t {
					out["alias_base"] = cur
				}
			}
			if dt := p.DataType(t.DataType); dt != nil {
				out["data_type"] = dt
			}
			full := t.FullName()
			if in.Tag != t.Name && !strings.EqualFold(in.Tag, full) {
				full = p.QualifyOperand(in.Tag, t.Scope)
			}
			refs := p.FindReferences(full)
			counts := map[string]int{}
			var writers []string
			for _, r := range refs {
				counts[string(r.Access)]++
				if r.Access != project.Read && len(writers) < 20 {
					writers = append(writers, fmt.Sprintf("%s %s(%s)", r.Location, r.Instruction, r.Operand))
				}
			}
			out["references"] = counts
			if len(writers) > 0 {
				out["written_at"] = writers
			}
			return out, nil
		},
	})

	s.add(&Tool{
		Name:        "get_data_type",
		Title:       "Get data type",
		Description: "Show a user-defined, built-in or I/O data type's members, with types, bit mappings and descriptions.",
		InputSchema: obj(map[string]any{"name": str("Data type name.")}, "name"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct{ Name string }
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			if dt := p.DataType(in.Name); dt != nil {
				return dt, nil
			}
			if aoi := p.AOI(in.Name); aoi != nil {
				return map[string]any{"aoi": aoi.Name, "parameters": aoi.Parameters, "local_tags": aoi.LocalTags,
					"note": "this is an add-on instruction; use get_aoi for its logic"}, nil
			}
			return nil, fmt.Errorf("no data type %q", in.Name)
		},
	})

	s.add(&Tool{
		Name:  "get_routine",
		Title: "Get routine logic",
		Description: "Return a routine's logic: ladder rungs in neutral text (XIC = examine if closed, XIO = examine if " +
			"open, OTE/OTL/OTU = outputs, [a,b] = parallel branch) with rung comments, or structured text lines. Use " +
			"start/count to page through long routines. Function block diagrams come back as sheets of elements " +
			"(blocks, input/output references) and wires, each wire naming the operand it reads and the operand or " +
			"block pin it drives (e.g. Level_PV -> PIDE_01.PV). SFC content is not decoded.",
		InputSchema: obj(map[string]any{
			"program": str("Program name (omit when aoi is given)."),
			"aoi":     str("Add-on instruction name, to read an AOI's routine instead."),
			"routine": str("Routine name; defaults to the program's main routine (or the AOI's Logic routine)."),
			"start":   integer("First rung/line to return (default 0)."),
			"count":   integer("Maximum rungs/lines to return (default 100)."),
		}),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Program, AOI, Routine string
				Start, Count          int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			r, owner, err := findRoutine(p, in.Program, in.AOI, in.Routine)
			if err != nil {
				return nil, err
			}
			count := in.Count
			if count <= 0 {
				count = 100
			}
			out := map[string]any{"owner": owner, "routine": r.Name, "type": r.Type}
			if r.Description != "" {
				out["description"] = r.Description
			}
			switch {
			case len(r.Rungs) > 0:
				end := min(in.Start+count, len(r.Rungs))
				if in.Start < len(r.Rungs) {
					out["rungs"] = r.Rungs[in.Start:end]
				}
				out["total_rungs"] = len(r.Rungs)
			case len(r.Lines) > 0:
				end := min(in.Start+count, len(r.Lines))
				var lines []string
				for i := in.Start; i < end; i++ {
					lines = append(lines, fmt.Sprintf("%4d: %s", i+1, r.Lines[i]))
				}
				out["lines"] = lines
				out["total_lines"] = len(r.Lines)
			case len(r.Sheets) > 0:
				out["sheets"] = r.Sheets
				out["total_wires"] = len(r.Wires())
			default:
				out["note"] = "no ladder, structured text or FBD content decoded for this routine (" + r.Type + ")"
			}
			return out, nil
		},
	})

	s.add(&Tool{
		Name:  "find_tag_references",
		Title: "Cross reference a tag",
		Description: "Find every rung and structured text line that uses a tag, with how it is used (write: the " +
			"instruction sets it, e.g. OTE/OTL/MOV destination/TON timer; read: a condition or source; unknown: an " +
			"AOI argument). Matches members and bits below the given reference, so \"Motor\" also finds " +
			"\"Motor.Run\". To answer \"why is X off\", look at the writers of X, then the conditions on those rungs.",
		InputSchema: obj(map[string]any{
			"tag":    str("Tag reference, e.g. Motor, Motor.Run, Program:Main.Step."),
			"access": enum("Only references of this kind (default all).", "all", "write", "read"),
			"limit":  integer("Maximum references to return (default 100)."),
		}, "tag"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Tag, Access string
				Limit       int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			refs := filterRefs(p.FindReferences(in.Tag), in.Access)
			limit := in.Limit
			if limit <= 0 {
				limit = 100
			}
			out := map[string]any{"tag": in.Tag, "total": len(refs)}
			if len(refs) > limit {
				refs = refs[:limit]
			}
			out["references"] = refs
			if len(refs) == 0 {
				out["note"] = "no uses found" + suggest(p, in.Tag)
			}
			return out, nil
		},
	})

	s.add(&Tool{
		Name:  "search_logic",
		Title: "Search logic",
		Description: "Search all rungs (and rung comments) and structured text lines with a regular expression " +
			"(case-insensitive). Useful for instructions (\"JSR\\(\", \"MSG\\(\", \"GSV\\(\"), literal values or text in comments.",
		InputSchema: obj(map[string]any{
			"pattern": str("Go regular expression."),
			"limit":   integer("Maximum matches (default 100)."),
		}, "pattern"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct {
				Pattern string
				Limit   int
			}
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			re, err := regexp.Compile("(?i)" + in.Pattern)
			if err != nil {
				return nil, err
			}
			refs := p.SearchLogic(re)
			limit := in.Limit
			if limit <= 0 {
				limit = 100
			}
			out := map[string]any{"total": len(refs)}
			if len(refs) > limit {
				refs = refs[:limit]
			}
			out["matches"] = refs
			return out, nil
		},
	})

	s.add(&Tool{
		Name:        "get_aoi",
		Title:       "Get add-on instruction",
		Description: "Show an add-on instruction's parameters, local tags, description and routine list.",
		InputSchema: obj(map[string]any{"name": str("AOI name.")}, "name"),
		Handler: func(ctx context.Context, args json.RawMessage) (any, error) {
			var in struct{ Name string }
			if err := bind(args, &in); err != nil {
				return nil, err
			}
			p, err := a.project()
			if err != nil {
				return nil, err
			}
			aoi := p.AOI(in.Name)
			if aoi == nil {
				return nil, fmt.Errorf("no AOI %q", in.Name)
			}
			var routines []string
			for _, r := range aoi.Routines {
				routines = append(routines, fmt.Sprintf("%s (%s, %s)", r.Name, r.Type, size(r)))
			}
			return map[string]any{"name": aoi.Name, "revision": aoi.Revision, "vendor": aoi.Vendor,
				"description": aoi.Description, "revision_note": aoi.RevisionNote,
				"parameters": aoi.Parameters, "local_tags": aoi.LocalTags, "routines": routines}, nil
		},
	})
}

func size(r *project.Routine) string {
	switch {
	case len(r.Rungs) > 0:
		return fmt.Sprintf("%d rungs", len(r.Rungs))
	case len(r.Lines) > 0:
		return fmt.Sprintf("%d lines", len(r.Lines))
	}
	return "content not decoded"
}

func overview(p *project.Project) map[string]any {
	type progInfo struct {
		Name         string   `json:"name"`
		Task         string   `json:"task,omitempty"`
		MainRoutine  string   `json:"main_routine,omitempty"`
		FaultRoutine string   `json:"fault_routine,omitempty"`
		Disabled     bool     `json:"disabled,omitempty"`
		Description  string   `json:"description,omitempty"`
		Tags         int      `json:"tag_count"`
		Routines     []string `json:"routines"`
	}
	tasks := p.ProgramTasks()
	var progs []progInfo
	for _, pr := range p.Programs {
		pi := progInfo{Name: pr.Name, Task: tasks[strings.ToLower(pr.Name)], MainRoutine: pr.MainRoutine,
			FaultRoutine: pr.FaultRoutine, Disabled: pr.Disabled, Description: pr.Description, Tags: len(pr.Tags)}
		for _, r := range pr.Routines {
			pi.Routines = append(pi.Routines, fmt.Sprintf("%s (%s, %s)", r.Name, r.Type, size(r)))
		}
		progs = append(progs, pi)
	}
	var aois []string
	for _, a := range p.AOIs {
		aois = append(aois, a.Name+" v"+a.Revision)
	}
	var mods []string
	for _, m := range p.Modules {
		s := m.Name + " " + m.CatalogNumber
		if m.Slot != "" {
			s += " slot " + m.Slot
		}
		if m.IPAddress != "" {
			s += " " + m.IPAddress
		}
		if m.Parent != "" && m.Parent != m.Name {
			s += " (in " + m.Parent + ")"
		}
		if m.Inhibited {
			s += " INHIBITED"
		}
		mods = append(mods, s)
	}
	userTypes := 0
	for _, d := range p.DataTypes {
		if d.Class == "" || d.Class == "User" {
			userTypes++
		}
	}
	out := map[string]any{
		"source":              p.Source,
		"format":              p.Format,
		"controller":          p.Controller,
		"tasks":               p.Tasks,
		"programs":            progs,
		"controller_tags":     len(p.Tags),
		"user_data_types":     userTypes,
		"add_on_instructions": aois,
		"modules":             mods,
	}
	if u := p.UnscheduledPrograms(); len(u) > 0 {
		out["unscheduled_programs"] = u
	}
	if len(p.Warnings) > 0 {
		out["warnings"] = p.Warnings
	}
	return out
}

func findRoutine(p *project.Project, program, aoiName, routine string) (*project.Routine, string, error) {
	if aoiName != "" {
		aoi := p.AOI(aoiName)
		if aoi == nil {
			return nil, "", fmt.Errorf("no AOI %q", aoiName)
		}
		if routine == "" {
			routine = "Logic"
		}
		for _, r := range aoi.Routines {
			if strings.EqualFold(r.Name, routine) {
				return r, "AOI " + aoi.Name, nil
			}
		}
		return nil, "", fmt.Errorf("AOI %s has no routine %q", aoi.Name, routine)
	}
	if program == "" {
		return nil, "", fmt.Errorf("program (or aoi) is required")
	}
	pr := p.Program(program)
	if pr == nil {
		var names []string
		for _, x := range p.Programs {
			names = append(names, x.Name)
		}
		return nil, "", fmt.Errorf("no program %q; programs are %s", program, strings.Join(names, ", "))
	}
	if routine == "" {
		routine = pr.MainRoutine
	}
	r := pr.Routine(routine)
	if r == nil {
		var names []string
		for _, x := range pr.Routines {
			names = append(names, x.Name)
		}
		return nil, "", fmt.Errorf("program %s has no routine %q; routines are %s", pr.Name, routine, strings.Join(names, ", "))
	}
	return r, pr.Name, nil
}

func filterRefs(refs []project.Reference, access string) []project.Reference {
	switch strings.ToLower(access) {
	case "", "all":
		return refs
	case "write":
		var out []project.Reference
		for _, r := range refs {
			if r.Access != project.Read {
				out = append(out, r)
			}
		}
		return out
	case "read":
		var out []project.Reference
		for _, r := range refs {
			if r.Access != project.Write {
				out = append(out, r)
			}
		}
		return out
	}
	return refs
}

// matcher returns a case-insensitive substring or glob matcher.
func matcher(pattern string) func(string) bool {
	pattern = strings.ToLower(strings.TrimSpace(pattern))
	if pattern == "" {
		return func(string) bool { return true }
	}
	if strings.ContainsAny(pattern, "*?") {
		re := regexp.MustCompile("^" + strings.NewReplacer(`\*`, ".*", `\?`, ".").Replace(regexp.QuoteMeta(pattern)) + "$")
		return func(s string) bool { return re.MatchString(strings.ToLower(s)) }
	}
	return func(s string) bool { return strings.Contains(strings.ToLower(s), pattern) }
}

// suggest offers similarly named tags for a reference that didn't resolve.
func suggest(p *project.Project, ref string) string {
	_, base := project.SplitTagRef(ref)
	base = strings.ToLower(base)
	if base == "" {
		return ""
	}
	var cands []string
	for _, t := range p.AllTags() {
		n := strings.ToLower(t.Name)
		if strings.Contains(n, base) || strings.Contains(base, n) && len(n) > 3 {
			cands = append(cands, t.FullName())
		}
	}
	if len(cands) == 0 {
		return ""
	}
	sort.Strings(cands)
	if len(cands) > 10 {
		cands = cands[:10]
	}
	return "; similar tags: " + strings.Join(cands, ", ")
}
