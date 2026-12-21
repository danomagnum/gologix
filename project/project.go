// Package project is a format neutral model of a Logix controller program:
// its tags, data types, programs, routines, tasks, add-on instructions and
// modules. The acd package builds one from an .ACD file and FromL5X builds
// one from an L5X export, so tools that inspect a program (such as the
// logixmcp server) don't need to care which kind of file they were given.
package project

import (
	"sort"
	"strings"
)

// Project is a controller program.
type Project struct {
	// Source is the file the project was loaded from and Format its kind
	// ("ACD" or "L5X").
	Source string `json:"source,omitempty"`
	Format string `json:"format,omitempty"`

	Controller Controller  `json:"controller"`
	DataTypes  []*DataType `json:"data_types,omitempty"`
	Tags       []*Tag      `json:"tags,omitempty"` // controller scope
	Programs   []*Program  `json:"programs,omitempty"`
	Tasks      []*Task     `json:"tasks,omitempty"`
	AOIs       []*AOI      `json:"aois,omitempty"`
	Modules    []*Module   `json:"modules,omitempty"`

	// Warnings lists things the loader could not decode.
	Warnings []string `json:"warnings,omitempty"`
}

// Controller describes the controller itself.
type Controller struct {
	Name              string `json:"name"`
	ProcessorType     string `json:"processor_type,omitempty"`
	Revision          string `json:"revision,omitempty"`
	SerialNumber      string `json:"serial_number,omitempty"`
	MajorFaultProgram string `json:"major_fault_program,omitempty"`
	PowerLossProgram  string `json:"power_loss_program,omitempty"`
	Created           string `json:"created,omitempty"`
	Modified          string `json:"modified,omitempty"`
	CommPath          string `json:"comm_path,omitempty"`
	Redundancy        bool   `json:"redundancy,omitempty"`
	Description       string `json:"description,omitempty"`
}

// Tag is a controller or program scoped tag.
type Tag struct {
	Name string `json:"name"`
	// Scope is the owning program's name, empty for controller scope.
	Scope string `json:"scope,omitempty"`
	// TagType is Base, Alias, Produced or Consumed.
	TagType        string `json:"tag_type,omitempty"`
	DataType       string `json:"data_type,omitempty"`
	Dimensions     string `json:"dimensions,omitempty"`
	AliasFor       string `json:"alias_for,omitempty"`
	Description    string `json:"description,omitempty"`
	Radix          string `json:"radix,omitempty"`
	ExternalAccess string `json:"external_access,omitempty"`
	Constant       bool   `json:"constant,omitempty"`
	// MemberComments holds descriptions of members and bits, keyed by the
	// reference relative to the tag (".Member", ".3", "[2]").
	MemberComments map[string]string `json:"member_comments,omitempty"`
	// Value is the tag's stored (offline) value when the file carries one.
	Value string `json:"value,omitempty"`
}

// FullName is the tag's name as a client would address it: Name for a
// controller tag, Program:Scope.Name for a program tag.
func (t *Tag) FullName() string {
	if t.Scope == "" {
		return t.Name
	}
	return "Program:" + t.Scope + "." + t.Name
}

// DataType is a user defined, built in or module defined structure.
type DataType struct {
	Name string `json:"name"`
	// Class is User, ProductDefined or IO.
	Class       string    `json:"class,omitempty"`
	Family      string    `json:"family,omitempty"`
	Description string    `json:"description,omitempty"`
	Members     []*Member `json:"members,omitempty"`
}

// Member is a field of a DataType.
type Member struct {
	Name      string `json:"name"`
	DataType  string `json:"data_type"`
	Dimension int    `json:"dimension,omitempty"`
	Hidden    bool   `json:"hidden,omitempty"`
	// BitTarget and BitNumber locate a BIT member in its backing member.
	BitTarget      string `json:"bit_target,omitempty"`
	BitNumber      int    `json:"bit_number,omitempty"`
	Description    string `json:"description,omitempty"`
	Radix          string `json:"radix,omitempty"`
	ExternalAccess string `json:"external_access,omitempty"`
}

// Program is a program and its tags and routines.
type Program struct {
	Name         string     `json:"name"`
	Description  string     `json:"description,omitempty"`
	MainRoutine  string     `json:"main_routine,omitempty"`
	FaultRoutine string     `json:"fault_routine,omitempty"`
	Disabled     bool       `json:"disabled,omitempty"`
	Tags         []*Tag     `json:"tags,omitempty"`
	Routines     []*Routine `json:"routines,omitempty"`
}

// Routine is a routine of a program or AOI.
type Routine struct {
	Name        string   `json:"name"`
	Type        string   `json:"type"` // RLL, ST, FBD, SFC, ...
	Description string   `json:"description,omitempty"`
	Rungs       []Rung   `json:"rungs,omitempty"` // RLL
	Lines       []string `json:"lines,omitempty"` // ST
	// Sheets hold a function block diagram's blocks and wires.
	Sheets []FBDSheet `json:"sheets,omitempty"` // FBD
}

// Rung is one ladder rung in neutral text form, e.g. "XIC(a)OTE(b);".
type Rung struct {
	Number  int    `json:"number"`
	Text    string `json:"text"`
	Comment string `json:"comment,omitempty"`
}

// Task schedules programs.
type Task struct {
	Name     string `json:"name"`
	Type     string `json:"type"` // CONTINUOUS, PERIODIC, EVENT
	Rate     string `json:"rate_ms,omitempty"`
	Priority int    `json:"priority,omitempty"`
	Watchdog string `json:"watchdog_ms,omitempty"`
	// InhibitUpdate is "disable automatic output processing".
	InhibitUpdate bool     `json:"disable_update_outputs,omitempty"`
	Inhibited     bool     `json:"inhibited,omitempty"`
	Programs      []string `json:"programs,omitempty"`
	Description   string   `json:"description,omitempty"`
}

