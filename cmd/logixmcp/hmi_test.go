package main

import (
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danomagnum/gologix/project"
)

func hmiProject() *project.Project {
	return &project.Project{
		Tags: []*project.Tag{
			{Name: "Fault_Reset", DataType: "BOOL"},
			{Name: "Start_PB", DataType: "BOOL"},
			{Name: "Temp_SP", DataType: "REAL"},
			{Name: "Mode", DataType: "DINT"},
			{Name: "Speed", DataType: "REAL", ExternalAccess: "Read Only"},
			{Name: "Max_Temp", DataType: "REAL", Constant: true},
			{Name: "Valve", TagType: "Alias", AliasFor: "Local:2:O.Ch0Data"},
			{Name: "Words", DataType: "DINT", Dimensions: "4"},
			{Name: "Remote_SP", DataType: "REAL", TagType: "Consumed"},
		},
		Programs: []*project.Program{{Name: "Smoker", Tags: []*project.Tag{{Name: "Ack", DataType: "BOOL"}}}},
	}
}

func writeControls(t *testing.T, v any) string {
	t.Helper()
	b, _ := json.Marshal(v)
	if s, ok := v.(string); ok {
		b = []byte(s)
	}
	path := filepath.Join(t.TempDir(), "controls.json")
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadControls(t *testing.T) {
	good := `{
	  "buttons": [
	    {"name": "reset_faults", "tag": "Fault_Reset", "action": "pulse", "pulse_ms": 50},
	    {"name": "ack", "tag": "Program:Smoker.Ack", "action": "set"},
	    {"name": "word_bit", "tag": "Words[1].3", "action": "set", "value": false}
	  ],
	  "knobs": [{"name": "temp_sp", "tag": "Temp_SP", "min": 150, "max": 275, "max_step": 25, "units": "F"}],
	  "selectors": [{"name": "mode", "tag": "Mode", "values": [{"value": 0, "label": "Off"}, {"value": 1, "label": "Smoke"}, {"value": 2, "label": "Grill"}]}]
	}`
	cf, err := loadControls(writeControls(t, good), hmiProject())
	if err != nil {
		t.Fatal(err)
	}
	if cf.count() != 5 {
		t.Errorf("count = %d", cf.count())
	}

	bad := map[string]string{
		"io":         `{"knobs": [{"name": "v", "tag": "Local:2:O.Ch0Data", "min": 0, "max": 10}]}`,
		"io alias":   `{"knobs": [{"name": "v", "tag": "Valve", "min": 0, "max": 10}]}`,
		"missing":    `{"buttons": [{"name": "b", "tag": "Nope", "action": "set"}]}`,
		"type":       `{"buttons": [{"name": "b", "tag": "Temp_SP", "action": "set"}]}`,
		"real sel":   `{"selectors": [{"name": "s", "tag": "Temp_SP", "values": [{"value": 0, "label": "a"}, {"value": 1, "label": "b"}]}]}`,
		"read only":  `{"knobs": [{"name": "k", "tag": "Speed", "min": 0, "max": 10}]}`,
		"constant":   `{"knobs": [{"name": "k", "tag": "Max_Temp", "min": 0, "max": 10}]}`,
		"consumed":   `{"knobs": [{"name": "k", "tag": "Remote_SP", "min": 0, "max": 10}]}`,
		"range":      `{"knobs": [{"name": "k", "tag": "Temp_SP", "min": 10, "max": 10}]}`,
		"no range":   `{"knobs": [{"name": "k", "tag": "Temp_SP"}]}`,
		"dup name":   `{"buttons": [{"name": "x", "tag": "Start_PB", "action": "set"}], "knobs": [{"name": "x", "tag": "Temp_SP", "min": 0, "max": 1}]}`,
		"bad name":   `{"buttons": [{"name": "Start PB", "tag": "Start_PB", "action": "set"}]}`,
		"no action":  `{"buttons": [{"name": "b", "tag": "Start_PB"}]}`,
		"pulse val":  `{"buttons": [{"name": "b", "tag": "Start_PB", "action": "pulse", "value": true}]}`,
		"long pulse": `{"buttons": [{"name": "b", "tag": "Start_PB", "action": "pulse", "pulse_ms": 60000}]}`,
		"one value":  `{"selectors": [{"name": "s", "tag": "Mode", "values": [{"value": 0, "label": "a"}]}]}`,
		"dup value":  `{"selectors": [{"name": "s", "tag": "Mode", "values": [{"value": 0, "label": "a"}, {"value": 0, "label": "b"}]}]}`,
		"unknown":    `{"buttons": [{"name": "b", "tag": "Start_PB", "action": "set", "colour": "red"}]}`,
		"empty":      `{}`,
	}
	for name, f := range bad {
		if _, err := loadControls(writeControls(t, f), hmiProject()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// without a project only the I/O rule can be checked
	if _, err := loadControls(writeControls(t, `{"buttons": [{"name": "b", "tag": "Nope", "action": "set"}]}`), nil); err != nil {
		t.Errorf("no project: %v", err)
	}
	if _, err := loadControls(writeControls(t, bad["io"]), nil); err == nil {
		t.Errorf("no project: I/O accepted")
	}
}

func TestHMILive(t *testing.T) {
	prov, addr := startPLC(t, map[string]any{
		"Fault_Reset": false, "Start_PB": false, "Temp_SP": float32(200), "Mode": int32(0),
	})
	path := writeControls(t, `{
	  "buttons": [
	    {"name": "reset_faults", "tag": "Fault_Reset", "action": "pulse", "pulse_ms": 50},
	    {"name": "start", "tag": "Start_PB", "action": "set"}
	  ],
	  "knobs": [{"name": "temp_sp", "tag": "Temp_SP", "min": 150, "max": 275, "max_step": 25, "units": "F"}],
	  "selectors": [{"name": "mode", "tag": "Mode", "values": [{"value": 0, "label": "Off"}, {"value": 1, "label": "Smoke"}, {"value": 2, "label": "Grill"}]}]
	}`)
	cf, err := loadControls(path, hmiProject())
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "writes.jsonl")
	lf, err := os.Create(logPath)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()

	a, s := testApp(t)
	a.proj = hmiProject()
	a.plc = &plc{address: addr, path: "1,0", timeout: 5 * time.Second, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	defer a.plc.close()
	a.registerHMITools(s, &hmi{cf: cf, plc: a.plc, log: slog.New(slog.NewTextHandler(io.Discard, nil)), logFile: lf})

	// only the write tools are marked as writing
	for _, tool := range s.tools {
		write := tool.Name == "press_button" || tool.Name == "set_knob" || tool.Name == "set_selector"
		if tool.Annotations["readOnlyHint"] == write {
			t.Errorf("%s readOnlyHint = %v", tool.Name, tool.Annotations["readOnlyHint"])
		}
	}
	if !strings.Contains(strings.Join(s.byName["set_knob"].InputSchema["properties"].(map[string]any)["name"].(map[string]any)["enum"].([]string), ","), "temp_sp") {
		t.Errorf("set_knob schema doesn't list the knobs")
	}

	out := call(t, s, "list_controls", map[string]any{}, false)
	if !strings.Contains(out, `"current_value": 200`) || !strings.Contains(out, `"label": "Grill"`) {
		t.Errorf("list_controls: %s", out)
	}

	type result struct {
		Before, Written, After any
		OK                     bool
		Note                   string
	}
	parse := func(s string) result {
		t.Helper()
		var r result
		if err := json.Unmarshal([]byte(s), &r); err != nil {
			t.Fatalf("%v: %s", err, s)
		}
		return r
	}

	// set button
	r := parse(call(t, s, "press_button", map[string]any{"name": "start", "reason": "user asked to start"}, false))
	if r.Before != false || r.After != true || !r.OK {
		t.Errorf("start: %+v", r)
	}
	if v, _ := prov.TagRead("Start_PB", 1); v != true {
		t.Errorf("Start_PB = %v", v)
	}
	// pulse button ends FALSE
	r = parse(call(t, s, "press_button", map[string]any{"name": "reset_faults", "reason": "user asked to reset"}, false))
	if r.After != false || !r.OK {
		t.Errorf("reset: %+v", r)
	}
	// knob: in range and within a step
	r = parse(call(t, s, "set_knob", map[string]any{"name": "temp_sp", "value": 225, "reason": "raise setpoint"}, false))
	if r.Before != float64(200) || r.After != float64(225) || !r.OK {
		t.Errorf("knob: %+v", r)
	}
	if v, _ := prov.TagRead("Temp_SP", 1); v != float32(225) {
		t.Errorf("Temp_SP = %v (%T)", v, v)
	}
	// knob: refused, nothing written
	for _, args := range []map[string]any{
		{"name": "temp_sp", "value": 300, "reason": "x"},  // above max
		{"name": "temp_sp", "value": 275, "reason": "x"},  // step of 50
		{"name": "temp_sp", "value": 230},                 // no reason
		{"name": "temp_sp", "value": 230, "reason": "  "}, // blank reason
		{"name": "Temp_SP", "value": 230, "reason": "x"},  // a tag, not a control
	} {
		call(t, s, "set_knob", args, true)
	}
	if v, _ := prov.TagRead("Temp_SP", 1); v != float32(225) {
		t.Errorf("Temp_SP changed to %v by a refused write", v)
	}
	// selector by label and by number; the integer type is kept
	r = parse(call(t, s, "set_selector", map[string]any{"name": "mode", "value": "grill", "reason": "user picked grill"}, false))
	if r.After != float64(2) && r.After != int32(2) {
		if v, _ := prov.TagRead("Mode", 1); v != int32(2) {
			t.Errorf("mode: %+v, tag %v (%T)", r, v, v)
		}
	}
	call(t, s, "set_selector", map[string]any{"name": "mode", "value": "1", "reason": "x"}, false)
	if v, _ := prov.TagRead("Mode", 1); v != int32(1) {
		t.Errorf("Mode = %v (%T)", v, v)
	}
	call(t, s, "set_selector", map[string]any{"name": "mode", "value": "7", "reason": "x"}, true)
	call(t, s, "set_selector", map[string]any{"name": "mode", "value": "Turbo", "reason": "x"}, true)

	// every completed write is in the log, refused ones aren't
	b, _ := os.ReadFile(logPath)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 5 || !strings.Contains(lines[2], `"reason":"raise setpoint"`) {
		t.Errorf("log (%d lines):\n%s", len(lines), b)
	}
}
