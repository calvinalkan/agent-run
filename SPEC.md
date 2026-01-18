# agent-run

Execute commands silently, showing output only on failure.

**Supported platforms:** Linux, macOS (Windows not supported)

## Usage

```
agent-run [--agent[=BOOL]] [--input-json] [--version] [--help] [commands...]
```

## Input Modes

### Args (most common)

```bash
agent-run "make test" "make lint" "make build"
agent-run 'DB=postgres make test' 'DB=mysql make test'
```

### Line stdin (heredoc)

```bash
agent-run <<'EOF'
make test
make lint
DB=postgres make test
EOF
```

### Line stdin (file)

```bash
agent-run < commands.txt
```

### Line stdin (pipe)

```bash
echo -e "make test\nmake lint" | agent-run
```

### JSON stdin (custom names/env)

Requires `--input-json`.

```bash
agent-run --input-json <<'EOF'
[
  {"cmd": "make test", "name": "unit tests"},
  {"cmd": "make test", "name": "postgres", "env": {"DB": "postgres"}},
  {"cmd": "make test", "name": "mysql", "env": {"DB": "mysql"}}
]
EOF
```

```bash
echo '[{"cmd":"make test","name":"tests"},{"cmd":"make lint","name":"lint"}]' | agent-run --input-json
```

## Input Handling

```
             │ --input-json    │ otherwise      │
─────────────┼─────────────────┼────────────────│
stdin        │ parse as JSON   │ split by lines │
─────────────┼─────────────────┼────────────────│
args         │ N/A             │ each arg = cmd │
```

JSON stdin requires `--input-json`.

**Stdin limit**: 1 MB max. Larger input fails with an error.

## Features by Mode

```
             │ args         │ line stdin     │ JSON stdin              │
─────────────┼──────────────┼────────────────┼─────────────────────────│
cmd          │ ✓ arg string │ ✓ line string  │ ✓ .cmd field            │
─────────────┼──────────────┼────────────────┼─────────────────────────│
name         │ ✗ use cmd    │ ✗ use cmd      │ ✓ .name (optional)      │
─────────────┼──────────────┼────────────────┼─────────────────────────│
env          │ ✗ inline it  │ ✗ inline it    │ ✓ .env (optional)       │
```

## Output

### All Success

```txt
$ agent-run "make test" "make lint" "make build"
✅ make test (took 234ms)
✅ make lint (took 89ms)
✅ make build (took 1203ms)

3/3 commands ok (total 1203ms)
```

### Failure (Agent Mode)

When any of the following are true (or `--agent` flag):
- `CLAUDECODE`, `AGENT`, or `ANTHROPIC_CLI` env vars are set
- `agent-sandbox` is in PATH and `agent-sandbox --check` exits 0

```txt
$ agent-run "make test" "make lint"
✅ make test (took 234ms)
❌ make lint (took 89ms)
   Output saved at /tmp/agent-run/2026-01-17/a3f8b2c1 (lines=42, size=1.2K)

1/2 commands ok, 1 failed (total 234ms)
```

### Failure (Human Mode)

When no agent env vars (or `--agent=false`):

```txt
$ agent-run "make test" "make lint"
✅ make test (took 234ms)
❌ make lint (took 89ms)
   Output saved at /tmp/agent-run/2026-01-17/a3f8b2c1 (lines=42, size=1.2K)
   main.go:15:2: undefined: foo
   main.go:23:5: syntax error: unexpected }

1/2 commands ok, 1 failed (total 234ms)
```

### JSON with Custom Names

```txt
$ echo '[{"cmd":"make test","name":"unit"},{"cmd":"make lint --fix","name":"lint"}]' | agent-run --input-json
✅ unit (took 234ms)
❌ lint (took 89ms)
   cmd: make lint --fix
   Output saved at /tmp/agent-run/2026-01-17/a3f8b2c1 (lines=42, size=1.2K)

1/2 commands ok, 1 failed (total 234ms)
```

On failure with custom name: print `cmd: <command>` so agent knows what to re-run.

## Flags

```
-a, --agent[=BOOL]   Force agent mode (default: auto-detect from env)
                     --agent, --agent=true   → agent mode
                     --agent=false           → human mode
--input-json         Parse stdin as JSON
-v, --version        Print version
--help               Show help
```

## Agent Mode Detection

Agent mode is auto-detected in order:

1. **Flag override**: `--agent` or `--agent=false` takes precedence
2. **Environment variables**: `CLAUDECODE`, `AGENT`, or `ANTHROPIC_CLI` set
3. **Sandbox detection**: `agent-sandbox --check` exits 0

Sandbox detection runs only if:
- `agent-sandbox` is found in PATH
- No env vars triggered agent mode

## Parallelism

Commands run in parallel with bounded concurrency:

```
AGENT_RUN_MAX_PARALLEL=N    Override max concurrent commands (default: GOMAXPROCS)
```