// AOI is an add-on instruction definition.
type AOI struct {
	Name         string       `json:"name"`
	Revision     string       `json:"revision,omitempty"`
	Vendor       string       `json:"vendor,omitempty"`
	Description  string       `json:"description,omitempty"`
	RevisionNote string       `json:"revision_note,omitempty"`
	Parameters   []*AOIMember `json:"parameters,omitempty"`
	LocalTags    []*AOIMember `json:"local_tags,omitempty"`
	Routines     []*Routine   `json:"routines,omitempty"`
}

// AOIMember is an AOI parameter or local tag.
type AOIMember struct {
	Name        string `json:"name"`
	DataType    string `json:"data_type"`
	Usage       string `json:"usage,omitempty"` // Input, Output, InOut; empty for locals
	Dimensions  string `json:"dimensions,omitempty"`
	Required    bool   `json:"required,omitempty"`
	Visible     bool   `json:"visible,omitempty"`
	Description string `json:"description,omitempty"`
}

// Module is an I/O or communication module in the I/O tree.
type Module struct {
	Name          string `json:"name"`
	CatalogNumber string `json:"catalog_number,omitempty"`
	Vendor        int    `json:"vendor,omitempty"`
	ProductType   int    `json:"product_type,omitempty"`
	ProductCode   int    `json:"product_code,omitempty"`
	Revision      string `json:"revision,omitempty"`
	Parent        string `json:"parent,omitempty"`
	ParentPort    int    `json:"parent_port,omitempty"`
	Slot          string `json:"slot,omitempty"`
	IPAddress     string `json:"ip_address,omitempty"`
	Inhibited     bool   `json:"inhibited,omitempty"`
	MajorFault    bool   `json:"major_fault_on_fail,omitempty"`
	Description   string `json:"description,omitempty"`
}

// Program finds a program by name, case insensitively.
func (p *Project) Program(name string) *Program {
	for _, pr := range p.Programs {
		if strings.EqualFold(pr.Name, name) {
			return pr
		}
	}
	return nil
}

// Routine finds a routine in a program.
func (pr *Program) Routine(name string) *Routine {
	for _, r := range pr.Routines {
		if strings.EqualFold(r.Name, name) {
			return r
		}
	}
	return nil
}

// AOI finds an add-on instruction by name.
func (p *Project) AOI(name string) *AOI {
	for _, a := range p.AOIs {
		if strings.EqualFold(a.Name, name) {
			return a
		}
	}
	return nil
}

// DataType finds a data type by name.
func (p *Project) DataType(name string) *DataType {
	for _, d := range p.DataTypes {
		if strings.EqualFold(d.Name, name) {
			return d
		}
	}
	return nil
}

// AllTags returns controller tags followed by every program's tags.
func (p *Project) AllTags() []*Tag {
	out := append([]*Tag{}, p.Tags...)
	for _, pr := range p.Programs {
		out = append(out, pr.Tags...)
	}
	return out
}

// FindTag resolves a tag reference the way the controller would. The name
// may be "Program:Prog.Tag..." or a bare base name; a bare name is looked up
// in scope (a program name) first and then at controller scope. Any member,
// bit or index suffix is ignored. It returns nil if nothing matches.
func (p *Project) FindTag(ref, scope string) *Tag {
	prog, base := SplitTagRef(ref)
	if prog != "" {
		pr := p.Program(prog)
		if pr == nil {
			return nil
		}
		return findTag(pr.Tags, base)
	}
	if scope != "" {
		if pr := p.Program(scope); pr != nil {
			if t := findTag(pr.Tags, base); t != nil {
				return t
			}
		}
	}
	return findTag(p.Tags, base)
}

func findTag(tags []*Tag, base string) *Tag {
	for _, t := range tags {
		if strings.EqualFold(t.Name, base) {
			return t
		}
	}
	return nil
}

// SplitTagRef splits "Program:P.Tag.Member[3].5" into ("P", "Tag") and
// "Tag.Member" into ("", "Tag"). I/O names keep their colons:
// "Local:1:I.Data.0" gives ("", "Local:1:I").
func SplitTagRef(ref string) (program, base string) {
	ref = strings.TrimSpace(ref)
	if len(ref) > 8 && strings.EqualFold(ref[:8], "program:") {
		rest := ref[8:]
		i := strings.IndexByte(rest, '.')
		if i < 0 {
			return rest, ""
		}
		program, ref = rest[:i], rest[i+1:]
	}
	end := strings.IndexAny(ref, ".[")
	if end < 0 {
		return program, ref
	}
	return program, ref[:end]
}

// ProgramTasks maps each lower cased program name to the task that runs it.
func (p *Project) ProgramTasks() map[string]string {
	m := map[string]string{}
	for _, t := range p.Tasks {
		for _, pr := range t.Programs {
			m[strings.ToLower(pr)] = t.Name
		}
	}
	return m
}

// UnscheduledPrograms lists programs that no task runs.
func (p *Project) UnscheduledPrograms() []string {
	if len(p.Tasks) == 0 {
		return nil
	}
	sched := p.ProgramTasks()
	var out []string
	for _, pr := range p.Programs {
		if _, ok := sched[strings.ToLower(pr.Name)]; !ok {
			out = append(out, pr.Name)
		}
	}
	sort.Strings(out)
	return out
}
