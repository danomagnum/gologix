package acd

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/danomagnum/gologix/project"
)

// Load reads an ACD file and builds its project.
func Load(path string) (*project.Project, error) {
	a, err := OpenArchive(path)
	if err != nil {
		return nil, err
	}
	p, err := FromArchive(a)
	if err != nil {
		return nil, err
	}
	p.Source = path
	return p, nil
}

// FromArchive builds the project held in an opened ACD archive.
func FromArchive(a *Archive) (*project.Project, error) {
	db, err := loadDatabase(a)
	if err != nil {
		return nil, err
	}
	b := &builder{db: db}
	p, err := b.build()
	if err != nil {
		return nil, err
	}
	p.Format = "ACD"
	p.Warnings = append(p.Warnings, db.warnings...)
	return p, nil
}

type builder struct {
	db *database
	st *stDecoder
}

func (b *builder) warnf(format string, args ...any) { b.db.warnf(format, args...) }

func (b *builder) rxOf(c *compsRecord) (*rx, error) { return parseRx(c.Record) }

// description returns an object's own description.
// comments returns the comments that belong to an object itself: those
// under its comment key whose SubRef is the object's own. Legacy records
// aren't filtered (no sample shows their layout).
func (b *builder) comments(r *rx) []comment {
	all := b.db.comments[r.commentKey()]
	if r.Legacy {
		return all
	}
	var out []comment
	for _, c := range all {
		if c.SubRef == r.SubRef {
			out = append(out, c)
		}
	}
	return out
}

func (b *builder) description(r *rx) string {
	best := ""
	for _, c := range b.comments(r) {
		if c.revision || c.RungContent != 0 {
			continue
		}
		switch c.RecordType {
		case 0x01, 0x02:
			if c.MemberRef == r.SubRef && best == "" {
				best = c.Text
			}
		case 0x03, 0x04, 0x0D, 0x0E, 0x17, 0x19:
			if (c.TagRef == "" || c.TagRef == ".") && len(c.Text) > len(best) {
				best = c.Text
			}
		}
	}
	return best
}

// memberDescription returns a sub element's description: the comment under
// the owner's key whose member ref matches bytes 14..18 of its record.
func (b *builder) memberDescription(raw []byte, r *rx) string {
	ref := u32(raw, 14)
	if ref == 0 {
		return ""
	}
	for _, c := range b.db.comments[r.commentKey()] {
		if (c.RecordType == 1 || c.RecordType == 2) && c.MemberRef == ref && c.Text != "" {
			return c.Text
		}
	}
	return ""
}

func radixName(i uint32) string {
	names := []string{"NullType", "General", "Binary", "Octal", "Decimal", "Hex",
		"Exponential", "Float", "ASCII", "Unicode", "Date/Time", "Date/Time (ns)", "UseTypeStyle"}
	if int(i) < len(names) {
		return names[i]
	}
	return fmt.Sprintf("Radix(%d)", i)
}

// internalName reports names Logix generates for its own bookkeeping.
func internalName(n string) bool {
	return n == "" || strings.HasPrefix(n, "$") || strings.HasPrefix(n, "__")
}

func externalAccessName(i uint32) string {
	switch i {
	case 2:
		return "Read Only"
	case 3:
		return "None"
	}
	return "Read/Write"
}

func routineTypeName(i uint16) string {
	switch i {
	case 0:
		return "TypeLess"
	case 1:
		return "RLL"
	case 2:
		return "FBD"
	case 3:
		return "SFC"
	case 4:
		return "ST"
	case 5:
		return "External"
	case 6:
		return "Encrypted"
	}
	return "TypeLess"
}

func filetime(ft uint64) string {
	if ft == 0 {
		return ""
	}
	// 100 ns ticks since 1601-01-01
	const epochDiff = 116444736000000000
	if ft < epochDiff {
		return ""
	}
	t := time.Unix(0, int64(ft-epochDiff)*100).UTC()
	if t.Year() > 9999 {
		return ""
	}
	return t.Format(time.RFC3339)
}

func dims(d [3]uint32) string {
	var parts []string
	for _, x := range d {
		if x != 0 {
			parts = append(parts, strconv.FormatUint(uint64(x), 10))
		}
	}
	return strings.Join(parts, ",")
}

