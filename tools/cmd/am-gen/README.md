# <img src="https://pancsta.github.io/assets/asyncmachine-go/logo-25.png" /> /tools/cmd/am-gen

[`cd /`](/README.md)

> [!NOTE]
> **asyncmachine-go** is a declarative execution model based on AOP, actor model, and state machines.

`am-gen` will quickly bootstrap a typesafe schema file, or a Grafana dashboard for you.

```bash
$ am-gen schema-yaml schema.yml --name MyMach
```

```bash
$ am-gen schema --states State1,State2:multi \
    --inherit basic --inherit connected \
    --group Group1 --group Group2 \
    --name MyMach
```

This will create **ss_mymach.go** and, by default, **states_utils.go** in the current directory, plus
**gen/gen.go** which renders the static **states.gen.go** for `tinygo` and `noreflect` builds. These files should be
placed in `mypkg/states` (optional). Once generated, the file is edited manually. Read
[Typesafe States in /docs/manual.md](/docs/manual.md#typesafe-states) for more info.

Use `--noreflect=false` to skip the build tags, `//go:generate` directive, and the `gen/` subdirectory.

## Installation

[Download a release binary](https://github.com/pancsta/asyncmachine-go/releases/latest)

```bash
go install github.com/pancsta/asyncmachine-go/tools/cmd/am-gen@latest
```

```bash
go run github.com/pancsta/asyncmachine-go/tools/cmd/am-gen@latest
```

## Usage

```bash
am-gen generates schemas, project boilerplate, Grafana dashboards, and
	AI agent skills for asyncmachine-go state machines.

Example:
$ am-gen schema --state State1 --state State2:multi \
	--inherit basic --inherit connected \
	--group Group1 --group Group2 \
	--name MyMach

Example:
$ am-gen starter-kit schema.yml --name MyMach --uri github.com/my/project

Example:
$ am-gen schema-from-file schema.yml --name MyMach

Example:
$ am-gen grafana --IDs MyMach1,MyMach2 \
	--sync grafana-host.com

Example:
$ am-gen lint --dry-run ss_my_mach.go

Example:
$ am-gen skills -f

Example:
$ am-gen skills . -f

Valid for --inherit:
- basic
- connected
- disposed
- rpc/statesrc
- workerpool/worker
- cluster

Usage: am-gen [--version] <command> [<args>]

Options:
  --version, -v          Print version and exit
  --help, -h             display this help and exit

Commands:
  starter-kit            Generate a starter project from schema.yml / mach.yml
  schema                 Generate state schema from CLI params
  schema-from-file       Generate state schema from schema.yml / mach.yml
  grafana                Generate Grafana dashboards
  lint                   Order Schema entries according to StatesDef and add missing ones
  skills                 Generate AI agent skills
  states-file            Deprecated, use schema
```

## AI Skills

`am-gen skills [DIR]` generates the agent skill files (`am`, `am-cook`, `am-full`,
`am-mini`, `am-readme`, `am-cli`) into `DIR`, which defaults to
`$HOME/.agents/skills`. Use `-f` / `--force` to overwrite existing files.

```bash
# into $HOME/.agents/skills
$ am-gen skills -f

# into the current directory
$ am-gen skills . -f
```

The docs are embedded in the binary, so it doesn't need to run from the repo.
The `am-cli` skill needs the asyncmachine-go module to run `--help` on the CLI
tools; outside the module it is skipped.

## Lint

`am-gen lint` refactors an existing `ss_*.go` file, a directory of `ss_*.go` files, or all
`ss_*.go` files in the current directory:

- orders `am.Schema` entries according to the field order of the matching `{Name}StatesDef` struct,
  keeping comments attached to their entries,
- adds empty `{}` entries for states declared in the struct, but missing in the schema,
- leaves inherited/overridden entries (not present in the struct) at the top, in their original order.

```bash
# lint all ss_*.go files in CWD
$ am-gen lint

# lint all ss_*.go files in a directory
$ am-gen lint ./mypkg/states

# lint a single file
$ am-gen lint ss_my_mach.go

# print the result to stdout without writing
$ am-gen lint --dry-run ss_my_mach.go
```

### Lint Help

```bash
Usage: am-gen lint [--dry-run] [FILE]

Positional arguments:
  FILE                   Path to a ss_*.go file or a directory (default: CWD)
```

## Schema Files

- define state names and properties (`:auto` and `:multi`)
- easily inherit from `pkg/states`, `pkg/rpc/states`, and `pkg/x/workerpool/states`
- create own groups and inherit existing ones

### Example Schema File

```go
package states

import (
	"context"
	am "github.com/pancsta/asyncmachine-go/pkg/machine"
	ssam "github.com/pancsta/asyncmachine-go/pkg/states"
	. "github.com/pancsta/asyncmachine-go/pkg/states/global"
)

// MyMachStatesDef contains all the states of the [MyMach] state-machine.
type MyMachStatesDef struct {
	*am.StatesBase

	State1 string
	State2 string

	// inherit from BasicStatesDef
	*ssam.BasicStatesDef
	// inherit from ConnectedStatesDef
	*ssam.ConnectedStatesDef
}

// MyMachGroupsDef contains all the state groups [MyMach] state-machine.
type MyMachGroupsDef struct {
	*ssam.ConnectedGroupsDef
	Group1 S
	Group2 S
}

// MyMachSchema represents all relations and properties of [MyMachStates].
var MyMachSchema = am.Schema{}.Merge(
	// inherit from BasicSchema
	ssam.BasicSchema,
	// inherit from ConnectedSchema
	ssam.ConnectedSchema,
	am.Schema{
		ssM.State1: {},
		ssM.State2: {
			Multi: true,
		},
	},
)

// EXPORTS AND GROUPS
var (
	ssM = am.NewStates(MyMachStatesDef{})
	sgM = am.NewStateGroups(MyMachGroupsDef{
		Group1: S{},
		Group2: S{},
	}, ssam.ConnectedGroups)

	// MyMachStates contains all the states for the [MyMach] state-machine.
	MyMachStates = ssM
	// MyMachGroups contains all the state groups for the [MyMach] state-machine.
	MyMachGroups = sgM
)

// NewMyMach creates a new [MyMach] state-machine in the most basic form.
func NewMyMach(ctx context.Context) *am.Machine {
	return am.New(ctx, MyMachSchema, nil)
}
```

### Schema Help

```bash
Usage: am-gen schema [--version] [--inherit INHERIT] [--group GROUP] [--groups GROUPS] [--name NAME] [--force] [--utils] [--global] [--noreflect] [--output] [--state STATE] [--states STATES]

Options:
  --version
  --inherit INHERIT, -i INHERIT
                         Inherit from built-in state-machines: basic,disposed,connected,rpc/statesrc,workerpool/worker,cluster
  --group GROUP          Repeatable group to generate. Eg: --group Group1 --group Group2
  --groups GROUPS, -g GROUPS
                         Groups to generate. Eg: Group1,Group2
  --name NAME, -n NAME   Name of the state machine. Eg: MyMach [default: MyMach]
  --force, -f            Override output file (if any)
  --utils, -u            Generate states_utils.go in CWD. Overrides files. [default: true]
  --global               Import pkg/states/global and skip generating states_utils.go [default: true]
  --noreflect            Generate noreflect build tags and gen/ subdir [default: true]
  --output, -o           Print output to stdout
  --state STATE          Repeatable state name to generate. Eg: --state State1 --state State2:multi
  --states STATES, -s STATES
                         State names to generate. Eg: State1,State2

Global options:
  --version, -v          Print version and exit
  --help, -h             display this help and exit
```

### Schema From File Help

```bash
Usage: am-gen schema-from-file [--version] [--inherit INHERIT] [--group GROUP] [--groups GROUPS] [--name NAME] [--force] [--utils] [--global] [--noreflect] [--output] FILE

Positional arguments:
  FILE                   Path to schema.yml / mach.yml

Options:
  --version
  --inherit INHERIT, -i INHERIT
                         Inherit from built-in state-machines: basic,disposed,connected,rpc/statesrc,workerpool/worker,cluster
  --group GROUP          Repeatable group to generate. Eg: --group Group1 --group Group2
  --groups GROUPS, -g GROUPS
                         Groups to generate. Eg: Group1,Group2
  --name NAME, -n NAME   Name of the state machine. Eg: MyMach [default: MyMach]
  --force, -f            Override output file (if any)
  --utils, -u            Generate states_utils.go in CWD. Overrides files. [default: true]
  --global               Import pkg/states/global and skip generating states_utils.go [default: true]
  --noreflect            Generate noreflect build tags and gen/ subdir [default: true]
  --output, -o           Print output to stdout

Global options:
  --version, -v          Print version and exit
  --help, -h             display this help and exit
```

## Grafana Dashboard

<div align="center">
    <a href="https://pancsta.github.io/assets/asyncmachine-go/grafana.dark.png">
        <img
            src="https://pancsta.github.io/assets/asyncmachine-go/grafana.dark.png"
            alt="grafana dashboard" />
    </a>
</div>

Grafana dashboards need to be generated per "source" (e.g. process), by passing all monitored machine IDs and the source
name (`service_name` for Loki, `job` for Prometheus). It will
optionally auto-sync the dashboard using [K-Phoen/grabana](https://github.com/K-Phoen/grabana) (requires
`GRAFANA_TOKEN`).

- generates separate dashboard per source (job)
- supports [Loki and Prometheus](/pkg/telemetry/README.md)
- can sync via `GRAFANA_TOKEN` with `--grafana-url`
- automatically inherited by submachines (for automated setups)

Panels:

- Transitions
  - Number of transitions
- Errors
  - Heatmap
- Transition Mutations
  - Queue size
  - States added
  - States removed
  - States touched
- Transition Details
  - Transition ticks
  - Number of steps
  - Number of handlers
- States and Relations
  - Number of states
  - Number of relations
  - Referenced states
  - Active states
  - Inactive states
- Average Transition Time
  - Heatmap
- Log view
  - Loki logger

### Automatic Grafana Setup

See [/docs/env-configs.md](/docs/env-configs.md) for the required environment variables.

```go
import amgen "github.com/pancsta/asyncmachine-go/tools/generator"

// ...

var mach *am.Machine

// create a dedicated dashboard for [mach] and submachines
amgen.MachDashboardEnv(mach)
```

### Manual Grafana Setup

```go
import (
    amgen "github.com/pancsta/asyncmachine-go/tools/generator"
    amgencli "github.com/pancsta/asyncmachine-go/tools/generator/cli"
)

// ...

var mach *am.Machine
var service string
var url string
var token string

p := amgencli.GrafanaParams{
    Ids:        mach.Id(),
    Name:       mach.Id(),
    Folder:     "asyncmachine",
    GrafanaUrl: url,
    Token:      token,
    Source:     service,
}
t := &amgen.SyncTracer{p: p}

mach.TracerBind(t)
```

### Manual Grafana Setup (shell)

The command below will create a dashboard for machines with IDs `root,_rm-root,_rs-root-0,_rs-root-1,_rs-root-2`.
Without `--grafana-url`, it will output a JSON version of the same dashboard.

```bash
am-gen grafana \
    --name tree_state_source_root \
    --ids root,_rm-root,_rs-root-0,_rs-root-1,_rs-root-2 \
    --grafana-url http://localhost:3000 \
    --source tree_state_source_rep1
```

### Grafana Help

```bash
Usage: am-gen grafana --ids IDS [--grafana-url GRAFANA-URL] [--folder FOLDER] --name NAME --source SOURCE

Options:
  --ids IDS, -i IDS      Machine IDs (comma separated)
  --grafana-url GRAFANA-URL, -g GRAFANA-URL
                         Grafana URL to sync. Requires GRAFANA_TOKEN in CWD/.env
  --folder FOLDER, -f FOLDER
                         Dashboard folder (optional, requires --grafana-url)
  --name NAME, -n NAME   Dashboard name
  --source SOURCE, -s SOURCE
                         $source variable (service_name or job)

Global options:
  --version, -v          Print version and exit
  --help, -h             display this help and exit
```

## monorepo

- [/docs/editors](/docs/editors/README.md)

[Go back to the monorepo root](/README.md) to continue reading.
