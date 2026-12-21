# logixmcp

A [Model Context Protocol](https://modelcontextprotocol.io) server for troubleshooting Allen-Bradley ControlLogix / CompactLogix controllers with an AI agent.

It gives the agent two views of a machine and the means to connect them:

- **The program**, from a Studio 5000 project file (`.ACD`) or an export (`.L5X`): tasks, programs, routines (ladder and structured text), tags, data types, add-on instructions and I/O modules, with a cross reference of where every tag is read and written.
- **The running controller**, over EtherNet/IP: live tag values, controller status and faults, a live evaluation of any rung that shows which conditions are holding it false, and timed sampling of tags.

So the agent can take a question like *"why isn't the machine running?"* and trace the run output back through its blocking conditions to a root cause, or take *"why does the part keep overshooting?"* and sample setpoint, position and command together, then read the logic that drives them.

## Read only, unless you add HMI controls

By default the server never writes. It sends only read services to the controller (Read Tag, Get Attribute, List Identity and the tag browsing services) and never modifies the project file. Every tool is marked `readOnlyHint` for MCP clients.

The one exception is opt in: give it a file of [HMI controls](#hmi-controls) with `-hmi`, and it can operate exactly those buttons, knobs and selectors, and nothing else.

## Install and run

```bash
go install github.com/danomagnum/gologix/cmd/logixmcp@latest
```

```text
logixmcp [-project Line3.ACD] [-plc 192.168.1.10] [-path 1,0] [-timeout 10s] [-v] [-hmi controls.json] [-hmi-log writes.jsonl]
```

| Flag | Env | Meaning |
|---|---|---|
| `-project` | `LOGIX_PROJECT` | `.ACD` or `.L5X` file to load at start (the agent can also call `load_project`) |
| `-plc` | `LOGIX_PLC` | controller address (`host` or `host:port`); live tools are unavailable without it |
| `-path` | `LOGIX_PATH` | CIP route to the controller, default `1,0` (backplane, slot 0) |
| `-hmi` | `LOGIX_HMI` | JSON file of [HMI controls](#hmi-controls) the agent may operate; without it nothing is written |
| `-hmi-log` | `LOGIX_HMI_LOG` | append a JSON line for every HMI write to this file (writes are always logged to stderr) |

Register it with an MCP client as a stdio server. For Claude Code:

```bash
claude mcp add logix -- logixmcp -project /path/to/Line3.ACD -plc 192.168.1.10
```

For clients that use a JSON config:

```json
{
  "mcpServers": {
    "logix": {
      "command": "logixmcp",
      "args": ["-project", "/path/to/Line3.ACD", "-plc", "192.168.1.10", "-path", "1,0"]
    }
  }
}
```

## Tools

Program (offline, need a project file):

| Tool | What it does |
|---|---|
| `load_project` | Load an `.ACD` or `.L5X` file |
| `project_overview` | Controller, tasks and their programs, routines with language and size, unscheduled programs, AOIs, modules |
| `list_tags` | Tags filtered by scope, name/description substring or glob, data type |
| `describe_tag` | A tag's definition, alias chain, data type members, member comments, and where it is written |
| `get_data_type` | UDT / built-in / I/O type members |
| `get_routine` | Ladder rungs with comments, structured text lines, or FBD sheets: blocks, references, text boxes and wires |
| `get_aoi` | AOI parameters, local tags, routines |
| `find_tag_references` | Every read and write of a tag (members and bits included), classified by instruction |
| `search_logic` | Regex over all rungs, rung comments and ST lines |

Controller (live, need `-plc`):

| Tool | What it does |
|---|---|
| `plc_status` | Identity, status word, major/minor fault summary with recent faults and corrective actions, forces |
| `read_tags` | Current values; with a project, structures and arrays expand to their members |
| `evaluate_rung` | Reads every operand of a rung and reports power flow, each condition's state, and the blocking conditions |
| `evaluate_fbd` | Reads both ends of every wire of a function block diagram, and each block's EnableIn/EnableOut |
| `trace_tag` | Reads a tag, finds every rung, ST line or FBD wire that writes it, and evaluates each one live |
| `sample_tags` | Polls tags for up to 2 minutes; min/max (and when), mean, changes, thinned series |
| `list_plc_tags` | The controller's own tag list, for when there is no project file |

HMI controls (only with `-hmi`; see [HMI controls](#hmi-controls)):

| Tool | What it does |
|---|---|
| `list_controls` | The configured buttons, knobs and selectors, their allowed values and current values (read-only) |
| `press_button` | Writes a button's value, or pulses it |
| `set_knob` | Writes a number within the knob's range and step |
| `set_selector` | Writes one of the selector's positions, by label or number |

### Evaluating a rung

`evaluate_rung` and `trace_tag` return the rung annotated with live state, for example:

```text
[XIC(Start_PB){FALSE<-blocking} , XIC(Conveyor_Run){FALSE<-blocking}]XIC(Stop_PB){TRUE}XIC(Guard_OK){FALSE<-blocking}OTE(Conveyor_Run){in=FALSE};
```

A condition is *blocking* when it is false and must become true for the rung to be true: any false condition in series with the output, and the false conditions of a branch none of whose legs is true. Compare instructions (`EQU`, `GRT`, `LIM`, `MEQ`, ...) are evaluated from their operands; timers and counters show `PRE`/`ACC`/`DN`. AOI calls are assumed to pass rung state through, one-shots and `CMP` expressions are shown but not evaluated.

### Function block diagrams

FBD wires are given by the operands at their ends, so they can be read live and cross referenced like rung operands:

```text
sheet 1: Level_PV -> PIDE_01.PV
sheet 1: PIDE_01.CVEU -> Valve_Cmd      (an output reference: Valve_Cmd is written here)
sheet 2: Start_OK -> BAND_01.In1 (via connector c1)
```

Wires through connectors are followed to their real source, and feedback wires (which carry the previous execution's value) are marked. In an ACD the wires come from the routine's compiled form, so every pin is named exactly; the sheet drawing supplies sheets, element positions and text boxes. `evaluate_fbd` reads each wire's ends: when they differ, the block usually hasn't run since (`EnableIn` false or the routine isn't scanned).

## HMI controls

An HMI control file lists the only writes the server may make. The agent picks a control by name; it never supplies a tag address, so the file is the complete list of what can be written and to what values. See [controls.example.json](controls.example.json).

```json
{
  "buttons": [
    {"name": "reset_faults", "tag": "Program:Line.hmi_Fault_Reset", "description": "Clears latched faults.", "action": "pulse", "pulse_ms": 500},
    {"name": "comms_fail_ack", "tag": "Program:Line.hmi_Comms_Fail_Ack", "action": "set", "value": true}
  ],
  "knobs": [
    {"name": "oven_setpoint", "tag": "Program:Line.Oven_Temp_SP", "min": 150, "max": 275, "max_step": 25, "units": "F"}
  ],
  "selectors": [
    {"name": "line_mode", "tag": "Program:Line.hmi_Mode", "values": [{"value": 0, "label": "Off"}, {"value": 1, "label": "Manual"}, {"value": 2, "label": "Auto"}]}
  ]
}
```

| Kind | Writes | Fields |
|---|---|---|
| button | a BOOL | `action`: `set` writes `value` (default `true`); `pulse` writes `true`, waits `pulse_ms` (default 500, at most 10000), then writes `false`, like a momentary pushbutton |
| knob | a number | `min`, `max` (required); `max_step`, the furthest one write may move from the current value; `units` |
| selector | an integer | `values`: at least two `{"value": n, "label": "..."}` positions; the agent may give the label or the number |

Every control has a `name` (lower case letters, digits and `_`), a `tag`, and an optional `description`. Write the description for the agent: what the control does, and when it should or shouldn't be used. The agent decides from it.

**Checks.** At start the file is checked, and the server refuses to start if anything is wrong. Names must be unique; ranges must make sense; tags must not be module I/O (`Local:1:O.Data`, `Drive:O.Speed`) or an alias for it, nor (with a project) a consumed tag, whose producer would overwrite the write. Point controls at the tags the logic reads, so every write still passes through the program's interlocks. With `-project`, each tag must also exist, not be a constant or have read-only external access, and have the right type (BOOL, a number, an integer).

**Each write** is refused unless it is in range and given a `reason`. The server reads the tag first, and converts the value to the tag's live type, so a DINT is written as a DINT. It then writes, reads the tag back, and reports before → after. If the read-back doesn't match, for example because the logic overwrote the value, it says so. Writes run one at a time. If the request is cancelled during a pulse, the closing `false` is still written. Every write is logged with its time, control, tag, reason, before, written and after values.

The write tools (`press_button`, `set_knob`, `set_selector`) are marked as destructive (`readOnlyHint: false`, `destructiveHint: true`), so clients ask before running them. `list_controls` shows each control with its current value and is read-only.

Forces aren't checked: the controller can't report which tags are forced, and a project file's force table may be stale. Logix forces apply to I/O and produced/consumed data (and aliases of them), which controls aren't allowed to point at, so an ordinary internal tag can't be forced.

## Limits

- Values are network snapshots, not scan-synchronous. A bit that changes within a scan, or a one-shot, may not be caught.
- ACD decoding is reverse engineered (see `acd/NOTICE`). It has been checked against Studio 5000 v30 to v35 files. SFC routines aren't decoded. FBD decoding has been checked against ten routines, including connectors, feedback wires, PIDE, AOI and instruction blocks. Fields it cannot decode are left empty and listed as warnings in `project_overview`.
- Structures are read member by member, using the data types from the project file; without a project, a UDT reads as raw bytes.
- AOI logic runs per instance, so rungs inside an AOI definition can't be evaluated live; evaluate the calling rung and read the instance tag's members.
