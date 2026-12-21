package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danomagnum/gologix/eip"
	"github.com/danomagnum/gologix/project"
	"github.com/danomagnum/gologix/server"
)

func testApp(t *testing.T) (*app, *mcpServer) {
	t.Helper()
	a := &app{plc: &plc{}}
	s := newMCPServer("logixmcp", "test", instructions, slog.New(slog.NewTextHandler(io.Discard, nil)))
	a.registerProjectTools(s)
	a.registerLiveTools(s)
	return a, s
}

// call runs a tool and returns its text, failing on a tool error unless
// wantErr.
func call(t *testing.T, s *mcpServer, name string, args any, wantErr bool) string {
	t.Helper()
	b, _ := json.Marshal(args)
	res := s.call(context.Background(), s.byName[name], b)
	text := res["content"].([]map[string]any)[0]["text"].(string)
	if isErr, _ := res["isError"].(bool); isErr != wantErr {
		t.Fatalf("%s(%s): isError=%v: %s", name, b, isErr, text)
	}
	return text
}

func machine() *project.Project {
	return &project.Project{
		Format:     "L5X",
		Controller: project.Controller{Name: "Line3"},
		Tags: []*project.Tag{
			{Name: "Start_PB", DataType: "BOOL", Description: "Start pushbutton"},
			{Name: "Stop_PB", DataType: "BOOL", Description: "Stop pushbutton (NC)"},
			{Name: "Guard_OK", DataType: "BOOL", Description: "Guard door closed"},
			{Name: "Conveyor_Run", DataType: "BOOL", Description: "Conveyor motor run command"},
			{Name: "Speed_SP", DataType: "REAL"},
			{Name: "Speed_Act", DataType: "REAL"},
			{Name: "Faults", DataType: "DINT"},
			{Name: "Dwell", DataType: "TIMER"},
		},
		Programs: []*project.Program{{
			Name: "Conveyor", MainRoutine: "Main",
			Routines: []*project.Routine{{
				Name: "Main", Type: "RLL",
				Rungs: []project.Rung{
					{Number: 0, Text: "[XIC(Start_PB),XIC(Conveyor_Run)]XIC(Stop_PB)XIC(Guard_OK)XIO(Faults.3)OTE(Conveyor_Run);", Comment: "Conveyor seal-in"},
					{Number: 1, Text: "XIC(Conveyor_Run)TON(Dwell,5000,0);"},
					{Number: 2, Text: "GRT(Speed_Act,Speed_SP)OTL(Faults.0);"},
				},
			}},
		}},
		Tasks: []*project.Task{{Name: "MainTask", Type: "CONTINUOUS", Programs: []string{"Conveyor"}}},
	}
}

func startPLC(t *testing.T, tags map[string]any) (*server.MapTagProvider, string) {
	t.Helper()
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	udp, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	prov := &server.MapTagProvider{}
	for k, v := range tags {
		prov.TagWrite(k, v)
	}
	r := server.PathRouter{}
	path, _ := eip.ParsePath("1,0")
	r.Handle(path.Bytes(), prov)
	srv := server.New(&r)
	srv.Logger = slog.New(slog.NewTextHandler(io.Discard, nil))
	go srv.Serve(tcp, udp)
	t.Cleanup(func() { tcp.Close(); udp.Close() })
	return prov, tcp.Addr().String()
}

func TestProtocol(t *testing.T) {
	_, s := testApp(t)
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"project_overview","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"bogus"}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	if err := s.serve(context.Background(), strings.NewReader(in), &out); err != nil {
		t.Fatal(err)
	}
	resp := map[string]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad line %q: %v", line, err)
		}
		id, _ := json.Marshal(m["id"])
		resp[string(id)] = m
	}
	if len(resp) != 4 {
		t.Fatalf("got %d responses: %s", len(resp), out.String())
	}
	init := resp["1"]["result"].(map[string]any)
	if init["protocolVersion"] != "2025-06-18" {
		t.Errorf("initialize = %v", init)
	}
	tools := resp["2"]["result"].(map[string]any)["tools"].([]any)
	if len(tools) < 10 {
		t.Errorf("only %d tools", len(tools))
	}
	for _, x := range tools {
		tool := x.(map[string]any)
		if tool["annotations"].(map[string]any)["readOnlyHint"] != true {
			t.Errorf("%v is not marked read only", tool["name"])
		}
	}
	// no project loaded: a tool error, not a protocol error
	if r := resp["3"]["result"].(map[string]any); r["isError"] != true {
		t.Errorf("overview without project = %v", r)
	}
	if resp["4"]["error"] == nil {
		t.Errorf("unknown method = %v", resp["4"])
	}
}

