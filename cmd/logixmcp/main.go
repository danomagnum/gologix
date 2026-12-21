// Command logixmcp is a Model Context Protocol server for
// troubleshooting Allen-Bradley Logix controllers with an AI agent.
//
// It gives the agent two views of a machine:
//
//   - the program, from a Studio 5000 project (.ACD) or export (.L5X):
//     tasks, programs, routines (ladder and structured text), tags, data
//     types, AOIs and modules, plus a cross reference of where each tag is
//     read and written;
//   - the running controller, over EtherNet/IP: live tag values, controller
//     status and faults, a live evaluation of any rung showing which
//     conditions are blocking it, and timed sampling of tags.
//
// Together these let an agent work questions such as "why isn't the
// machine running?" (trace the run output back through its blocking
// conditions) or "why does the part keep overshooting?" (sample setpoint,
// position and command, then read the logic that drives them).
//
// By default nothing it does changes the controller or the files: it only
// reads. With -hmi it can also operate a fixed list of HMI controls
// (buttons, knobs and selectors) from a JSON file, each limited to its own
// tag and values; see hmi.go.
//
// Usage:
//
//	logixmcp [-project file.ACD|file.L5X] [-plc 192.168.1.10] [-path 1,0] [-hmi controls.json] [-hmi-log writes.jsonl]
//
// Register it with an MCP client as a stdio server, for example in Claude
// Code:
//
//	claude mcp add logix -- logixmcp -project /path/Line3.ACD -plc 10.0.0.5
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
)

const instructions = `Read-only tools for troubleshooting an Allen-Bradley Logix PLC.

Offline tools read the program from a project file (.ACD or .L5X): project_overview, list_tags, describe_tag, get_data_type, get_routine, get_aoi, find_tag_references, search_logic. Load a file with load_project if none is loaded.
Live tools read the running controller: plc_status, read_tags, evaluate_rung, evaluate_fbd, trace_tag, sample_tags, list_plc_tags.

Suggested approach for "why isn't X happening":
1. plc_status: is the controller faulted, are forces installed, are I/O connections faulted?
2. Find the tag that commands X (list_tags with a keyword, describe_tag).
3. trace_tag on it: shows every rung that writes it, evaluated live, with the blocking conditions.
   If the writer is a function block diagram wire, evaluate_fbd on that routine shows every wire and block live; follow the block inputs back.
4. trace_tag each blocking condition in turn until you reach a physical input, a fault, or an operator/HMI command. Report the chain.

For dynamic problems (overshoot, oscillation, chattering), find the setpoint, feedback and output tags, read the logic that computes the output (find_tag_references access=write, get_routine), then sample_tags them together and compare against the logic (deadbands, gains, timers, decel points).

Values are snapshots over the network; the controller scans many times between reads. Program tags are addressed as Program:<program>.<tag>.`

const hmiInstructions = `

HMI controls are configured: list_controls shows them. press_button, set_knob and set_selector write to the running machine. Use them only when the user asks for that change or agrees to it after you say what you will write and why; never write to test a theory. Before writing, read the logic that uses the tag (find_tag_references) so you know what the write will do, and afterwards check the result (read_tags, trace_tag). Give every write a reason; it is logged.`

func main() {
	projectPath := flag.String("project", os.Getenv("LOGIX_PROJECT"), "project file to load (.ACD or .L5X); env LOGIX_PROJECT")
	plcAddr := flag.String("plc", os.Getenv("LOGIX_PLC"), "controller IP address or host; env LOGIX_PLC")
	plcPath := flag.String("path", envOr("LOGIX_PATH", "1,0"), "CIP route to the controller, e.g. 1,0 for slot 0; env LOGIX_PATH")
	timeout := flag.Duration("timeout", 10*time.Second, "socket timeout for controller requests")
	verbose := flag.Bool("v", false, "log debug messages to stderr")
	hmiPath := flag.String("hmi", os.Getenv("LOGIX_HMI"), "JSON file of HMI controls (buttons, knobs, selectors) the agent may operate; without it nothing is ever written; env LOGIX_HMI")
	hmiLog := flag.String("hmi-log", os.Getenv("LOGIX_HMI_LOG"), "append a JSON line for every HMI write to this file; env LOGIX_HMI_LOG")
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	// stdout carries the protocol; logs go to stderr
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	a := &app{plc: &plc{address: *plcAddr, path: *plcPath, timeout: *timeout, log: log}}
	if *projectPath != "" {
		p, err := loadProjectFile(*projectPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "logixmcp: %v\n", err)
			os.Exit(1)
		}
		a.proj = p
		log.Info("loaded project", "path", *projectPath, "programs", len(p.Programs), "tags", len(p.AllTags()), "warnings", len(p.Warnings))
	}

	var h *hmi
	if *hmiPath != "" {
		cf, err := loadControls(*hmiPath, a.proj)
		if err != nil {
			fmt.Fprintf(os.Stderr, "logixmcp: %v\n", err)
			os.Exit(1)
		}
		h = &hmi{cf: cf, plc: a.plc, log: log}
		if *hmiLog != "" {
			f, err := os.OpenFile(*hmiLog, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
			if err != nil {
				fmt.Fprintf(os.Stderr, "logixmcp: %v\n", err)
				os.Exit(1)
			}
			defer f.Close()
			h.logFile = f
		}
		if a.proj == nil {
			log.Warn("HMI control tags not checked against a project (no -project); types are checked when written")
		}
		log.Info("HMI controls loaded", "path", *hmiPath, "buttons", len(cf.Buttons), "knobs", len(cf.Knobs), "selectors", len(cf.Selectors))
	}

	inst := instructions
	if h != nil {
		inst += hmiInstructions
	}
	s := newMCPServer("logixmcp", "0.1.0", inst, log)
	a.registerProjectTools(s)
	a.registerLiveTools(s)
	if h != nil {
		a.registerHMITools(s, h)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	err := s.serve(ctx, os.Stdin, os.Stdout)
	a.plc.close()
	if err != nil {
		log.Error("serve", "err", err)
		os.Exit(1)
	}
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
