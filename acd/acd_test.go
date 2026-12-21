package acd

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/danomagnum/gologix/project"
)

func utf16le(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	return b
}

// buildArchive makes an ACD archive holding the given members.
func buildArchive(t *testing.T, files map[string][]byte, order []string) []byte {
	t.Helper()
	data := []byte{0x0d, 0x0a}
	type ent struct {
		name    string
		off, ln uint32
	}
	var ents []ent
	for _, n := range order {
		ents = append(ents, ent{n, uint32(len(data)), uint32(len(files[n]))})
		data = append(data, files[n]...)
	}
	for _, e := range ents {
		rec := make([]byte, archiveDirEntrySize)
		copy(rec, utf16le(e.name))
		binary.LittleEndian.PutUint32(rec[520:], e.ln)
		binary.LittleEndian.PutUint32(rec[524:], e.off)
		data = append(data, rec...)
	}
	data = binary.LittleEndian.AppendUint32(data, uint32(len(ents)))
	data = binary.LittleEndian.AppendUint32(data, 0)
	return data
}

func TestArchive(t *testing.T) {
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	zw.Write([]byte("<xml/>"))
	zw.Close()
	data := buildArchive(t, map[string][]byte{
		"Version.Log":   []byte("hello"),
		"QuickInfo.XML": gz.Bytes(),
	}, []string{"Version.Log", "QuickInfo.XML"})

	a, err := ParseArchive(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Files) != 2 || a.Files[1].Name != "QuickInfo.XML" {
		t.Fatalf("files = %+v", a.Files)
	}
	b, err := a.File("version.log")
	if err != nil || string(b) != "hello" {
		t.Fatalf("Version.Log = %q, %v", b, err)
	}
	b, err = a.File("QuickInfo.XML")
	if err != nil || string(b) != "<xml/>" {
		t.Fatalf("QuickInfo.XML = %q, %v", b, err)
	}
	if _, err := ParseArchive([]byte("not an acd file")); err == nil {
		t.Fatal("expected error for non ACD data")
	}
}

