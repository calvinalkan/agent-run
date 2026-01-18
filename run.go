package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"syscall"
	"time"
)

const (
	maxStdinBytes     = 1 << 20
	maxParallelEnvVar = "AGENT_RUN_MAX_PARALLEL"
	rotationRetention = 72 * time.Hour
)

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, env []string, sigChan <-chan os.Signal) int {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		fmt.Fprintf(stderr, "agent-run: unsupported platform %q (linux and darwin only)\n", runtime.GOOS)

		return 1
	}

	// Parse flags
	flags, flagErr := parseFlags(args, env)
	if flagErr != nil {
		fmt.Fprintf(stderr, "agent-run: error: %s\n", flagErr)

		return 1
	}

	if flags.showHelp {
		printHelp(stdout)

		return 0
	}

	if flags.showVersion {
		fmt.Fprintln(stdout, versionString())

		return 0
	}

	now := time.Now()

	// Get temp directory and today's date
	tmpBase := getTempBase(env)
	today := now.Format(time.DateOnly)
	todayDir := filepath.Join(tmpBase, today)

	// Rotate old directories in background (non-blocking)
	go rotateOldDirs(tmpBase, now)

	// Parse commands from args or stdin
	commands, err := parseCommands(flags.args, stdin, flags.inputJSON)
	if err != nil {
		fmt.Fprintf(stderr, "agent-run: error: %s\n", err)

		return 1
	}

	if len(commands) == 0 {
		fmt.Fprintln(stderr, "agent-run: error: no commands provided (see --help)")

		return 1
	}

	// Ensure today's directory exists
	mkErr := os.MkdirAll(todayDir, 0o700)
	if mkErr != nil {
		fmt.Fprintf(stderr, "agent-run: error: creating temp dir: %s\n", mkErr)

		return 1
	}

	// Set up cancellable context for signal handling
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if sigChan != nil {
		go func() {
			<-sigChan
			cancel()
		}()
	}

	// Check sandbox for agent mode if not explicitly set
	if !flags.agentModeSet {
		inSandbox, sandboxErr := checkSandbox(ctx, env)
		if sandboxErr != nil {
			fmt.Fprintf(stderr, "agent-run: error: %s\n", sandboxErr)

			return 1
		}

		if inSandbox {
			flags.agentMode = true
		}
	}

	// Execute commands in parallel
	start := time.Now()
	results, execErr := executeCommands(ctx, commands, env, todayDir)
	totalDuration := time.Since(start)

	if execErr != nil {
		fmt.Fprintf(stderr, "agent-run: error: %s\n", execErr)

		return 1
	}

	// Return exit code
	exitCode := 0

	for _, result := range results {
		if !result.Success {
			exitCode = 1

			break
		}
	}

	// Write failures to stderr so agents can read stdout for success-only signals.
	outputWriter := stdout
	if exitCode != 0 {
		outputWriter = stderr
	}

	// Print results
	printResults(outputWriter, results, flags.agentMode, totalDuration)

	return exitCode
}

func parseFlags(args []string, env []string) (flagResult, error) {
	result := flagResult{
		agentMode:    hasAgentEnvVar(env),
		agentModeSet: hasAgentEnvVar(env), // Track if explicitly set
		args:         make([]string, 0, len(args)),
	}

	for i := range args {
		arg := args[i]

		switch {
		case arg == "--":
			result.args = append(result.args, args[i+1:]...)

			return result, nil
		case arg == "-h" || arg == "--help":
			result.showHelp = true
		case arg == "-v" || arg == "--version":
			result.showVersion = true
		case arg == "-a" || arg == "--agent":
			result.agentMode = true
			result.agentModeSet = true
		case arg == "--agent=true":
			result.agentMode = true
			result.agentModeSet = true
		case arg == "--agent=false":
			result.agentMode = false
			result.agentModeSet = true
		case arg == "--input-json":
			result.inputJSON = true
		case strings.HasPrefix(arg, "--agent="):
			value := strings.TrimPrefix(arg, "--agent=")
			switch value {
			case "true":
				result.agentMode = true
				result.agentModeSet = true
			case "false":
				result.agentMode = false
				result.agentModeSet = true
			default:
				return flagResult{}, fmt.Errorf("invalid value for --agent: %s", value)
			}
		case strings.HasPrefix(arg, "-"):
			return flagResult{}, fmt.Errorf("unknown flag: %s", arg)
		default:
			result.args = append(result.args, arg)
		}
	}

	return result, nil
}

