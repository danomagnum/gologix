# logixmcp

A read-only [Model Context Protocol](https://modelcontextprotocol.io) server for troubleshooting Allen-Bradley ControlLogix / CompactLogix controllers with an AI agent.

It gives the agent two views of a machine and the means to connect them:

- **The program**, from a Studio 5000 project file (`.ACD`) or an export (`.L5X`): tasks, programs, routines (ladder and structured text), tags, data types, add-on instructions and I/O modules, with a cross reference of where every tag is read and written.
- **The running controller**, over EtherNet/IP: live tag values, controller status and faults, a live evaluation of any rung that shows which conditions are holding it false, and timed sampling of tags.

So the agent can take a question like *"why isn't the machine running?"* and trace the run output back through its blocking conditions to a root cause, or take *"why does the part keep overshooting?"* and sample setpoint, position and command together, then read the logic that drives them.

## Read only

The server never writes. It sends only read services to the controller (Read Tag, Get Attribute, List Identity and the tag browsing services) and never modifies the project file. Every tool is marked `readOnlyHint` for MCP clients.

## Install and run

```bash
go install github.com/danomagnum/gologix/cmd/logixmcp@latest
```

```text
logixmcp [-project Line3.ACD] [-plc 192.168.1.10] [-path 1,0] [-timeout 10s] [-v]
```

| Flag | Env | Meaning |
|---|---|---|
| `-project` | `LOGIX_PROJECT` | `.ACD` or `.L5X` file to load at start (the agent can also call `load_project`) |
| `-plc` | `LOGIX_PLC` | controller address (`host` or `host:port`); live tools are unavailable without it |
| `-path` | `LOGIX_PATH` | CIP route to the controller, default `1,0` (backplane, slot 0) |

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

## Limits

- Values are network snapshots, not scan-synchronous. A bit that changes within a scan, or a one-shot, may not be caught.
- ACD decoding is reverse engineered (see `acd/NOTICE`). It has been checked against Studio 5000 v30 to v35 files. SFC routines aren't decoded. FBD decoding has been checked against ten routines, including connectors, feedback wires, PIDE, AOI and instruction blocks. Fields it cannot decode are left empty and listed as warnings in `project_overview`.
- Structures are read member by member, using the data types from the project file; without a project, a UDT reads as raw bytes.
- AOI logic runs per instance, so rungs inside an AOI definition can't be evaluated live; evaluate the calling rung and read the instance tag's members.