func TestParseDat(t *testing.T) {
	hdr := make([]byte, 32)
	rec := func(id uint16, body []byte) []byte {
		b := binary.LittleEndian.AppendUint16(nil, id)
		b = binary.LittleEndian.AppendUint32(b, uint32(6+len(body)))
		return append(b, body...)
	}
	data := append(hdr, rec(recFAFA, []byte{1, 2, 3})...)
	data = append(data, rec(recFDFD, []byte{4, 5})...)
	binary.LittleEndian.PutUint32(data[8:], uint32(len(data)))
	binary.LittleEndian.PutUint32(data[12:], 32)
	recs, err := parseDat(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 || !bytes.Equal(recs[0].Buf, []byte{1, 2, 3}) || recs[1].ID != recFDFD {
		t.Fatalf("recs = %+v", recs)
	}
}

func TestResolveRefs(t *testing.T) {
	names := map[uint32]string{0x0c3b61cf: "Motor", 0x1: "Prog"}
	look := func(id uint32) (string, bool) { n, ok := names[id]; return n, ok }
	got := resolveRefs("XIC(@0c3b61cf@.Run)OTE(@deadbeef@) &00000001:x", look)
	want := "XIC(Motor.Run)OTE(@deadbeef@) Prog:x"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
}

func TestParseRxModern(t *testing.T) {
	raw := make([]byte, 82)
	binary.LittleEndian.PutUint16(raw[10:], 0x6B)
	binary.LittleEndian.PutUint16(raw[12:], 7)
	attrs := [][2]any{{uint32(1), []byte{9, 9}}, {uint32(0x12D), []byte{0xcf, 0x61, 0x3b, 0x0c}}}
	for _, a := range attrs {
		raw = binary.LittleEndian.AppendUint32(raw, a[0].(uint32))
		v := a[1].([]byte)
		raw = binary.LittleEndian.AppendUint32(raw, uint32(len(v)))
		raw = append(raw, v...)
	}
	// stored length stops four bytes short, as in real files
	binary.LittleEndian.PutUint32(raw[74:], uint32(len(raw)-78))
	binary.LittleEndian.PutUint32(raw[78:], uint32(len(attrs)))
	r, err := parseRx(raw)
	if err != nil {
		t.Fatal(err)
	}
	if r.Legacy || r.CIPType != 0x6B || r.commentKey() != 7*0x10000+0x6B {
		t.Fatalf("header = %+v", r)
	}
	if v, ok := r.attrU32(0x12D); !ok || v != 0x0c3b61cf {
		t.Fatalf("attr 0x12D = %x %v", v, ok)
	}
}

// Sample files from https://github.com/hutcheb/acd/tree/main/resources; set
// ACD_TESTDATA to that directory to run these.
func loadSample(t *testing.T, name string) *project.Project {
	t.Helper()
	dir := os.Getenv("ACD_TESTDATA")
	if dir == "" {
		dir = "testdata"
	}
	path := filepath.Join(dir, name)
	if _, err := os.Stat(path); err != nil {
		t.Skipf("%s not available (set ACD_TESTDATA)", path)
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) > 0 {
		t.Errorf("warnings: %v", p.Warnings)
	}
	return p
}

func TestSampleWithAOI(t *testing.T) {
	p := loadSample(t, "ACDTestsWithAOI.ACD")
	if p.Controller.Name != "ACDTests" || p.Controller.ProcessorType != "1756-L85E" || p.Controller.Revision != "34.11" {
		t.Errorf("controller = %+v", p.Controller)
	}
	tag := p.FindTag("DINT", "")
	if tag == nil || tag.DataType != "DINT" || tag.Description != "DINT_DESCRIPTION" {
		t.Errorf("DINT tag = %+v", tag)
	}
	alias := p.FindTag("AliasTag5000String32", "")
	if alias == nil || alias.TagType != "Alias" || alias.AliasFor != "a5000_String32.LEN" {
		t.Errorf("alias tag = %+v", alias)
	}
	if ro := p.FindTag("ReadOnly", ""); ro == nil || ro.ExternalAccess != "Read Only" {
		t.Errorf("ReadOnly tag = %+v", ro)
	}
	if c := p.FindTag("Constant", ""); c == nil || !c.Constant {
		t.Errorf("Constant tag = %+v", c)
	}

	pr := p.Program("MainProgram")
	if pr == nil || pr.MainRoutine != "MainRoutine" {
		t.Fatalf("MainProgram = %+v", pr)
	}
	if pt := p.FindTag("MainProgramLocalTag", "MainProgram"); pt == nil || pt.Scope != "MainProgram" {
		t.Errorf("program tag = %+v", pt)
	}
	mr := pr.Routine("MainRoutine")
	if mr == nil || mr.Type != "RLL" || len(mr.Rungs) != 3 {
		t.Fatalf("MainRoutine = %+v", mr)
	}
	if mr.Rungs[0].Comment != "Im a Rung Comment" || mr.Rungs[1].Text != "XIC(DINT.0)OTE(DINT.2);" {
		t.Errorf("rungs = %+v", mr.Rungs)
	}
	st := pr.Routine("STRoutine")
	if st == nil || st.Type != "ST" || len(st.Lines) == 0 || st.Lines[0] != "DINT := DINT AND UDINT; // Line 1 COmment" {
		t.Errorf("STRoutine = %+v", st)
	}

	udt := p.DataType("UDT_Test")
	if udt == nil || udt.Class != "User" || udt.Description != "UDT_Desacription" || len(udt.Members) != 4 {
		t.Fatalf("UDT_Test = %+v", udt)
	}
	if m := udt.Members[2]; m.Name != "TestBOOL" || m.DataType != "BIT" || m.BitTarget != "ZZZZZZZZZZUDT_Test1" {
		t.Errorf("TestBOOL member = %+v", m)
	}

	aoi := p.AOI("AddOnInstruction")
	if aoi == nil || aoi.Revision != "1.7" || aoi.Vendor != "ACD-TOOLS" || len(aoi.Parameters) != 2 || len(aoi.LocalTags) != 1 {
		t.Fatalf("AOI = %+v", aoi)
	}
	if len(p.Tasks) != 1 || p.Tasks[0].Type != "CONTINUOUS" || len(p.Tasks[0].Programs) != 1 {
		t.Errorf("tasks = %+v", p.Tasks)
	}
	if len(p.Modules) != 2 || p.Modules[1].CatalogNumber != "1756-EN2T" || p.Modules[1].Slot != "1" {
		t.Errorf("modules = %+v", p.Modules)
	}
}

func TestSampleCuteLogix(t *testing.T) {
	p := loadSample(t, "CuteLogix.ACD")
	if len(p.Programs) != 3 || len(p.Tasks) != 2 {
		t.Fatalf("programs %d tasks %d", len(p.Programs), len(p.Tasks))
	}
	ev := p.Tasks[1]
	if ev.Type != "EVENT" || len(ev.Programs) != 1 || ev.Programs[0] != "Duh" {
		t.Errorf("event task = %+v", ev)
	}
	// the last rung of this routine is stored as a truncated region map entry
	if r := p.Program("Instructions").Routine("R021_ForTest"); r == nil || len(r.Rungs) != 1 {
		t.Errorf("R021_ForTest = %+v", r)
	}
	b := p.Program("Branching").Routine("B001_Main")
	if b == nil || len(b.Rungs) != 11 || b.Rungs[10].Text != "JSR(B002_Timers,0);" {
		t.Errorf("B001_Main = %+v", b)
	}
	// comments of a program's routines share the program's comment key; each
	// rung comment must stay on its own routine
	for _, r := range p.Program("Instructions").Routines {
		for _, rung := range r.Rungs {
			if rung.Comment != "" && r.Name != "R020_Program_Control" {
				t.Errorf("%s rung %d has comment %q", r.Name, rung.Number, rung.Comment)
			}
		}
	}
}

// Every description and comment decoded from the ACD must match Studio
// 5000's own L5X export of the same project.
func TestSampleCommentsMatchL5X(t *testing.T) {
	p := loadSample(t, "ACDTestsWithAOI.ACD")
	l, err := project.LoadL5X(filepath.Join(os.Getenv("ACD_TESTDATA"), "ACDTestsWithAOI.L5X"))
	if err != nil {
		t.Skip(err)
	}
	comments := func(p *project.Project) map[string]string {
		out := map[string]string{}
		for _, tg := range p.AllTags() {
			if tg.Description != "" {
				out["tag "+tg.FullName()] = tg.Description
			}
			for k, v := range tg.MemberComments {
				out["member "+tg.FullName()+k] = v
			}
		}
		for _, rr := range p.Routines() {
			owner := ""
			if rr.Program != nil {
				owner = rr.Program.Name
			} else {
				owner = "AOI " + rr.AOI.Name
			}
			if d := rr.Routine.Description; d != "" {
				out["routine "+owner+"/"+rr.Routine.Name] = d
			}
			for _, rung := range rr.Routine.Rungs {
				if rung.Comment != "" {
					out[fmt.Sprintf("rung %s/%s/%d", owner, rr.Routine.Name, rung.Number)] = rung.Comment
				}
			}
		}
		for _, pr := range p.Programs {
			if pr.Description != "" {
				out["program "+pr.Name] = pr.Description
			}
		}
		return out
	}
	got, want := comments(p), comments(l)
	if len(want) < 10 {
		t.Fatalf("only %d comments in the L5X", len(want))
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: ACD %q, L5X %q", k, got[k], w)
		}
	}
	for k, g := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("%s: ACD %q, not in L5X", k, g)
		}
	}
}