func hasAgentEnvVar(env []string) bool {
	for _, envVar := range env {
		parts := strings.SplitN(envVar, "=", 2)
		if len(parts) < 1 {
			continue
		}

		key := parts[0]
		if key == "CLAUDECODE" || key == "AGENT" || key == "ANTHROPIC_CLI" {
			return true
		}
	}

	return false
}

func lookupEnv(env []string, key string) (string, bool) {
	prefix := key + "="
	for _, envVar := range env {
		if value, ok := strings.CutPrefix(envVar, prefix); ok {
			return value, true
		}
	}

	return "", false
}

func maxParallelism(env []string, commandCount int) (int, error) {
	if commandCount <= 0 {
		return 0, nil
	}

	maxParallel := max(runtime.GOMAXPROCS(0), 1)

	if value, ok := lookupEnv(env, maxParallelEnvVar); ok && value != "" {
		parsed, err := strconv.Atoi(value)
		if err != nil || parsed < 1 {
			return 0, fmt.Errorf("%s must be a positive integer", maxParallelEnvVar)
		}

		maxParallel = parsed
	}

	if maxParallel > commandCount {
		maxParallel = commandCount
	}

	return maxParallel, nil
}

// checkSandbox returns (inSandbox, error). Error is non-nil if check timed out.
func checkSandbox(ctx context.Context, env []string) (bool, error) {
	// Find PATH from environment
	pathEnv := ""

	for _, e := range env {
		if after, ok := strings.CutPrefix(e, "PATH="); ok {
			pathEnv = after

			break
		}
	}

	if pathEnv == "" {
		return false, nil
	}

	// Look for agent-sandbox in PATH
	sandboxPath := ""

	for _, dir := range filepath.SplitList(pathEnv) {
		candidate := filepath.Join(dir, "agent-sandbox")
		info, statErr := os.Stat(candidate)

		if statErr == nil && !info.IsDir() {
			sandboxPath = candidate

			break
		}
	}

	if sandboxPath == "" {
		return false, nil
	}

	// Run agent-sandbox --check with 2s timeout
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, sandboxPath, "--check")
	cmd.Env = env
	err := cmd.Run()

	if ctx.Err() == context.DeadlineExceeded {
		return false, errors.New("agent-sandbox --check timed out")
	}

	return err == nil, nil
}

func printHelp(writer io.Writer) {
	help := `Usage: agent-run [options] [commands...]

Execute commands in parallel, showing output only on failure.

Options:
  -a, --agent[=BOOL]   Force agent mode (default: auto-detect from env)
                       --agent, --agent=true   → agent mode
                       --agent=false           → human mode
  --input-json         Parse stdin as JSON
  -v, --version        Print version
  --help               Show this help

Input modes:
  Arguments:           agent-run "make test" "make lint"
  Line stdin:          echo -e "make test\nmake lint" | agent-run
  JSON stdin:          echo '[{"cmd":"make test","name":"tests"}]' | agent-run --input-json

Examples:
  agent-run "make test" "make lint" "make build"
  agent-run 'DB=postgres make test' 'DB=mysql make test'
  agent-run < commands.txt
  agent-run <<'EOF'
  make test
  make lint
  EOF
`
	fmt.Fprint(writer, help)
}

func getTempBase(env []string) string {
	for _, envVar := range env {
		if after, ok := strings.CutPrefix(envVar, "TMPDIR="); ok {
			return filepath.Join(after, "agent-run")
		}
	}

	return filepath.Join(os.TempDir(), "agent-run")
}

func rotateOldDirs(baseDir string, now time.Time) {
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return // Ignore errors
	}

	datePattern := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	cutoff := now.Add(-rotationRetention)

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}

		name := entry.Name()
		if !datePattern.MatchString(name) {
			continue
		}

		parsed, parseErr := time.ParseInLocation(time.DateOnly, name, now.Location())
		if parseErr != nil {
			continue
		}

		if !parsed.Before(cutoff) {
			continue
		}

		_ = os.RemoveAll(filepath.Join(baseDir, name))
	}
}

func readAllLimited(reader io.Reader, limit int64) ([]byte, error) {
	limited := io.LimitReader(reader, limit+1)

	data, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("reading stdin: %w", err)
	}

	if int64(len(data)) > limit {
		return nil, fmt.Errorf("stdin exceeds %d bytes", limit)
	}

	return data, nil
}