func (b *builder) build() (*project.Project, error) {
	db := b.db
	var root *compsRecord
	for _, c := range db.children[0] {
		if c.RecordType == 256 {
			if root != nil {
				return nil, fmt.Errorf("more than one root controller record")
			}
			root = c
		}
	}
	if root == nil {
		return nil, fmt.Errorf("no root controller record")
	}
	p := &project.Project{}
	p.Controller.Name = root.Name

	r, err := b.rxOf(root)
	if err != nil {
		b.warnf("controller record: %v", err)
	} else {
		p.Controller.Description = b.description(r)
		if v, ok := r.attrU32(0x75); ok {
			s := fmt.Sprintf("%08X", v)
			p.Controller.SerialNumber = "16#" + s[:4] + "_" + s[4:]
		}
		p.Controller.Modified = filetime(u64(r.attr(0x66), 0))
		p.Controller.Created = filetime(u64(r.attr(0x65), 0))
		if oid, ok := r.attrU32(0x68); ok && oid != 0 && oid != 0xFFFFFFFF {
			p.Controller.MajorFaultProgram, _ = db.name(oid)
		}
		if e := r.attr(0x01); len(e) > 0x0E {
			p.Controller.Redundancy = e[0x0E] != 0
		}
		if cp := r.attr(0x6A); len(cp) > 0 {
			p.Controller.CommPath = decodeUTF16(cp)
		}
	}

	p.DataTypes = b.dataTypes(root.ObjectID)
	p.Tags = b.tagCollection(root.ObjectID, "", true)
	p.Programs = b.programs(root.ObjectID)
	p.Tasks = b.tasks(root.ObjectID)
	p.AOIs = b.aois(root.ObjectID)
	p.Modules = b.modules(root.ObjectID)

	for _, m := range p.Modules {
		if m.Name == "Local" || (m.Parent == m.Name && p.Controller.Revision == "") {
			p.Controller.Revision = m.Revision
			if p.Controller.ProcessorType == "" {
				p.Controller.ProcessorType = m.CatalogNumber
			}
		}
	}
	return p, nil
}

