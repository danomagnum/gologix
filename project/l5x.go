package project

import (
	"encoding/xml"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

// LoadL5X reads an L5X export (a full project or a partial export such as a
// single program) into a Project.
func LoadL5X(path string) (*Project, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	p, err := ReadL5X(f)
	if err != nil {
		return nil, err
	}
	p.Source = path
	return p, nil
}

// ReadL5X decodes an L5X document.
func ReadL5X(r io.Reader) (*Project, error) {
	var doc xContent
	if err := xml.NewDecoder(r).Decode(&doc); err != nil {
		return nil, fmt.Errorf("decode L5X: %w", err)
	}
	if doc.XMLName.Local != "RSLogix5000Content" {
		return nil, fmt.Errorf("not an L5X file (root element %q)", doc.XMLName.Local)
	}
	c := doc.Controller
	p := &Project{Format: "L5X"}
	p.Controller = Controller{
		Name:              c.Name,
		ProcessorType:     c.ProcessorType,
		MajorFaultProgram: c.MajorFaultProgram,
		PowerLossProgram:  c.PowerLossProgram,
		Created:           c.ProjectCreationDate,
		Modified:          c.LastModifiedDate,
		CommPath:          c.CommPath,
		SerialNumber:      c.ProjectSN,
		Description:       text(c.Description),
	}
	if c.MajorRev != "" {
		p.Controller.Revision = c.MajorRev + "." + c.MinorRev
	}

	for _, d := range c.DataTypes {
		dt := &DataType{Name: d.Name, Class: d.Class, Family: d.Family, Description: text(d.Description)}
		for _, m := range d.Members {
			dim, _ := strconv.Atoi(m.Dimension)
			dt.Members = append(dt.Members, &Member{
				Name: m.Name, DataType: m.DataType, Dimension: dim, Hidden: m.Hidden == "true",
				BitTarget: m.Target, BitNumber: m.BitNumber, Description: text(m.Description),
				Radix: m.Radix, ExternalAccess: m.ExternalAccess,
			})
		}
		p.DataTypes = append(p.DataTypes, dt)
	}

	for _, m := range c.Modules {
		mod := &Module{
			Name: m.Name, CatalogNumber: m.CatalogNumber, Parent: m.ParentModule,
			Inhibited: m.Inhibited == "true", MajorFault: m.MajorFault == "true",
			Description: text(m.Description),
		}
		mod.Vendor, _ = strconv.Atoi(m.Vendor)
		mod.ProductType, _ = strconv.Atoi(m.ProductType)
		mod.ProductCode, _ = strconv.Atoi(m.ProductCode)
		mod.ParentPort, _ = strconv.Atoi(m.ParentModPortID)
		if m.Major != "" {
			mod.Revision = m.Major + "." + m.Minor
		}
		for _, port := range m.Ports {
			if port.Upstream != "true" {
				continue
			}
			if strings.Contains(port.Address, ".") {
				mod.IPAddress = port.Address
			} else {
				mod.Slot = port.Address
			}
		}
		p.Modules = append(p.Modules, mod)
	}

	for _, a := range c.AOIs {
		aoi := &AOI{Name: a.Name, Revision: a.Revision, Vendor: a.Vendor,
			Description: text(a.Description), RevisionNote: text(a.RevisionNote)}
		for _, pa := range a.Parameters {
			aoi.Parameters = append(aoi.Parameters, &AOIMember{
				Name: pa.Name, DataType: pa.DataType, Usage: pa.Usage, Dimensions: pa.Dimensions,
				Required: pa.Required == "true", Visible: pa.Visible == "true", Description: text(pa.Description),
			})
		}
		for _, lt := range a.LocalTags {
			aoi.LocalTags = append(aoi.LocalTags, &AOIMember{
				Name: lt.Name, DataType: lt.DataType, Dimensions: lt.Dimensions, Description: text(lt.Description),
			})
		}
		aoi.Routines = routines(a.Routines)
		p.AOIs = append(p.AOIs, aoi)
	}

	p.Tags = tags(c.Tags, "")
	for _, pr := range c.Programs {
		prog := &Program{
			Name: pr.Name, Description: text(pr.Description), MainRoutine: pr.MainRoutineName,
			FaultRoutine: pr.FaultRoutineName, Disabled: pr.Disabled == "true",
			Tags: tags(pr.Tags, pr.Name), Routines: routines(pr.Routines),
		}
		p.Programs = append(p.Programs, prog)
	}
	for _, t := range c.Tasks {
		task := &Task{
			Name: t.Name, Type: t.Type, Rate: t.Rate, Watchdog: t.Watchdog,
			InhibitUpdate: t.DisableUpdateOutputs == "true", Inhibited: t.InhibitTask == "true",
			Description: text(t.Description),
		}
		task.Priority, _ = strconv.Atoi(t.Priority)
		for _, sp := range t.ScheduledPrograms {
			task.Programs = append(task.Programs, sp.Name)
		}
		p.Tasks = append(p.Tasks, task)
	}
	return p, nil
}

func text(d *xText) string {
	if d == nil {
		return ""
	}
	return strings.TrimSpace(d.Text)
}

func tags(in []xTag, scope string) []*Tag {
	var out []*Tag
	for _, t := range in {
		tag := &Tag{
			Name: t.Name, Scope: scope, TagType: t.TagType, DataType: t.DataType,
			Dimensions: t.Dimensions, AliasFor: t.AliasFor, Description: text(t.Description),
			Radix: t.Radix, ExternalAccess: t.ExternalAccess, Constant: t.Constant == "true",
		}
		if tag.TagType == "" {
			tag.TagType = "Base"
		}
		for _, c := range t.Comments {
			if tag.MemberComments == nil {
				tag.MemberComments = map[string]string{}
			}
			tag.MemberComments[c.Operand] = strings.TrimSpace(c.Text)
		}
		for _, d := range t.Data {
			if d.Format == "L5K" {
				v := strings.TrimSpace(d.Text)
				if len(v) > 500 {
					v = v[:500] + "..."
				}
				tag.Value = v
			}
		}
		out = append(out, tag)
	}
	return out
}

func routines(in []xRoutine) []*Routine {
	var out []*Routine
	for _, r := range in {
		rt := &Routine{Name: r.Name, Type: r.Type, Description: text(r.Description)}
		for i, rung := range r.Rungs {
			n := i
			if rung.Number != "" {
				n, _ = strconv.Atoi(rung.Number)
			}
			rt.Rungs = append(rt.Rungs, Rung{Number: n, Text: strings.TrimSpace(text(rung.Text)), Comment: text(rung.Comment)})
		}
		for _, l := range r.Lines {
			rt.Lines = append(rt.Lines, strings.Trim(l.Text, "\r\n"))
		}
		rt.Sheets = fbdSheets(r.Sheets)
		out = append(out, rt)
	}
	return out
}

// Minimal L5X schema: only what the project model needs.

type xText struct {
	Text string `xml:",chardata"`
}

type xContent struct {
	XMLName    xml.Name
	Controller xController `xml:"Controller"`
}

type xController struct {
	Name                string      `xml:"Name,attr"`
	ProcessorType       string      `xml:"ProcessorType,attr"`
	MajorRev            string      `xml:"MajorRev,attr"`
	MinorRev            string      `xml:"MinorRev,attr"`
	MajorFaultProgram   string      `xml:"MajorFaultProgram,attr"`
	PowerLossProgram    string      `xml:"PowerLossProgram,attr"`
	ProjectCreationDate string      `xml:"ProjectCreationDate,attr"`
	LastModifiedDate    string      `xml:"LastModifiedDate,attr"`
	CommPath            string      `xml:"CommPath,attr"`
	ProjectSN           string      `xml:"ProjectSN,attr"`
	Description         *xText      `xml:"Description"`
	DataTypes           []xDataType `xml:"DataTypes>DataType"`
	Modules             []xModule   `xml:"Modules>Module"`
	AOIs                []xAOI      `xml:"AddOnInstructionDefinitions>AddOnInstructionDefinition"`
	Tags                []xTag      `xml:"Tags>Tag"`
	Programs            []xProgram  `xml:"Programs>Program"`
	Tasks               []xTask     `xml:"Tasks>Task"`
}

type xDataType struct {
	Name        string    `xml:"Name,attr"`
	Family      string    `xml:"Family,attr"`
	Class       string    `xml:"Class,attr"`
	Description *xText    `xml:"Description"`
	Members     []xMember `xml:"Members>Member"`
}

type xMember struct {
	Name           string `xml:"Name,attr"`
	DataType       string `xml:"DataType,attr"`
	Dimension      string `xml:"Dimension,attr"`
	Radix          string `xml:"Radix,attr"`
	Hidden         string `xml:"Hidden,attr"`
	Target         string `xml:"Target,attr"`
	BitNumber      int    `xml:"BitNumber,attr"`
	ExternalAccess string `xml:"ExternalAccess,attr"`
	Description    *xText `xml:"Description"`
}

type xModule struct {
	Name            string  `xml:"Name,attr"`
	CatalogNumber   string  `xml:"CatalogNumber,attr"`
	Vendor          string  `xml:"Vendor,attr"`
	ProductType     string  `xml:"ProductType,attr"`
	ProductCode     string  `xml:"ProductCode,attr"`
	Major           string  `xml:"Major,attr"`
	Minor           string  `xml:"Minor,attr"`
	ParentModule    string  `xml:"ParentModule,attr"`
	ParentModPortID string  `xml:"ParentModPortId,attr"`
	Inhibited       string  `xml:"Inhibited,attr"`
	MajorFault      string  `xml:"MajorFault,attr"`
	Description     *xText  `xml:"Description"`
	Ports           []xPort `xml:"Ports>Port"`
}

type xPort struct {
	ID       string `xml:"Id,attr"`
	Address  string `xml:"Address,attr"`
	Type     string `xml:"Type,attr"`
	Upstream string `xml:"Upstream,attr"`
}

type xAOI struct {
	Name         string       `xml:"Name,attr"`
	Revision     string       `xml:"Revision,attr"`
	Vendor       string       `xml:"Vendor,attr"`
	Description  *xText       `xml:"Description"`
	RevisionNote *xText       `xml:"RevisionNote"`
	Parameters   []xParameter `xml:"Parameters>Parameter"`
	LocalTags    []xParameter `xml:"LocalTags>LocalTag"`
	Routines     []xRoutine   `xml:"Routines>Routine"`
}

type xParameter struct {
	Name        string `xml:"Name,attr"`
	DataType    string `xml:"DataType,attr"`
	Usage       string `xml:"Usage,attr"`
	Dimensions  string `xml:"Dimensions,attr"`
	Required    string `xml:"Required,attr"`
	Visible     string `xml:"Visible,attr"`
	Description *xText `xml:"Description"`
}

type xTag struct {
	Name           string     `xml:"Name,attr"`
	TagType        string     `xml:"TagType,attr"`
	DataType       string     `xml:"DataType,attr"`
	Dimensions     string     `xml:"Dimensions,attr"`
	Radix          string     `xml:"Radix,attr"`
	AliasFor       string     `xml:"AliasFor,attr"`
	Constant       string     `xml:"Constant,attr"`
	ExternalAccess string     `xml:"ExternalAccess,attr"`
	Description    *xText     `xml:"Description"`
	Comments       []xComment `xml:"Comments>Comment"`
	Data           []xData    `xml:"Data"`
}

type xComment struct {
	Operand string `xml:"Operand,attr"`
	Text    string `xml:",chardata"`
}

type xData struct {
	Format string `xml:"Format,attr"`
	Text   string `xml:",chardata"`
}

type xProgram struct {
	Name             string     `xml:"Name,attr"`
	MainRoutineName  string     `xml:"MainRoutineName,attr"`
	FaultRoutineName string     `xml:"FaultRoutineName,attr"`
	Disabled         string     `xml:"Disabled,attr"`
	Description      *xText     `xml:"Description"`
	Tags             []xTag     `xml:"Tags>Tag"`
	Routines         []xRoutine `xml:"Routines>Routine"`
}

type xRoutine struct {
	Name        string   `xml:"Name,attr"`
	Type        string   `xml:"Type,attr"`
	Description *xText   `xml:"Description"`
	Rungs       []xRung  `xml:"RLLContent>Rung"`
	Lines       []xLine  `xml:"STContent>Line"`
	Sheets      []xSheet `xml:"FBDContent>Sheet"`
}

type xSheet struct {
	Number      string       `xml:"Number,attr"`
	Description *xText       `xml:"Description"`
	Items       []xFBDObject `xml:",any"`
}

// xFBDObject is any element of a sheet: IRef, ORef, ICon, OCon, Block,
// Function, AddOnInstruction, JSR, Wire, FeedbackWire, TextBox, ...
type xFBDObject struct {
	XMLName   xml.Name
	ID        string `xml:"ID,attr"`
	X         string `xml:"X,attr"`
	Y         string `xml:"Y,attr"`
	Operand   string `xml:"Operand,attr"`
	Type      string `xml:"Type,attr"`
	Name      string `xml:"Name,attr"`
	Routine   string `xml:"Routine,attr"`
	FromID    string `xml:"FromID,attr"`
	FromParam string `xml:"FromParam,attr"`
	ToID      string `xml:"ToID,attr"`
	ToParam   string `xml:"ToParam,attr"`
	Text      *xText `xml:"Text"`
}

type xRung struct {
	Number  string `xml:"Number,attr"`
	Comment *xText `xml:"Comment"`
	Text    *xText `xml:"Text"`
}

type xLine struct {
	Number string `xml:"Number,attr"`
	Text   string `xml:",chardata"`
}

type xTask struct {
	Name                 string              `xml:"Name,attr"`
	Type                 string              `xml:"Type,attr"`
	Rate                 string              `xml:"Rate,attr"`
	Priority             string              `xml:"Priority,attr"`
	Watchdog             string              `xml:"Watchdog,attr"`
	DisableUpdateOutputs string              `xml:"DisableUpdateOutputs,attr"`
	InhibitTask          string              `xml:"InhibitTask,attr"`
	Description          *xText              `xml:"Description"`
	ScheduledPrograms    []xScheduledProgram `xml:"ScheduledPrograms>ScheduledProgram"`
}

type xScheduledProgram struct {
	Name string `xml:"Name,attr"`
}

// fbdSheets converts L5X FBD sheets, naming each wire end by its operand
// and following wires through connectors.
func fbdSheets(in []xSheet) []FBDSheet {
	if len(in) == 0 {
		return nil
	}
	type rawWire struct {
		sheet           int
		from, fromParam string
		to, toParam     string
		feedback        bool
	}
	elems := map[string]FBDElement{} // IDs are unique within a routine
	var raws []rawWire
	out := make([]FBDSheet, len(in))
	for i, sh := range in {
		n, err := strconv.Atoi(sh.Number)
		if err != nil {
			n = i + 1
		}
		out[i] = FBDSheet{Number: n, Description: text(sh.Description)}
		for _, o := range sh.Items {
			kind := o.XMLName.Local
			switch kind {
			case "Wire", "FeedbackWire":
				raws = append(raws, rawWire{i, o.FromID, o.FromParam, o.ToID, o.ToParam, kind == "FeedbackWire"})
				continue
			case "TextBox":
				if t := strings.TrimSpace(text(o.Text)); t != "" {
					out[i].TextBoxes = append(out[i].TextBoxes, t)
				}
				continue
			case "Attachment", "Description":
				continue
			}
			id, err := strconv.Atoi(o.ID)
			if err != nil {
				continue
			}
			e := FBDElement{ID: id, Kind: kind, Type: o.Type, Operand: o.Operand, Name: o.Name}
			switch kind {
			case "AddOnInstruction":
				e.Type, e.Name = o.Name, ""
			case "JSR", "SBR", "RET":
				e.Type, e.Name = kind, o.Routine
			}
			e.X, _ = strconv.Atoi(o.X)
			e.Y, _ = strconv.Atoi(o.Y)
			elems[o.ID] = e
			out[i].Elements = append(out[i].Elements, e)
		}
	}
	end := func(id, param string) string {
		e, ok := elems[id]
		if !ok {
			return "?" + id
		}
		var s string
		switch {
		case e.Kind == "IRef" || e.Kind == "ORef":
			return e.Operand
		case e.Operand != "":
			s = e.Operand
		default:
			label := e.Type
			if label == "" {
				label = e.Kind
			}
			s = fmt.Sprintf("%s#%d", label, e.ID)
		}
		if param != "" {
			s += "." + param
		}
		return s
	}
	conn := func(id, kind string) (string, bool) {
		e, ok := elems[id]
		if ok && e.Kind == kind {
			return strings.ToLower(e.Name), true
		}
		return "", false
	}
	// sources feeding each output connector
	sources := map[string][]string{}
	for _, w := range raws {
		if name, ok := conn(w.to, "OCon"); ok {
			sources[name] = append(sources[name], end(w.from, w.fromParam))
		}
	}
	for _, w := range raws {
		if _, ok := conn(w.to, "OCon"); ok {
			continue
		}
		to := end(w.to, w.toParam)
		if name, ok := conn(w.from, "ICon"); ok {
			via := elems[w.from].Name
			srcs := sources[name]
			if len(srcs) == 0 {
				srcs = []string{"?unconnected connector " + via}
			}
			for _, src := range srcs {
				out[w.sheet].Wires = append(out[w.sheet].Wires, FBDWire{From: src, To: to, Via: via, Feedback: w.feedback})
			}
			continue
		}
		out[w.sheet].Wires = append(out[w.sheet].Wires, FBDWire{From: end(w.from, w.fromParam), To: to, Feedback: w.feedback})
	}
	return out
}