func parseCommands(args []string, stdin io.Reader, inputJSON bool) ([]command, error) {
	// If we have args, use them directly
	if len(args) > 0 {
		commands := make([]command, 0, len(args))
		for _, arg := range args {
			commands = append(commands, command{Cmd: arg, Name: arg})
		}

		return validateCommands(commands)
	}

	// Check if stdin has data
	if stdin == nil {
		return nil, nil
	}

	// Skip reading if stdin is a TTY (would block waiting for input)
	if file, ok := stdin.(*os.File); ok {
		stat, statErr := file.Stat()
		if statErr == nil && (stat.Mode()&os.ModeCharDevice) != 0 {
			return nil, nil
		}
	}

	// Read all stdin (bounded)
	data, err := readAllLimited(stdin, maxStdinBytes)
	if err != nil {
		return nil, err
	}

	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, nil
	}

	var (
		commands []command
		parseErr error
	)

	if inputJSON {
		commands, parseErr = parseJSONCommands(trimmed)
	} else {
		commands, parseErr = parseLineCommands(trimmed)
	}

	if parseErr != nil {
		return nil, parseErr
	}

	return validateCommands(commands)
}

func validateCommands(commands []command) ([]command, error) {
	for i, cmd := range commands {
		if strings.TrimSpace(cmd.Cmd) == "" {
			return nil, fmt.Errorf("command %d has empty cmd", i+1)
		}
	}

	return commands, nil
}

func parseJSONCommands(data string) ([]command, error) {
	var commands []command

	decoder := json.NewDecoder(strings.NewReader(data))
	decoder.DisallowUnknownFields()

	err := decoder.Decode(&commands)
	if err != nil {
		return nil, fmt.Errorf("parsing JSON: %w", err)
	}

	var extra any

	err = decoder.Decode(&extra)
	if err != io.EOF {
		if err == nil {
			return nil, errors.New("parsing JSON: unexpected trailing content")
		}

		return nil, fmt.Errorf("parsing JSON: %w", err)
	}

	// Set Name to Cmd if not provided
	for i := range commands {
		if commands[i].Name == "" {
			commands[i].Name = commands[i].Cmd
		}
	}

	return commands, nil
}

func parseLineCommands(data string) ([]command, error) {
	commands := make([]command, 0)

	scanner := bufio.NewScanner(strings.NewReader(data))
	scanner.Buffer(make([]byte, 64*1024), maxStdinBytes)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			commands = append(commands, command{Cmd: line, Name: line})
		}
	}

	scanErr := scanner.Err()
	if scanErr != nil {
		return nil, fmt.Errorf("scanning lines: %w", scanErr)
	}

	return commands, nil
}

type indexedResultOrError struct {
	index  int
	result result
	err    error
}

func executeCommands(ctx context.Context, commands []command, env []string, todayDir string) ([]result, error) {
	numCommands := len(commands)
	if numCommands == 0 {
		return nil, nil
	}

	maxParallel, err := maxParallelism(env, numCommands)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	resultChan := make(chan indexedResultOrError, numCommands)
	sem := make(chan struct{}, maxParallel)

	var waitGroup sync.WaitGroup

	// Track which commands were started
	started := make(map[int]bool, numCommands)

scheduleLoop:
	for idx, cmd := range commands {
		select {
		case <-ctx.Done():
			break scheduleLoop
		case sem <- struct{}{}:
		}

		if ctx.Err() != nil {
			<-sem

			break scheduleLoop
		}

		started[idx] = true

		waitGroup.Add(1)

		go func(index int, cmd command) {
			defer waitGroup.Done()

			res, err := executeCommand(ctx, cmd, env, todayDir)
			if err != nil {
				cancel()
			}

			resultChan <- indexedResultOrError{
				index:  index,
				result: res,
				err:    err,
			}

			<-sem
		}(idx, cmd)
	}

	go func() {
		waitGroup.Wait()
		close(resultChan)
	}()

	// Collect results, check for infrastructure errors
	collected := make([]indexedResultOrError, 0, numCommands)

	var infraErr error

	for ir := range resultChan {
		if ir.err != nil {
			if infraErr == nil {
				infraErr = fmt.Errorf("command %q: %w", commands[ir.index].Name, ir.err)
			}

			continue
		}

		collected = append(collected, ir)
	}

	if infraErr != nil {
		return nil, infraErr
	}

	// Add not-started commands as interrupted
	for idx := range numCommands {
		if !started[idx] {
			collected = append(collected, indexedResultOrError{
				index: idx,
				result: result{
					command:     commands[idx],
					Success:     false,
					Interrupted: true,
					Duration:    0,
				},
			})
		}
	}

	// Sort by index to preserve command order
	sortIndexedResults(collected)

	// Extract results in order
	results := make([]result, 0, len(collected))
	for _, ir := range collected {
		results = append(results, ir.result)
	}

	return results, nil
}

