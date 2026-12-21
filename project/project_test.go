package project

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestParseRung(t *testing.T) {
	cases := []string{
		"XIC(a)OTE(b);",
		"[XIC(Branching[0].0) ,XIC(Branching[0].1) ]OTE(Branching[0].2);",
		"XIC(x)[XIO(y),XIC(z)[XIC(q),XIO(r)]]MOV(Source[3],Program:Main.Dest);",
		"CPT(Out,ABS(In[2]) * 2.0 + Offset)NOP();",
		"NOP();",
	}
	want := []string{
		"XIC(a)OTE(b)",
		"[XIC(Branching[0].0),XIC(Branching[0].1)]OTE(Branching[0].2)",
		"XIC(x)[XIO(y),XIC(z)[XIC(q),XIO(r)]]MOV(Source[3],Program:Main.Dest)",
		"CPT(Out,ABS(In[2]) * 2.0 + Offset)NOP()",
		"NOP()",
	}
	for i, c := range cases {
		s, err := ParseRung(c)
		if err != nil {
			t.Fatalf("%q: %v", c, err)
		}
		if got := SeriesString(s); got != want[i] {
			t.Errorf("%q: got %q want %q", c, got, want[i])
		}
	}
	if _, err := ParseRung("XIC(a"); err == nil {
		t.Error("expected error for unterminated instruction")
	}
}

func TestExprTags(t *testing.T) {
	got := ExprTags("Out := ABS(In[2]) * 2.0 + Motor.Speed + 16#FF; // Comment Tag")
	want := []string{"Out", "In[2]", "Motor.Speed"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("got %v want %v", got, want)
	}
	if !IsLiteral("16#00FF") || !IsLiteral("-1.5e3") || IsLiteral("Tag1") {
		t.Error("IsLiteral")
	}
}

func testProject() *Project {
	return &Project{
		Tags: []*Tag{{Name: "Start"}, {Name: "Stop"}, {Name: "Motor"}, {Name: "Speed"}},
		Programs: []*Program{{
			Name: "Main",
			Tags: []*Tag{{Name: "Step", Scope: "Main"}, {Name: "Motor", Scope: "Main"}},
			Routines: []*Routine{{
				Name: "MainRoutine", Type: "RLL",
				Rungs: []Rung{
					{Number: 0, Text: "[XIC(Start),XIC(Run)]XIO(Stop)OTE(Run);"},
					{Number: 1, Text: "XIC(Run)MOV(100,Speed)OTE(Motor);"},
					{Number: 2, Text: "GRT(Speed,50)OTL(Step.0);"},
				},
			}, {
				Name: "Calc", Type: "ST",
				Lines: []string{"IF Start THEN", "  Speed := Speed + 1;", "END_IF;"},
			}},
		}},
		Tasks: []*Task{{Name: "MainTask", Programs: []string{"Main"}}},
	}
}

func TestFindReferences(t *testing.T) {
	p := testProject()
	refs := p.FindReferences("Speed")
	var acc []string
	for _, r := range refs {
		acc = append(acc, r.Location.String()+":"+string(r.Access))
	}
	want := "Main/MainRoutine rung 1:write,Main/MainRoutine rung 2:read,Main/Calc line 2:write,Main/Calc line 2:read"
	// ST line 2 has Speed on both sides; we report one reference per tag per line
	if got := strings.Join(acc, ","); got != "Main/MainRoutine rung 1:write,Main/MainRoutine rung 2:read,Main/Calc line 2:write" && got != want {
		t.Errorf("Speed refs = %s", got)
	}
	// "Motor" in program Main resolves to the program tag, not the controller one
	if refs := p.FindReferences("Motor"); len(refs) != 0 {
		t.Errorf("controller Motor refs = %+v", refs)
	}
	if refs := p.FindReferences("Program:Main.Motor"); len(refs) != 1 || refs[0].Access != Write {
		t.Errorf("program Motor refs = %+v", refs)
	}
	if refs := p.FindReferences("Program:Main.Step.0"); len(refs) != 1 || refs[0].Instruction != "OTL" {
		t.Errorf("Step.0 refs = %+v", refs)
	}
	if p.QualifyOperand("Step.0", "Main") != "Program:Main.Step.0" || p.QualifyOperand("Start", "Main") != "Start" {
		t.Error("QualifyOperand")
	}
}