- Default: `GOMAXPROCS` (typically number of CPUs)
- Capped at command count (no idle slots)
- Commands start in input order but may complete in any order
- Results are printed in original input order

```bash
# Limit to 2 concurrent commands
AGENT_RUN_MAX_PARALLEL=2 agent-run "make test" "make lint" "make build"
```

## Shell Execution

Commands are executed via `sh -c "cmd"` (POSIX).

```bash
# These all work - command spawns its own shell/interpreter:
agent-run "./my-script.sh"                  # shebang decides (#!/bin/bash)
agent-run "bash -c 'echo \$BASH_VERSION'"   # explicit bash
agent-run "python3 -c 'print(1)'"           # python
agent-run "/usr/bin/zsh -c 'echo hi'"       # explicit zsh
```

Bashisms in the command string require explicit bash:

```bash
# Fails (sh doesn't support [[)
agent-run '[[ -f file ]] && echo yes'

# Works (explicit bash)
agent-run "bash -c '[[ -f file ]] && echo yes'"
```

Scripts use their shebang - the wrapper shell doesn't matter:

```bash
agent-run "./test.sh"   # #!/bin/bash in script = runs with bash
```

**Stdin**: Child commands receive no stdin (closed). Commands that read from stdin will get EOF immediately.

## Environment Inheritance

Commands inherit the full parent environment.

```bash
# Child sees all parent env vars:
export DB=postgres
agent-run "echo \$DB"   # outputs: postgres
```

Inline env vars work (shell handles it):

```bash
agent-run 'FOO=bar echo $FOO'   # outputs: bar
```

JSON mode `.env` merges with inherited environment:

```bash
export DB=postgres
echo '[{"cmd": "echo $DB $CACHE", "env": {"CACHE": "redis"}}]' | agent-run --input-json
# child sees: DB=postgres, CACHE=redis
```

## Output Streams

- **All success**: results written to **stdout**
- **Any failure**: results written to **stderr**

This allows agents to distinguish success (stdout has content) from failure (stderr has content) at the stream level.

## Exit Codes

```
0    All commands succeeded
1    One or more commands failed
```

Individual command exit codes are not preserved - only pass/fail matters.

```bash
agent-run "exit 0" "exit 0"    # exits 0
agent-run "exit 0" "exit 1"    # exits 1
agent-run "exit 1" "exit 2"    # exits 1 (not 2)
```

## Temp Directory

Output is captured to temp files in:

```
${TMPDIR:-/tmp}/agent-run/YYYY-MM-DD/
```

- `TMPDIR` respected if set, otherwise `/tmp`
- Date-based subdirectory for easy cleanup
- On success: temp file deleted
- On failure: temp file kept (path shown in output)
- Output is streamed to the temp file with **no size limit** (not truncated); large outputs can consume significant disk space

```bash
# Example paths:
/tmp/agent-run/2026-01-17/tmp.abc123    # today, kept
/tmp/agent-run/2026-01-13/              # older than 72h, auto-deleted
```

## Process Management

### Process Groups

Each command runs in its own process group (via `setpgid`). This enables killing the entire process tree - the shell and all its descendants - with a single signal.

```
agent-run
└── sh (pgid=1001)        ← process group leader
    ├── make (pgid=1001)
    │   └── gcc (pgid=1001)
    └── tee (pgid=1001)
```

Without process groups, `kill(pid)` only kills the shell - children become orphans reparented to init. With process groups, `kill(-pgid)` kills the entire tree.

```bash
# Ctrl+C kills all processes, not just the outer shell:
agent-run "make test"  # make spawns compilers, test runners, etc.
^C                     # All descendants terminated
```

### Signal Handling

agent-run intercepts SIGINT and SIGTERM:

1. **SIGTERM** to all running process groups (graceful shutdown)
2. **Wait 500ms** for processes to flush buffers, close files, release locks
3. **SIGKILL** to process groups if still running (force kill)
4. Report which commands were interrupted

```txt
$ agent-run "sleep 10" "sleep 20"
^C
⚠️ sleep 10 (interrupted)
⚠️ sleep 20 (interrupted)

0/2 commands ok, 2 interrupted (total 142ms)
```

Processes that handle SIGTERM gracefully exit during the 500ms window. Processes that ignore SIGTERM (e.g., `trap '' TERM`) are forcefully killed after.

### Zombie Prevention

All child processes are properly waited on via `cmd.Wait()`. No zombies accumulate during execution.

## Rotation

On startup, delete date directories older than 72 hours:

```
/tmp/agent-run/
├── 2026-01-13/   # deleted (older than 72h)
├── 2026-01-15/   # kept (within retention)
└── 2026-01-17/   # kept (today)
```

- **Must not block**: runs in background goroutine
- **Must not fail**: ignore all delete errors silently
- Only matches `YYYY-MM-DD` pattern (won't delete other dirs)
- Retention: delete directories older than 72 hours