func sortIndexedResults(items []indexedResultOrError) {
	// Simple insertion sort - good enough for small N
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j].index < items[j-1].index; j-- {
			items[j], items[j-1] = items[j-1], items[j]
		}
	}
}

func executeCommand(ctx context.Context, cmd command, parentEnv []string, todayDir string) (result, error) {
	start := time.Now()

	// Create temp file for output
	tmpFile, err := os.CreateTemp(todayDir, "")
	if err != nil {
		return result{}, fmt.Errorf("creating temp file: %w", err)
	}

	tmpPath := tmpFile.Name()

	// Build environment
	cmdEnv := make([]string, 0, len(parentEnv)+len(cmd.Env))
	cmdEnv = append(cmdEnv, parentEnv...)

	for key, val := range cmd.Env {
		cmdEnv = append(cmdEnv, key+"="+val)
	}

	// Execute command via sh -c with process group.
	// Setpgid makes the shell a process group leader - all children inherit the pgid.
	// This lets us signal the entire tree (shell + children) with a single kill(-pgid).
	execCmd := exec.CommandContext(ctx, "sh", "-c", cmd.Cmd)
	execCmd.Env = cmdEnv
	execCmd.Stdout = tmpFile
	execCmd.Stderr = tmpFile
	execCmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	var (
		cancelTime time.Time
		cancelMu   sync.Mutex
	)

	const gracePeriod = 500 * time.Millisecond

	// Graceful shutdown: SIGTERM to process group, wait 500ms, then SIGKILL.
	// Cancel overrides Go's default (SIGKILL to process only) with SIGTERM to group.
	// WaitDelay gives processes time to flush buffers, close files, cleanup.
	execCmd.Cancel = func() error {
		cancelMu.Lock()

		cancelTime = time.Now()

		cancelMu.Unlock()

		if execCmd.Process == nil {
			return nil
		}

		return syscall.Kill(-execCmd.Process.Pid, syscall.SIGTERM)
	}
	execCmd.WaitDelay = gracePeriod

	interrupted := false

	var cmdErr error

	startErr := execCmd.Start()
	if startErr != nil {
		// Failed to start - infrastructure error (e.g., sh not found)
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)

		return result{}, fmt.Errorf("starting command: %w", startErr)
	}

	// Wait for command to complete
	cmdErr = execCmd.Wait()

	cancelMu.Lock()

	ct := cancelTime

	cancelMu.Unlock()

	if !ct.IsZero() {
		interrupted = true
		// Ensure full grace period for entire process group, not just the leader.
		// The leader may exit quickly after SIGTERM, but children need time too.
		if remaining := gracePeriod - time.Since(ct); remaining > 0 {
			timer := time.NewTimer(remaining)
			<-timer.C
		}
		// SIGKILL the group to clean up any children that ignored SIGTERM.
		if execCmd.Process != nil {
			_ = syscall.Kill(-execCmd.Process.Pid, syscall.SIGKILL)
		}
	}

	_ = tmpFile.Close()

	duration := time.Since(start)

	// Get file stats
	var (
		lines int
		size  int64
	)

	stat, statErr := os.Stat(tmpPath)
	if statErr == nil {
		size = stat.Size()
		lines = countLines(tmpPath)
	}

	success := cmdErr == nil && !interrupted

	// Clean up on success
	if success {
		_ = os.Remove(tmpPath)
		tmpPath = ""
	}

	return result{
		command:     cmd,
		Success:     success,
		Interrupted: interrupted,
		Duration:    duration,
		TempFile:    tmpPath,
		Lines:       lines,
		Size:        size,
	}, nil
}

func countLines(path string) int {
	file, err := os.Open(path)
	if err != nil {
		return 0
	}

	defer func() {
		_ = file.Close()
	}()

	var buf [32 * 1024]byte

	count := 0

	var lastByte byte

	hasData := false

	for {
		readBytes, readErr := file.Read(buf[:])
		if readBytes > 0 {
			hasData = true
			count += bytes.Count(buf[:readBytes], []byte{'\n'})
			lastByte = buf[readBytes-1]
		}

		if readErr == io.EOF {
			break
		}

		if readErr != nil {
			return count
		}
	}

	if hasData && lastByte != '\n' {
		count++
	}

	return count
}

