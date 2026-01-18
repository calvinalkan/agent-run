# AGENTS.md

`agent-run` executes commands in parallel, suppressing output on success and showing full output only on failure.

## Usage

```bash
agent-run "make test" "make lint" "make build"
```

## Important: `SPEC.md`

Read @SPEC.md before implementing any new features or making changes to code.

## Commands

```bash
make build   # Build binary
make test    # Run tests
make lint    # Run linters
make fmt     # Format code
make check   # Run all (vet + lint + test)
make clean   # Remove binary
```