func TestSampleAll(t *testing.T) {
	for _, n := range []string{"ACDTestsEmptyRedundant.ACD", "ACDTestsFilledRedundant.ACD", "ACDTestsNonRedundant.ACD", "ProjectTemplate.ACD", "Test_IO.ACD"} {
		t.Run(n, func(t *testing.T) { loadSample(t, n) })
	}
}

func TestCompileFBD(t *testing.T) {
	// as Studio 5000 compiles a sheet: inputs copied to a hidden tag, BOOL
	// wires as XIC/OTE/ATI, others as MOV, blocks run on EnableIn
	wires, types := compileFBD([]string{
		"MOV(Inputs,__l1234);",
		"OTL(BAND_01.EnableIn)XIC(__l1234.0)OTE(BAND_01.In1)ATI()XIC(Run_OK)OTE(BAND_01.In2)ATI()XIC(BAND_01.EnableIn)BAND(BAND_01);",
		"XIC(BAND_01.Out)OTE(Motor.Run)ATI();",
		"OTL(MUL_01.EnableIn)MOV(Speed,MUL_01.SourceA)start_block(MUL_01.x)MUL(MUL_01.SourceA,MUL_01.SourceB,MUL_01.Dest)end_block(MUL_01.x);",
		"MOV(MUL_01.Dest,Drive.Ref);",
	})
	var got []string
	for _, w := range wires {
		got = append(got, w.String())
	}
	want := "Inputs.0 -> BAND_01.In1|Run_OK -> BAND_01.In2|BAND_01.Out -> Motor.Run|Speed -> MUL_01.SourceA|MUL_01.Dest -> Drive.Ref"
	if strings.Join(got, "|") != want {
		t.Errorf("wires = %s", strings.Join(got, "|"))
	}
	if types["band_01"] != "BAND" || types["mul_01"] != "MUL" {
		t.Errorf("block types = %v", types)
	}
}