func (b *builder) dataTypes(ctrl uint32) []*project.DataType {
	coll := b.db.child(ctrl, "RxDataTypeCollection")
	if coll == nil {
		return nil
	}
	var out []*project.DataType
	for _, c := range b.db.children[coll.ObjectID] {
		out = append(out, b.dataType(c))
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (b *builder) dataType(c *compsRecord) *project.DataType {
	dt := &project.DataType{Name: c.Name, Class: "User", Family: "NoFamily"}
	r, err := b.rxOf(c)
	if err != nil {
		return dt
	}
	if v, ok := r.attrU32(0x6C); ok && v == 1 {
		dt.Family = "StringFamily"
	}
	if v, ok := r.attrU32(0x69); ok && v > 0 {
		dt.Class = "IO"
	}
	if v, ok := r.attrU32(0x67); ok && v&3 != 0 {
		dt.Class = "ProductDefined"
	}
	dt.Description = b.description(r)

	kids := b.db.children[c.ObjectID]
	if len(kids) != 1 {
		return dt
	}
	members := append([]*compsRecord{}, b.db.children[kids[0].ObjectID]...)
	sort.SliceStable(members, func(i, j int) bool { return members[i].Seq < members[j].Seq })

	// A BIT member points at its backing member through the backing
	// member's byte offset (0x60) in the member records.
	offsetName := map[uint32]string{}
	for i, m := range members {
		rec, ok := r.Attrs[uint32(0x6E+i)]
		if !ok {
			break
		}
		if len(rec) >= 0x70 && u32(rec, 0x6C) == 0xFFFFFFFF && u32(rec, 0x68) == 0x800 {
			offsetName[u32(rec, 0x60)] = m.Name
		}
	}
	lastHidden := ""
	for i, m := range members {
		rec, ok := r.Attrs[uint32(0x6E+i)]
		if !ok {
			break
		}
		if len(rec) >= 0x74 && u32(rec, 0x70) != 0 {
			lastHidden = m.Name
		}
		if len(rec) < 0x78 {
			dt.Members = append(dt.Members, &project.Member{Name: m.Name})
			continue
		}
		mem := &project.Member{
			Name:           m.Name,
			Dimension:      int(u32(rec, 0x5C)),
			Radix:          radixName(u32(rec, 0x54)),
			Hidden:         u32(rec, 0x70) != 0,
			ExternalAccess: externalAccessName(u32(rec, 0x74)),
		}
		mem.DataType, _ = b.db.name(u32(rec, 0x58))
		if mem.DataType == "BOOL" {
			key, v68 := u32(rec, 0x6C), u32(rec, 0x68)
			switch {
			case key != 0xFFFFFFFF:
				mem.DataType, mem.Dimension = "BIT", 0
				mem.BitNumber = int(u32(rec, 0x64))
				mem.BitTarget = offsetName[key]
			case v68 == 0:
				mem.DataType, mem.Dimension = "BIT", 0
				mem.BitNumber = int(u32(rec, 0x64))
				mem.BitTarget = lastHidden
			case v68 == 1:
				mem.DataType, mem.Dimension = "BIT", 0
				mem.BitNumber = int(u32(rec, 0x64))
				mem.BitTarget = offsetName[u32(rec, 0x60)]
			}
		}
		if mr, err := b.rxOf(m); err == nil {
			mem.Description = b.memberDescription(m.Record, mr)
		}
		dt.Members = append(dt.Members, mem)
	}
	return dt
}

// tagCollection builds the tags under owner's RxTagCollection.
func (b *builder) tagCollection(owner uint32, scope string, controller bool) []*project.Tag {
	coll := b.db.child(owner, "RxTagCollection")
	if coll == nil {
		return nil
	}
	var out []*project.Tag
	for _, c := range b.db.children[coll.ObjectID] {
		t, err := b.tag(c)
		if err != nil {
			b.warnf("tag %q: %v", c.Name, err)
			continue
		}
		if t == nil || internalName(t.Name) || strings.HasPrefix(t.Name, "Map:") {
			continue
		}
		if t.DataType == "" && t.TagType != "Alias" {
			continue
		}
		t.Scope = scope
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

func (b *builder) tag(c *compsRecord) (*project.Tag, error) {
	raw := c.Record
	t := &project.Tag{Name: c.Name, TagType: "Base", ExternalAccess: "Read/Write"}
	if len(raw) > 0x279 {
		t.ExternalAccess = externalAccessName(uint32(raw[0x278]))
		t.Constant = raw[0x279] != 0
	}
	r, err := b.rxOf(c)
	if err != nil {
		return t, nil
	}
	if r.CIPType != 0x6B && r.CIPType != 0x68 {
		return t, nil
	}

	// Comments: the tag's own description has an empty reference; others
	// describe members and bits.
	for _, cm := range b.comments(r) {
		if cm.Text == "" {
			continue
		}
		if cm.TagRef == "" || cm.TagRef == "." {
			if len(cm.Text) > len(t.Description) {
				t.Description = cm.Text
			}
			continue
		}
		if t.MemberComments == nil {
			t.MemberComments = map[string]string{}
		}
		t.MemberComments[cm.TagRef] = cm.Text
	}

	m := r.tagMain()
	if r.Legacy {
		if n := r.legacyLogicalName(); n != "" {
			t.Name = n
		}
		if m.Radix != 0 {
			t.Radix = radixName(uint32(m.Radix))
		}
		t.ExternalAccess = externalAccessName(uint32(m.ExternalAcc))
		if alias, ok := r.Attrs[0x65]; ok {
			t.TagType = "Alias"
			t.AliasFor = b.aliasPath(alias)
			return t, nil
		}
		t.DataType = b.legacyDataType(r, m)
		d := m.Dims
		if t.DataType == "BOOL" && m.RuntimeType == 0x20D3 && d[0] == 1 {
			d[0] = 32
		}
		t.Dimensions = dims(d)
		if len(r.Attrs[0x6B]) >= 4 && !strings.Contains(t.Name, ":") {
			if _, ok := r.Attrs[0x66]; ok {
				t.TagType = "Consumed"
			} else {
				t.TagType = "Produced"
			}
		}
		return t, nil
	}

	if m.DataType != 0xFFFFFFFF {
		t.DataType, _ = b.db.name(m.DataType)
	}
	if alias, ok := r.Attrs[0x65]; ok && len(alias) >= 2 {
		if path := b.aliasPath(alias); path != "" {
			t.TagType = "Alias"
			t.AliasFor = path
		}
	}
	if md := r.Attrs[0x01]; len(md) >= 2 {
		n := int(u16(md, 0))
		if 2+n <= len(md) && n > 0 {
			t.Name = string(md[2 : 2+n])
		}
	}
	t.Radix = radixName(uint32(m.Radix))
	t.Dimensions = dims(m.Dims)
	return t, nil
}

func (b *builder) aliasPath(v []byte) string {
	if len(v)%2 != 0 {
		return ""
	}
	return resolveRefs(decodeUTF16(v), func(id uint32) (string, bool) {
		c, ok := b.db.comps[id]
		if !ok {
			return "", false
		}
		if r, err := b.rxOf(c); err == nil && r.Legacy {
			if n := r.legacyLogicalName(); n != "" {
				return n, true
			}
		}
		return c.Name, true
	})
}

var atomicTypes = map[uint32]string{
	0xC1: "BOOL", 0xC2: "SINT", 0xC3: "INT", 0xC4: "DINT", 0xC5: "LINT",
	0xC6: "USINT", 0xC7: "UINT", 0xC8: "UDINT", 0xC9: "ULINT", 0xCA: "REAL", 0xCB: "LREAL",
}

func (b *builder) legacyDataType(r *rx, m tagMain) string {
	if c, ok := b.db.comps[r.ParentID]; ok {
		switch u16(c.Record, 8) {
		case 0x8D:
			return "MESSAGE"
		case 0xB0:
			return "MOTION_GROUP"
		case 0xB1:
			if m.RuntimeType&0xFF == 0xC7 {
				return "AXIS_SERVO_DRIVE"
			}
			return "AXIS_SERVO"
		}
		if dr, err := parseRx(c.Record); err == nil && dr.CIPType == 0x6A {
			if n, ok := b.db.name(dr.ParentID); ok {
				return n
			}
		}
	}
	return atomicTypes[m.RuntimeType&0xFF]
}

func (b *builder) programs(ctrl uint32) []*project.Program {
	coll := b.db.child(ctrl, "RxProgramCollection")
	if coll == nil {
		return nil
	}
	var out []*project.Program
	for _, c := range b.db.children[coll.ObjectID] {
		if c.RecordType != 256 {
			continue
		}
		out = append(out, b.program(c))
	}
	return out
}

func (b *builder) program(c *compsRecord) *project.Program {
	pr := &project.Program{Name: c.Name}
	if r, err := b.rxOf(c); err == nil {
		if oid, ok := r.attrU32(0x12D); ok && oid != 0 {
			pr.MainRoutine, _ = b.db.name(oid)
		}
		if oid, ok := r.attrU32(0x66); ok && oid != 0 {
			pr.FaultRoutine, _ = b.db.name(oid)
		}
		if e := r.attr(0x01); len(e) >= 0x28 {
			pr.Disabled = u32(e, 0x24) != 0
		}
		pr.Description = b.description(r)
	} else {
		b.warnf("program %q: %v", c.Name, err)
	}
	if coll := b.db.child(c.ObjectID, "RxRoutineCollection"); coll != nil {
		for _, rc := range b.db.children[coll.ObjectID] {
			pr.Routines = append(pr.Routines, b.routine(rc))
		}
	}
	pr.Tags = b.tagCollection(c.ObjectID, c.Name, false)
	return pr
}

func (b *builder) routine(c *compsRecord) *project.Routine {
	rt := &project.Routine{Name: c.Name}
	r, err := b.rxOf(c)
	if err != nil {
		b.warnf("routine %q: %v", c.Name, err)
		return rt
	}
	rt.Type = routineTypeName(u16(r.Main, 0x30))
	rt.Description = b.description(r)

	comments := map[int]string{}
	for _, cm := range b.comments(r) {
		if cm.RecordType == 1 && cm.RungContent != 0 && cm.ObjectID >= 1 && cm.Text != "" {
			if _, dup := comments[int(cm.ObjectID-1)]; !dup {
				comments[int(cm.ObjectID-1)] = cm.Text
			}
		}
	}
	n := 0
	for _, e := range b.db.regions[c.ObjectID] {
		text, ok := b.db.rungs[e.ObjectID]
		if !ok {
			continue
		}
		rt.Rungs = append(rt.Rungs, project.Rung{Number: n, Text: text, Comment: comments[n]})
		n++
	}
	if rt.Type == "FBD" {
		rt.Rungs = nil // the region map holds the compiled form
		rt.Sheets = b.fbd(c, r)
		return rt
	}
	if rt.Type == "TypeLess" && len(rt.Rungs) > 0 {
		rt.Type = "RLL"
	}
	if len(rt.Rungs) == 0 && (rt.Type == "ST" || rt.Type == "TypeLess") {
		if b.st == nil {
			b.st = newSTDecoder(b.db)
		}
		if lines := b.st.decode(c.ObjectID); lines != nil {
			rt.Lines = lines
			rt.Type = "ST"
		}
	}
	return rt
}

func (b *builder) programScheduleID(c *compsRecord) (uint32, bool) {
	r, err := b.rxOf(c)
	if err != nil {
		return 0, false
	}
	if r.Legacy {
		md := r.Attrs[0x01]
		if len(md) < 271 {
			return 0, false
		}
		return u32(md, 267), true
	}
	return uint32(r.CommentID), true
}

func (b *builder) tasks(ctrl uint32) []*project.Task {
	coll := b.db.child(ctrl, "RxTaskCollection")
	if coll == nil {
		return nil
	}
	sched := map[uint32]string{}
	if pc := b.db.child(ctrl, "RxProgramCollection"); pc != nil {
		for _, c := range b.db.children[pc.ObjectID] {
			if id, ok := b.programScheduleID(c); ok {
				sched[id] = c.Name
			}
		}
	}
	var out []*project.Task
	for _, c := range b.db.children[coll.ObjectID] {
		if c.RecordType != 256 {
			continue
		}
		t, err := b.task(c, sched)
		if err != nil {
			b.warnf("task %q: %v", c.Name, err)
			t = &project.Task{Name: c.Name}
		}
		out = append(out, t)
	}
	return out
}

func (b *builder) task(c *compsRecord, sched map[uint32]string) (*project.Task, error) {
	rec := c.Record
	var data []byte
	var rateOff, typeOff, prioOff, wdOff, progOff int
	inhibitUpdate := false
	if len(rec) > 0x112E {
		data = rec
		rateOff, typeOff, prioOff, wdOff, progOff = 0x106C, 0x10F6, 0x10F8, 0x110A, 0x5A
		inhibitUpdate = rec[0x112E] != 0
	} else {
		r, err := parseRx(rec)
		if err != nil {
			return nil, err
		}
		data = r.Attrs[0x01]
		if len(data) < 806 {
			return nil, fmt.Errorf("no configuration data")
		}
		rateOff, typeOff, prioOff, wdOff, progOff = 514, 652, 654, 802, 0
	}
	t := &project.Task{Name: c.Name}
	switch u16(data, typeOff) {
	case 1:
		t.Type = "EVENT"
	case 4:
		t.Type = "CONTINUOUS"
	default:
		t.Type = "PERIODIC"
	}
	if t.Type != "CONTINUOUS" {
		t.Rate = msString(u32(data, rateOff))
	}
	t.Priority = int(u16(data, prioOff))
	t.Watchdog = msString(u32(data, wdOff))
	t.InhibitUpdate = inhibitUpdate
	count := int(u16(data, progOff))
	if count > (rateOff-progOff-2)/4 {
		return nil, fmt.Errorf("too many scheduled programs (%d)", count)
	}
	for i := 0; i < count; i++ {
		if name, ok := sched[u32(data, progOff+2+i*4)]; ok {
			t.Programs = append(t.Programs, name)
		}
	}
	if r, err := parseRx(rec); err == nil {
		t.Description = b.description(r)
	}
	return t, nil
}

// msString formats microseconds as milliseconds.
func msString(us uint32) string {
	if us%1000 == 0 {
		return strconv.FormatUint(uint64(us/1000), 10)
	}
	return strconv.FormatFloat(float64(us)/1000, 'f', 3, 64)
}

func (b *builder) aois(ctrl uint32) []*project.AOI {
	coll := b.db.child(ctrl, "RxUDIDefinitionCollection")
	if coll == nil {
		return nil
	}
	var out []*project.AOI
	for _, c := range b.db.children[coll.ObjectID] {
		if c.RecordType == 256 {
			out = append(out, b.aoi(c))
		}
	}
	return out
}

func (b *builder) aoi(c *compsRecord) *project.AOI {
	a := &project.AOI{Name: c.Name, Revision: "1.0"}
	rec := c.Record
	if r, err := b.rxOf(c); err == nil {
		if e := r.attr(0x01); len(e) > 0x1D {
			a.Revision = fmt.Sprintf("%d.%d", u16(e, 0x1A), u16(e, 0x1C))
		}
		a.Description = b.description(r)
		for _, cm := range b.comments(r) {
			if cm.revision {
				a.RevisionNote = cm.Text
				break
			}
		}
	}
	if len(rec) > 0xA8 {
		if n := int(u16(rec, 0xA6)); n > 0 && 0xA8+n <= len(rec) {
			a.Vendor = string(rec[0xA8 : 0xA8+n])
		}
	}

	if coll := b.db.child(c.ObjectID, "RxTagCollection"); coll != nil {
		kids := append([]*compsRecord{}, b.db.children[coll.ObjectID]...)
		sort.SliceStable(kids, func(i, j int) bool { return kids[i].Seq < kids[j].Seq })
		for _, k := range kids {
			if k.RecordType == 512 {
				continue
			}
			if internalName(k.Name) {
				continue
			}
			m, isParam := b.aoiMember(k)
			if isParam {
				a.Parameters = append(a.Parameters, m)
			} else {
				a.LocalTags = append(a.LocalTags, m)
			}
		}
	}
	if coll := b.db.child(c.ObjectID, "RxRoutineCollection"); coll != nil {
		for _, rc := range b.db.children[coll.ObjectID] {
			a.Routines = append(a.Routines, b.routine(rc))
		}
	}
	return a
}

func (b *builder) aoiMember(c *compsRecord) (*project.AOIMember, bool) {
	raw := c.Record
	m := &project.AOIMember{Name: c.Name}
	if has(raw, 0x2A, 4) {
		m.DataType, _ = b.db.name(u32(raw, 0x2A))
	}
	if d := u32(raw, 0x1A); d != 0 {
		m.Dimensions = strconv.FormatUint(uint64(d), 10)
	}
	r, err := b.rxOf(c)
	if err != nil {
		return m, false
	}
	m.Description = b.memberDescription(raw, r)
	flags := byteAt(r.Attrs[0x01], 0x20E)
	if flags&0x0C == 0 {
		return m, false
	}
	switch flags & 0x0C {
	case 0x04:
		m.Usage = "Input"
	case 0x08:
		m.Usage = "Output"
	default:
		m.Usage = "InOut"
	}
	m.Required = flags&0x20 != 0
	m.Visible = flags&0x40 != 0
	return m, true
}

func (b *builder) modules(ctrl uint32) []*project.Module {
	coll := b.db.child(ctrl, "RxMapDeviceCollection")
	if coll == nil {
		return nil
	}
	kids := append([]*compsRecord{}, b.db.children[coll.ObjectID]...)
	sort.SliceStable(kids, func(i, j int) bool { return kids[i].Seq < kids[j].Seq })

	displayName := func(n string) string {
		if strings.HasPrefix(n, "$") && strings.HasSuffix(n, "$") {
			return "?"
		}
		return n
	}
	modName := map[uint32]string{}
	for _, k := range kids {
		if r, err := b.rxOf(k); err == nil && r.CIPType == 0x69 {
			if e := r.attr(0x01); len(e) >= 0x30 {
				modName[u32(e, 0x2C)] = displayName(k.Name)
			}
		}
	}
	var out []*project.Module
	for _, k := range kids {
		m := &project.Module{Name: displayName(k.Name)}
		out = append(out, m)
		r, err := b.rxOf(k)
		if err != nil || r.CIPType != 0x69 {
			continue
		}
		m.Description = b.description(r)
		e := r.attr(0x01)
		if len(e) < 0x30 {
			continue
		}
		m.Vendor = int(u16(e, 2))
		m.ProductType = int(u16(e, 4))
		m.ProductCode = int(u16(e, 6))
		m.Revision = fmt.Sprintf("%d.%d", e[8]&0x7F, e[9])
		if p, ok := modName[u32(e, 0x16)]; ok {
			m.Parent = p
		} else {
			m.Parent = "Local"
		}
		m.ParentPort = int(u16(e, 0x1A))
		if s := u32(e, 0x1C); s != 0xFFFFFFFF {
			m.Slot = strconv.FormatUint(uint64(s), 10)
		}
		m.MajorFault = m.Parent == m.Name
		if len(e) > 0x32 {
			if n := int(u16(e, 0x30)); n > 0 && 0x32+n <= len(e) {
				m.IPAddress = strings.TrimRight(string(e[0x32:0x32+n]), "\x00")
			}
		}
		m.CatalogNumber = catalogNumber(m.Vendor, m.ProductType, m.ProductCode)
	}
	return out
}