func TestProjectTools(t *testing.T) {
	a, s := testApp(t)
	a.proj = machine()
	if out := call(t, s, "project_overview", nil, false); !strings.Contains(out, "Main (RLL, 3 rungs)") {
		t.Errorf("overview: %s", out)
	}
	if out := call(t, s, "list_tags", map[string]any{"filter": "push"}, false); !strings.Contains(out, "Start_PB") || strings.Contains(out, "Guard_OK") {
		t.Errorf("list_tags: %s", out)
	}
	out := call(t, s, "find_tag_references", map[string]any{"tag": "Conveyor_Run", "access": "write"}, false)
	if !strings.Contains(out, `"total": 1`) || !strings.Contains(out, `"OTE"`) {
		t.Errorf("refs: %s", out)
	}
	if out := call(t, s, "describe_tag", map[string]any{"tag": "Faults"}, false); !strings.Contains(out, "Conveyor/Main rung 2 OTL(Faults.0)") {
		t.Errorf("describe: %s", out)
	}
	if out := call(t, s, "get_routine", map[string]any{"program": "conveyor"}, false); !strings.Contains(out, "Conveyor seal-in") {
		t.Errorf("routine: %s", out)
	}
	if out := call(t, s, "search_logic", map[string]any{"pattern": `TON\(`}, false); !strings.Contains(out, `"total": 1`) {
		t.Errorf("search: %s", out)
	}
	call(t, s, "get_routine", map[string]any{"program": "nope"}, true)
	call(t, s, "list_tags", map[string]any{"bogus": 1}, true)
}