// The FBD routine in the sample must decode to the same wires, blocks and
// text boxes as Studio 5000's own L5X export of the project.
func TestSampleFBD(t *testing.T) {
	p := loadSample(t, "ACDTestsWithAOI.ACD")
	l, err := project.LoadL5X(filepath.Join(os.Getenv("ACD_TESTDATA"), "ACDTestsWithAOI.L5X"))
	if err != nil {
		t.Skip(err)
	}
	summary := func(p *project.Project) []string {
		r := p.Program("MainProgram").Routine("FBDRoutine")
		if r == nil || r.Type != "FBD" {
			t.Fatalf("routine = %+v", r)
		}
		var out []string
		for _, s := range r.Sheets {
			for _, w := range s.Wires {
				out = append(out, fmt.Sprintf("%d wire %s", s.Number, w))
			}
			for _, e := range s.Elements {
				out = append(out, fmt.Sprintf("%d %s %s %s @%d,%d", s.Number, e.Kind, e.Type, e.Operand, e.X, e.Y))
			}
			for _, tb := range s.TextBoxes {
				out = append(out, fmt.Sprintf("%d text %q", s.Number, tb))
			}
		}
		sort.Strings(out)
		return out
	}
	got, want := summary(p), summary(l)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("ACD:\n%s\nL5X:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(got) != 18 { // 8 wires, 9 elements, 1 text box
		t.Errorf("%d items", len(got))
	}
}

// L27.ACD is a private project (not in the repository) with nine FBD
// routines: instruction blocks (ADD, MUL, ...), AOI blocks, PIDE, a connector
// between sheets, feedback wires, and an input reference to a module alias.
func TestSampleL27FBD(t *testing.T) {
	path := "L27.ACD"
	if _, err := os.Stat(path); err != nil {
		t.Skip("L27.ACD not available")
	}
	p, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) > 0 {
		t.Errorf("warnings: %v", p.Warnings)
	}
	wires := map[string]int{}
	var special []string
	for _, rr := range p.Routines() {
		r := rr.Routine
		if r.Type != "FBD" {
			continue
		}
		wires[rr.Program.Name+"/"+r.Name] = len(r.Wires())
		for _, s := range r.Sheets {
			for _, e := range s.Elements {
				if strings.HasPrefix(e.Type, "Element(") || strings.Contains(strings.ToLower(e.Type), "block") {
					t.Errorf("%s/%s: undecoded element %+v", rr.Program.Name, r.Name, e)
				}
			}
			for _, w := range s.Wires {
				if w.Feedback || w.Via != "" || strings.Contains(w.From, "ActualDir") {
					special = append(special, fmt.Sprintf("%s %d: %s", r.Name, s.Number, w))
				}
				if strings.HasPrefix(w.From, "__") || strings.HasPrefix(w.From, "?") {
					t.Errorf("%s: unresolved wire %s", r.Name, w)
				}
			}
		}
	}
	want := map[string]int{
		"RpiTempHum1/Smoothing": 6, "Test/pideTest": 4, "Smoker/_22_Damper": 2, "Smoker/_20_PID": 32,
		"Smoker/_01_Analog_Inputs": 28, "Drillpress/Speed_Ref": 23, "Shed/Analog_Scaling": 12,
		"Garage/scaling": 5, "AccuRite/DataProcessing": 3,
	}
	for k, n := range want {
		if wires[k] != n {
			t.Errorf("%s: %d wires, want %d", k, wires[k], n)
		}
	}
	// comments: each program tag keeps its own description (they share the
	// program's comment key), and FBD text boxes decode
	if d := p.FindTag("Program:Shed.RH2", ""); d == nil || d.Description != "Outside RH" {
		t.Errorf("RH2 = %+v", d)
	}
	if d := p.FindTag("Program:Smoker.Smoker_Module", ""); d == nil || d.Description != "" {
		t.Errorf("Smoker_Module = %+v", d)
	}
	if d := p.FindTag("Program:Smoker.alarm_word", ""); d == nil || d.MemberComments[".0"] != "Fail To Ignite" && d.MemberComments["0"] != "Fail To Ignite" {
		t.Errorf("alarm_word = %+v", d)
	}
	boxes := 0
	for _, rr := range p.Routines() {
		for _, s := range rr.Routine.Sheets {
			boxes += len(s.TextBoxes)
		}
	}
	if boxes != 7 {
		t.Errorf("%d text boxes, want 7", boxes)
	}
	sort.Strings(special)
	if got := strings.Join(special, "\n"); got != strings.Join([]string{
		"Speed_Ref 2: DrillPress:I.ActualDir -> SEL_02.SelectorIn",
		"Speed_Ref 2: ESEL_01.Out -> DIV_01.SourceB (via connector GearRatio)",
		"_20_PID 1: SEL_05.Out -> SEL_05.In2 (feedback)",
		"_20_PID 1: SEL_06.Out -> SEL_06.In2 (feedback)",
		"pideTest 1: PIDE_01.CVEU -> LPF_01.In (feedback)",
	}, "\n") {
		t.Errorf("special wires:\n%s", got)
	}
}