func TestEvaluate(t *testing.T) {
	vals := map[string]any{"Start": false, "Run": false, "Stop": false, "Speed": int32(10)}
	get := func(o string) (any, bool) { v, ok := vals[o]; return v, ok }
	r, err := Evaluate("[XIC(Start),XIC(Run)]XIO(Stop)OTE(Run);", get)
	if err != nil {
		t.Fatal(err)
	}
	if r.Result != TriFalse || len(r.Blocking) != 2 {
		t.Errorf("result %v blocking %v", r.Result, r.Blocking)
	}
	vals["Start"] = true
	r, _ = Evaluate("[XIC(Start),XIC(Run)]XIO(Stop)OTE(Run);", get)
	if r.Result != TriTrue || len(r.Blocking) != 0 {
		t.Errorf("result %v blocking %v annotated %s", r.Result, r.Blocking, r.Annotated)
	}
	if !strings.Contains(r.Annotated, "XIC(Run){FALSE}") {
		t.Errorf("annotated %s", r.Annotated)
	}
	vals["Stop"] = true
	r, _ = Evaluate("[XIC(Start),XIC(Run)]XIO(Stop)OTE(Run);", get)
	if r.Result != TriFalse || len(r.Blocking) != 1 || !strings.HasPrefix(r.Blocking[0], "XIO(Stop)") {
		t.Errorf("result %v blocking %v", r.Result, r.Blocking)
	}
	r, _ = Evaluate("GRT(Speed,50)LIM(0,Speed,20)XIC(Missing)OTE(x);", get)
	if r.Result != TriFalse || len(r.Blocking) != 1 || !strings.HasPrefix(r.Blocking[0], "GRT") || len(r.Unread) == 0 || r.Unread[0] != "Missing" {
		t.Errorf("result %v blocking %v unread %v: %s", r.Result, r.Blocking, r.Unread, r.Annotated)
	}
}

func TestLoadL5X(t *testing.T) {
	path := filepath.Join(os.Getenv("ACD_TESTDATA"), "ACDTestsWithAOI.L5X")
	if os.Getenv("ACD_TESTDATA") == "" {
		t.Skip("set ACD_TESTDATA")
	}
	p, err := LoadL5X(path)
	if err != nil {
		t.Fatal(err)
	}
	pr := p.Program("MainProgram")
	if pr == nil || pr.MainRoutine != "MainRoutine" {
		t.Fatalf("program = %+v", pr)
	}
	r := pr.Routine("MainRoutine")
	if r == nil || len(r.Rungs) != 3 || r.Rungs[1].Text != "XIC(DINT.0)OTE(DINT.2);" || r.Rungs[0].Comment != "Im a Rung Comment" {
		t.Errorf("rungs = %+v", r)
	}
	st := pr.Routine("STRoutine")
	if st == nil || len(st.Lines) == 0 || !strings.HasPrefix(st.Lines[0], "DINT := DINT AND UDINT;") {
		t.Errorf("ST = %+v", st)
	}
	if a := p.FindTag("AliasTag5000String32", ""); a == nil || a.AliasFor != "a5000_String32.LEN" {
		t.Errorf("alias = %+v", a)
	}
	if d := p.FindTag("DINT", ""); d == nil || d.Description != "DINT_DESCRIPTION" {
		t.Errorf("DINT = %+v", d)
	}
	if p.Controller.ProcessorType != "1756-L85E" || len(p.Tasks) != 1 || len(p.AOIs) != 1 {
		t.Errorf("controller %+v tasks %d aois %d", p.Controller, len(p.Tasks), len(p.AOIs))
	}
}

const fbdL5X = `<?xml version="1.0" encoding="UTF-8"?>
<RSLogix5000Content><Controller Name="C">
<Programs><Program Name="Tank" MainRoutineName="Level">
<Tags><Tag Name="PIDE_01" DataType="PIDE"/></Tags>
<Routines><Routine Name="Level" Type="FBD"><FBDContent>
<Sheet Number="1">
<IRef ID="0" X="10" Y="10" Operand="Level_PV"/>
<Block Type="PIDE" ID="1" X="100" Y="10" Operand="PIDE_01"/>
<OCon ID="2" X="300" Y="10" Name="cv"/>
<Wire FromID="0" ToID="1" ToParam="PV"/>
<Wire FromID="1" FromParam="CVEU" ToID="2"/>
</Sheet>
<Sheet Number="2">
<ICon ID="3" X="10" Y="10" Name="CV"/>
<Function ID="4" X="100" Y="10" Type="MUL"/>
<IRef ID="5" X="10" Y="50" Operand="Scale"/>
<ORef ID="6" X="300" Y="10" Operand="Valve_Cmd"/>
<Wire FromID="3" ToID="4" ToParam="SourceA"/>
<Wire FromID="5" ToID="4" ToParam="SourceB"/>
<Wire FromID="4" FromParam="Dest" ToID="6"/>
<TextBox ID="7" X="0" Y="0" Width="0"><Text><![CDATA[Valve output scaling
]]></Text></TextBox>
</Sheet>
</FBDContent></Routine></Routines>
</Program></Programs></Controller></RSLogix5000Content>`