func TestLiveTools(t *testing.T) {
	prov, addr := startPLC(t, map[string]any{
		"Start_PB": false, "Stop_PB": true, "Guard_OK": false, "Conveyor_Run": false,
		"Speed_SP": float32(100), "Speed_Act": float32(90), "Faults": int32(0),
		"Dwell.PRE": int32(5000), "Dwell.ACC": int32(0), "Dwell.EN": false, "Dwell.TT": false, "Dwell.DN": false,
	})
	a, s := testApp(t)
	a.proj = machine()
	a.plc = &plc{address: addr, path: "1,0", timeout: 5 * time.Second, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	defer a.plc.close()

	out := call(t, s, "read_tags", map[string]any{"tags": []string{"Speed_SP", "Missing_Tag"}}, false)
	if !strings.Contains(out, `"value": 100`) || !strings.Contains(out, `"tag": "Missing_Tag"`) || !strings.Contains(out, `"error"`) {
		t.Errorf("read_tags: %s", out)
	}

	// the guard is open: that is what keeps the conveyor off
	out = call(t, s, "trace_tag", map[string]any{"tag": "Conveyor_Run"}, false)
	var tr struct {
		Writers []struct {
			Evaluation project.EvalResult
		}
	}
	if err := json.Unmarshal([]byte(out), &tr); err != nil || len(tr.Writers) != 1 {
		t.Fatalf("trace: %v %s", err, out)
	}
	// the seal-in branch is false (start not pressed) and the guard is open
	ev := tr.Writers[0].Evaluation
	if strings.Join(ev.Blocking, "|") != "XIC(Start_PB) at 0.b0.0|XIC(Conveyor_Run) at 0.b1.0|XIC(Guard_OK) at 2" {
		t.Errorf("blocking = %v\n%s", ev.Blocking, ev.Annotated)
	}
	// with start pressed, only the guard stops it
	prov.TagWrite("Start_PB", true)
	out = call(t, s, "evaluate_rung", map[string]any{"program": "Conveyor", "rung": 0}, false)
	if !strings.Contains(out, `"XIC(Guard_OK) at 2"`) || strings.Contains(out, "XIC(Conveyor_Run) at") {
		t.Errorf("evaluate: %s", out)
	}
	prov.TagWrite("Guard_OK", true)
	out = call(t, s, "evaluate_rung", map[string]any{"text": "[XIC(Start_PB),XIC(Conveyor_Run)]XIC(Stop_PB)XIC(Guard_OK)OTE(Conveyor_Run);"}, false)
	if !strings.Contains(out, `"rung_result": "TRUE"`) {
		t.Errorf("evaluate text: %s", out)
	}

	out = call(t, s, "sample_tags", map[string]any{"tags": []string{"Speed_Act"}, "duration_s": 0.3, "interval_ms": 50}, false)
	if !strings.Contains(out, `"max": 90`) || !strings.Contains(out, `"rounds"`) {
		t.Errorf("sample: %s", out)
	}
}

// TestSampleACD loads a real project through the tools when the acd-tools
// sample files are available (set ACD_TESTDATA).
func TestSampleACD(t *testing.T) {
	dir := os.Getenv("ACD_TESTDATA")
	if dir == "" {
		t.Skip("set ACD_TESTDATA")
	}
	_, s := testApp(t)
	out := call(t, s, "load_project", map[string]any{"path": filepath.Join(dir, "CuteLogix.ACD")}, false)
	if !strings.Contains(out, `"CuteLogix"`) || !strings.Contains(out, "EventTask") {
		t.Errorf("load: %s", out)
	}
	out = call(t, s, "find_tag_references", map[string]any{"tag": "Branching[8]", "access": "write"}, false)
	if !strings.Contains(out, `"total": 2`) {
		t.Errorf("refs: %s", out)
	}
}

func TestFBDLive(t *testing.T) {
	_, addr := startPLC(t, map[string]any{
		"Start_OK": true, "Guard_OK": false, "Motor_Run": false,
		"BAND_01.EnableIn": true, "BAND_01.EnableOut": true,
		"BAND_01.In1": true, "BAND_01.In2": true, "BAND_01.Out": false,
	})
	a, s := testApp(t)
	a.proj = &project.Project{
		Tags: []*project.Tag{{Name: "Start_OK", DataType: "BOOL"}, {Name: "Guard_OK", DataType: "BOOL"}, {Name: "Motor_Run", DataType: "BOOL"}, {Name: "BAND_01", DataType: "FBD_BOOLEAN_AND"}},
		Programs: []*project.Program{{Name: "Motor", MainRoutine: "Logic", Routines: []*project.Routine{{
			Name: "Logic", Type: "FBD",
			Sheets: []project.FBDSheet{{
				Number: 1,
				Elements: []project.FBDElement{
					{ID: 0, Kind: "IRef", Operand: "Start_OK"}, {ID: 1, Kind: "IRef", Operand: "Guard_OK"},
					{ID: 2, Kind: "Block", Type: "BAND", Operand: "BAND_01"}, {ID: 3, Kind: "ORef", Operand: "Motor_Run"},
				},
				Wires: []project.FBDWire{
					{From: "Start_OK", To: "BAND_01.In1"}, {From: "Guard_OK", To: "BAND_01.In2"}, {From: "BAND_01.Out", To: "Motor_Run"},
				},
			}},
		}}}},
	}
	a.plc = &plc{address: addr, path: "1,0", timeout: 5 * time.Second, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	defer a.plc.close()

	out := call(t, s, "get_routine", map[string]any{"program": "Motor"}, false)
	if !strings.Contains(out, `"to": "BAND_01.In2"`) || !strings.Contains(out, `"total_wires": 3`) {
		t.Errorf("get_routine: %s", out)
	}

	out = call(t, s, "trace_tag", map[string]any{"tag": "Motor_Run"}, false)
	var tr struct {
		Writers []struct {
			Location string
			Wire     *liveWire `json:"fbd_wire"`
		}
	}
	if err := json.Unmarshal([]byte(out), &tr); err != nil || len(tr.Writers) != 1 || tr.Writers[0].Wire == nil {
		t.Fatalf("trace: %v %s", err, out)
	}
	if w := tr.Writers[0]; w.Location != "Motor/Logic sheet 1" || w.Wire.From != "BAND_01.Out" || w.Wire.FromValue != false {
		t.Errorf("writer = %+v %+v", w, w.Wire)
	}

	out = call(t, s, "evaluate_fbd", map[string]any{"program": "Motor", "routine": "Logic"}, false)
	var ev struct {
		Wires  []liveWire
		Blocks []struct {
			Operand   string
			EnableOut any `json:"enable_out"`
		}
	}
	if err := json.Unmarshal([]byte(out), &ev); err != nil || len(ev.Wires) != 3 || len(ev.Blocks) != 1 {
		t.Fatalf("evaluate_fbd: %v %s", err, out)
	}
	// the guard is open but the block still holds the old input: flagged
	if w := ev.Wires[1]; w.From != "Guard_OK" || w.FromValue != false || w.ToValue != true || w.Note == "" {
		t.Errorf("guard wire = %+v", w)
	}
	if ev.Wires[0].Note != "" || ev.Blocks[0].EnableOut != true {
		t.Errorf("wires = %+v blocks = %+v", ev.Wires, ev.Blocks)
	}
	call(t, s, "evaluate_fbd", map[string]any{"program": "Motor", "routine": "Logic", "sheet": 9}, true)
}
