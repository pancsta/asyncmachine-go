# Env Configs

## Supported Env Variables

```bash

### ### ###
### MACHINE
### ### ###

# enable a simple debugging mode:
# - long timeouts
# - disables panicking to Exception
# - validate handler and state names
AM_DEBUG=1

# address of a running am-dbg instance
# "1" expands to localhost:6831
# defaults to ""
AM_DBG_ADDR=1

# disable collecting stack traces
# defaults to ""
AM_DBG_NO_TRACE=1

# enable a healthcheck ticker for every debugged machine
# defaults to ""
AM_HEALTHCHECK=1

# machine text log level
# "0" | "" LogNothing (default)
# "1" LogExternal
# "2" LogChanges
# "3" LogOps (needed by am-dbg)
# "4" LogDecisions
# "5" LogEverything
AM_LOG=3

# print machine log to stdout
# defaults to ""
AM_LOG_PRINT=1

# enable all the features of semantic logging and transition steps, excluding the log level
# "1" | "" (default)
AM_LOG_FULL=1

# log transition steps
# "1" | "" (default)
AM_LOG_STEPS=1

# log graph structure (mut traces, pipes, etc). See /pkg/machine.(*SemLogger).EnableGraph.
# "1" | "" (default)
AM_LOG_GRAPH=1

# logs Can methods. See /pkg/machine.(*SemLogger).EnableCan.
# "1" | "" (default)
AM_LOG_CHECKS=1

# logs queued mutations. See /pkg/machine.(*SemLogger).EnableQueued.
# "1" | "" (default)
AM_LOG_QUEUED=1

# logs mutation args. See /pkg/machine.(*SemLogger).EnableArgs.
# "1" | "" (default)
AM_LOG_ARGS=1

# logs When methods. See /pkg/machine.(*SemLogger).EnableWhen.
# "1" | "" (default)
AM_LOG_WHEN=1

# logs state contexts. See /pkg/machine.(*SemLogger).EnableStateCtx.
# "1" | "" (default)
AM_LOG_STATE_CTX=1

# enable file logging (use machine ID as name)
# defaults to ""
AM_LOG_FILE=1

# detect evals directly in handlers (use in tests)
# defaults to ""
AM_DETECT_EVAL=1

# single flag to activate debugging in tests
# defaults to ""
AM_TEST_DEBUG=1

### ### ###
### TESTS
### ### ###

# RPC port on a remote worker to connect to
AM_DBG_WORKER_RPC_ADDR=localhost:53480

# am-dbg telemetry port on a remote worker to connect to
AM_DBG_WORKER_TELEMETRY_ADDR=localhost:53470

### ### ###
### TELEMETRY
### ### ###

# telemetry source (service / job)
# defaults to ""
AM_SERVICE=

# prometheus address, requires AM_SERVICE
# defaults to ""
AM_PROM_PUSH_URL=http://localhost:9091
# grafana address, required for automatic dashboards
# defaults to ""
AM_GRAFANA_URL=http://localhost:3000
# grafana API token, required for automatic dashboards
# defaults to ""
AM_GRAFANA_TOKEN=secret

# export Otel traces for states and submachines, requires AM_SERVICE
# defaults to ""
AM_OTEL_TRACE=1
# create additional Otel traces for transitions
# defaults to ""
AM_OTEL_TRACE_TXS=1
# include logged arguments as traces tags
# defaults to ""
AM_OTEL_TRACE_ARGS=1
# skip traces for auto transitions
# defaults to ""
AM_OTEL_TRACE_NOAUTO=
# limit traced states to allowlist
# eg "machId:StateName,StateName2"
AM_OTEL_TRACE_ALLOW_STATES=
# single regexp to allow tracing states, eg "^mach-id:Foo"
AM_OTEL_TRACE_ALLOW_STATES_RE=
# skip tracing states, takes preceding before [AllowStates]
# eg "machId:StateName,StateName2"
AM_OTEL_TRACE_SKIP_STATES=
# single regexp to skip tracing states, eg "^mach-id:Foo"
AM_OTEL_TRACE_SKIP_STATES_RE=
# prefix of stack traces to remove
# defaults to ""
AM_TRACE_FILTER=
# destination address for Otel traces
# defaults to "localhost:4317"
# OTEL_EXPORTER_OTLP_TRACES_ENDPOINT=http://localhost:4317

# export logs to Loki, requires AM_SERVICE
# defaults to ""
AM_LOKI_ADDR=localhost:3100

# replace hostname in machine names
# defaults to ""
AM_HOSTNAME=fakehost

### ### ###
### RPC
### ### ###

# print log msgs from the RPC server
# defaults to ""
AM_RPC_LOG_SERVER=1

# print log msgs from the RPC client
# defaults to ""
AM_RPC_LOG_CLIENT=1

# print log msgs from the RPC muxer
# defaults to ""
AM_RPC_LOG_MUX=1

# expose RPC and am-relay components via am-dbg (requires AM_DBG_ADDR) and Otel (requires AM_OTEL_TRACE)
# defaults to ""
AM_RPC_DBG=1

### ### ###
### AM-RELAY
### ### ###

# comma-separated allowed WebSocket origins
# defaults to ""
AM_RELAY_ACL_WS_ORIGIN=http://localhost:8080,https://example.com

# comma-separated allowed machine IDs
# defaults to ""
AM_RELAY_ACL_MACH_ID=relay,browser-1

# comma-separated allowed API keys
# defaults to ""
AM_RELAY_ACL_API_KEY=secret-1,secret-2

### ### ###
### WORKERPOOL
### ### ###

# print log msgs from the workerpool supervisor
# defaults to ""
AM_WORKERPOOL_LOG_SUPERVISOR=1

# print log msgs from the workerpool client
# defaults to ""
AM_WORKERPOOL_LOG_CLIENT=1

# print log msgs from the workerpool worker
# defaults to ""
AM_WORKERPOOL_LOG_WORKER=1

### ### ###
### PUB SUB
### ### ###

# print log msgs from PubSub
# defaults to ""
AM_PUBSUB_LOG=1

# expose remote PubSub workers via am-dbg (requires AM_DBG_ADDR)
# defaults to ""
AM_PUBSUB_DBG=1

### ### ###
### REPL
### ### ###

# REPL address to listen on.
# "1" expands to 127.0.0.1:0.
# defaults to ""
AM_REPL_ADDR=1

# REPL address file dir path (for `$AM_REPL_DIR/mach-id.addr`). Optional.
# defaults to ""
AM_REPL_DIR=tmp
```

## Loading Configs

```bash
env (cat config/env/debug-telemetry.env) task my-task
```