func printResults(writer io.Writer, results []result, agentMode bool, totalDuration time.Duration) {
	successCount := 0
	interruptedCount := 0

	for _, result := range results {
		if result.Success {
			successCount++
		} else if result.Interrupted {
			interruptedCount++
		}
	}

	// Print individual results
	for _, result := range results {
		switch {
		case result.Success:
			fmt.Fprintf(writer, "✅ %s (took %s)\n", result.command.Name, formatDuration(result.Duration))
		case result.Interrupted:
			fmt.Fprintf(writer, "⚠️ %s (interrupted)\n", result.command.Name)
		default:
			fmt.Fprintf(writer, "❌ %s (took %s)\n", result.command.Name, formatDuration(result.Duration))

			// Show cmd if name differs
			if result.command.Name != result.command.Cmd {
				fmt.Fprintf(writer, "   cmd: %s\n", result.command.Cmd)
			}

			// Show temp file location
			if result.TempFile != "" {
				fmt.Fprintf(writer, "   Output saved at %s (lines=%d, size=%s)\n",
					result.TempFile, result.Lines, formatSize(result.Size))

				// In human mode, show output
				if !agentMode {
					printFileContents(writer, result.TempFile)
				}
			}
		}
	}

	// Print summary
	fmt.Fprintln(writer)

	failCount := len(results) - successCount - interruptedCount
	switch {
	case failCount == 0 && interruptedCount == 0:
		fmt.Fprintf(writer, "%d/%d commands ok (total %s)\n",
			successCount, len(results), formatDuration(totalDuration))
	case interruptedCount > 0 && failCount == 0:
		fmt.Fprintf(writer, "%d/%d commands ok, %d interrupted (total %s)\n",
			successCount, len(results), interruptedCount, formatDuration(totalDuration))
	case interruptedCount > 0:
		fmt.Fprintf(writer, "%d/%d commands ok, %d failed, %d interrupted (total %s)\n",
			successCount, len(results), failCount, interruptedCount, formatDuration(totalDuration))
	default:
		fmt.Fprintf(writer, "%d/%d commands ok, %d failed (total %s)\n",
			successCount, len(results), failCount, formatDuration(totalDuration))
	}
}

func printFileContents(writer io.Writer, path string) {
	file, err := os.Open(path)
	if err != nil {
		return
	}

	defer func() {
		_ = file.Close()
	}()

	reader := bufio.NewReader(file)
	for {
		line, readErr := reader.ReadString('\n')
		if line != "" {
			line = strings.TrimSuffix(line, "\n")
			fmt.Fprintf(writer, "   %s\n", line)
		}

		if readErr == io.EOF {
			break
		}

		if readErr != nil {
			break
		}
	}
}

func formatDuration(dur time.Duration) string {
	return fmt.Sprintf("%dms", dur.Milliseconds())
}

func versionString() string {
	if version == "dev" {
		if date == "unknown" {
			return "agent-run (built from source)"
		}

		return fmt.Sprintf("agent-run (built from source, %s)", date)
	}

	return fmt.Sprintf("agent-run %s (%s) %s", version, commit, date)
}

func formatSize(numBytes int64) string {
	const (
		kb = 1024
		mb = kb * 1024
	)

	switch {
	case numBytes >= mb:
		return fmt.Sprintf("%.1fM", float64(numBytes)/mb)
	case numBytes >= kb:
		return fmt.Sprintf("%.1fK", float64(numBytes)/kb)
	default:
		return fmt.Sprintf("%dB", numBytes)
	}
}

// Command represents a command to run.
type command struct {
	Cmd  string            `json:"cmd"`
	Name string            `json:"name,omitempty"`
	Env  map[string]string `json:"env,omitempty"`
}

// Result holds the outcome of a command execution.
type result struct {
	command     command
	Success     bool
	Interrupted bool
	Duration    time.Duration
	TempFile    string
	Lines       int
	Size        int64
}

// flagResult holds the parsed flag values.
type flagResult struct {
	agentMode    bool
	agentModeSet bool // true if explicitly set by flag or env var
	inputJSON    bool
	showVersion  bool
	showHelp     bool
	args         []string
}