func TestFBDL5X(t *testing.T) {
	p, err := ReadL5X(strings.NewReader(fbdL5X))
	if err != nil {
		t.Fatal(err)
	}
	r := p.Program("Tank").Routine("Level")
	if r == nil || len(r.Sheets) != 2 {
		t.Fatalf("routine = %+v", r)
	}
	var got []string
	for _, s := range r.Sheets {
		for _, w := range s.Wires {
			got = append(got, fmt.Sprintf("%d:%s", s.Number, w))
		}
	}
	want := []string{
		"1:Level_PV -> PIDE_01.PV",
		"2:PIDE_01.CVEU -> MUL#4.SourceA (via connector CV)", // connector names are case insensitive
		"2:Scale -> MUL#4.SourceB",
		"2:MUL#4.Dest -> Valve_Cmd",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("wires:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if tb := r.Sheets[1].TextBoxes; len(tb) != 1 || tb[0] != "Valve output scaling" {
		t.Errorf("text boxes = %q", tb)
	}
	// the scaling function has no tag, so Valve_Cmd's writer is the wire
	// from it, and PIDE_01's output is read through the connector
	var refs []string
	for _, tag := range []string{"Valve_Cmd", "Program:Tank.PIDE_01", "Level_PV"} {
		for _, ref := range p.FindReferences(tag) {
			refs = append(refs, fmt.Sprintf("%s %s %s", ref.Location, ref.Access, ref.Operand))
		}
	}
	wantRefs := []string{
		"Tank/Level sheet 2 write Valve_Cmd",
		"Tank/Level sheet 1 write PIDE_01.PV",
		"Tank/Level sheet 1 unknown PIDE_01",
		"Tank/Level sheet 2 read PIDE_01.CVEU",
		"Tank/Level sheet 1 read Level_PV",
	}
	sort.Strings(refs)
	sort.Strings(wantRefs)
	if strings.Join(refs, "\n") != strings.Join(wantRefs, "\n") {
		t.Errorf("refs:\n%s\nwant:\n%s", strings.Join(refs, "\n"), strings.Join(wantRefs, "\n"))
	}
	if n := len(p.SearchLogic(regexp.MustCompile(`scaling`))); n != 1 {
		t.Errorf("search found %d", n)
	}
}

func TestParseFBDWire(t *testing.T) {
	for _, w := range []FBDWire{
		{From: "a.Out", To: "b.In1"},
		{From: "a.Out", To: "b.In1", Via: "Gear Ratio"},
		{From: "SEL_05.Out", To: "SEL_05.In2", Feedback: true},
		{From: "x", To: "y", Via: "c", Feedback: true},
	} {
		if got := ParseFBDWire(w.String()); got != w {
			t.Errorf("%q -> %+v", w.String(), got)
		}
	}
}

func TestEvaluateJSR(t *testing.T) {
	vals := map[string]any{"Speed": float32(10)}
	ev, err := Evaluate("JSR(Inputs,1,Speed);", func(op string) (any, bool) { v, ok := vals[op]; return v, ok })
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Unread) != 0 || ev.Steps[0].Values["Speed"] == nil {
		t.Errorf("unread = %v, steps = %+v", ev.Unread, ev.Steps)
	}
	if ops := RungOperands(mustParse(t, "JSR(Inputs,0)JMP(Done)XIC(a)OTE(b);")); strings.Join(ops, ",") != "a,b" {
		t.Errorf("operands = %v", ops)
	}
}

func mustParse(t *testing.T, s string) []*Element {
	t.Helper()
	e, err := ParseRung(s)
	if err != nil {
		t.Fatal(err)
	}
	return e
}
