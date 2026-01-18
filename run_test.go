package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// CLI runs agent-run commands in-process with a managed test environment.
type CLI struct {
	t       *testing.T
	Dir     string
	Env     map[string]string
	SigChan chan os.Signal
}

// NewCLI creates a CLI with isolated TMPDIR and minimal PATH (no agent-sandbox).
func NewCLI(t *testing.T) *CLI {
	t.Helper()

	tmpDir := t.TempDir()

	return &CLI{
		t:   t,
		Dir: tmpDir,
		Env: map[string]string{
			"TMPDIR": tmpDir,
			"PATH":   "/usr/bin:/bin", // Minimal PATH without agent-sandbox
		},
		SigChan: nil, // nil = no signal handling (avoids goroutine leak in tests)
	}
}

// Run executes the CLI and returns output (stdout on success, stderr on failure),
// raw stderr, and exit code.
func (c *CLI) Run(args ...string) (string, string, int) {
	return c.RunWithInput(nil, args...)
}

// RunWithInput executes the CLI with stdin and returns output (stdout on success,
// stderr on failure), raw stderr, and exit code.
// stdin can be nil, an io.Reader, or a string.
func (c *CLI) RunWithInput(stdin any, args ...string) (string, string, int) {
	stdout, stderr, code := c.RunWithInputRaw(stdin, args...)

	output := stdout
	if code != 0 {
		output = stderr
	}

	return output, stderr, code
}

// RunRaw executes the CLI and returns raw stdout, stderr, and exit code.
func (c *CLI) RunRaw(args ...string) (string, string, int) {
	return c.RunWithInputRaw(nil, args...)
}

// RunWithInputRaw executes the CLI with stdin and returns raw stdout, stderr, and exit code.
// stdin can be nil, an io.Reader, or a string.
func (c *CLI) RunWithInputRaw(stdin any, args ...string) (string, string, int) {
	c.t.Helper()

	var inReader io.Reader

	switch v := stdin.(type) {
	case nil:
		inReader = nil
	case io.Reader:
		inReader = v
	case string:
		inReader = strings.NewReader(v)
	case []string:
		inReader = strings.NewReader(strings.Join(v, "\n"))
	default:
		c.t.Fatalf("stdin must be nil, io.Reader, string, or []string, got %T", stdin)
	}

	var outBuf, errBuf bytes.Buffer

	env := envMapToSlice(c.Env)
	code := run(args, inReader, &outBuf, &errBuf, env, c.SigChan)

	return outBuf.String(), errBuf.String(), code
}

// SetEnv sets an environment variable for subsequent runs.
func (c *CLI) SetEnv(key, value string) {
	c.Env[key] = value
}

// envMapToSlice converts a map to []string{"KEY=value", ...}.
func envMapToSlice(env map[string]string) []string {
	result := make([]string, 0, len(env))
	for k, v := range env {
		result = append(result, k+"="+v)
	}

	return result
}

// AssertContains fails if s does not contain substr.
func AssertContains(t *testing.T, s, substr string) {
	t.Helper()

	if !strings.Contains(s, substr) {
		t.Errorf("expected output to contain %q, got:\n%s", substr, s)
	}
}

// AssertNotContains fails if s contains substr.
func AssertNotContains(t *testing.T, s, substr string) {
	t.Helper()

	if strings.Contains(s, substr) {
		t.Errorf("expected output to NOT contain %q, got:\n%s", substr, s)
	}
}

func longLineCommand(length int) string {
	return fmt.Sprintf("sh -c 'head -c %d /dev/zero | tr \"\\000\" \"A\"; exit 1'", length)
}

func extractLinesCount(t *testing.T, output string) int {
	t.Helper()

	for line := range strings.SplitSeq(output, "\n") {
		idx := strings.Index(line, "lines=")
		if idx == -1 {
			continue
		}

		start := idx + len("lines=")

		end := strings.Index(line[start:], ",")
		if end == -1 {
			end = len(line) - start
		}

		value := line[start : start+end]

		count, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("failed to parse lines count %q: %v", value, err)
		}

		return count
	}

	t.Fatalf("no lines count found in output: %s", output)

	return 0
}

// ============================================================================
// Basic Tests
// ============================================================================

func Test_Run_Returns_Error_When_No_Commands_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.Run()

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "no commands provided")
}

func Test_Run_Returns_Error_When_Stdin_Is_Empty(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput("")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "no commands provided")
}

// ============================================================================
// Flag Tests
// ============================================================================

func Test_Version_Flag_Prints_Version_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	for _, flag := range []string{"-v", "--version"} {
		out, _, code := c.Run(flag)

		if code != 0 {
			t.Errorf("%s: expected exit code 0, got %d", flag, code)
		}

		AssertContains(t, out, "agent-run")
	}
}

func Test_Help_Flag_Shows_Usage_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	for _, flag := range []string{"-h", "--help"} {
		out, _, code := c.Run(flag)

		if code != 0 {
			t.Errorf("%s: expected exit code 0, got %d", flag, code)
		}

		AssertContains(t, out, "Usage:")
		AssertContains(t, out, "--agent")
		AssertContains(t, out, "--input-json")
		AssertContains(t, out, "--version")
	}
}

func Test_Unknown_Flag_Returns_Error_When_Flag_Is_Unknown(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.Run("--unknown")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown flag")
}

func Test_Agent_Flag_Returns_Error_When_Value_Invalid(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.Run("--agent=maybe")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "invalid value for --agent")
}

// ============================================================================
// Input Mode Tests - Args
// ============================================================================

func Test_Args_Succeeds_When_Single_Command_Passes(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo hello")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo hello")
	AssertContains(t, out, "1/1 commands ok")
}

func Test_Args_Succeeds_When_Multiple_Commands_Pass(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo one", "echo two", "echo three")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo one")
	AssertContains(t, out, "✅ echo two")
	AssertContains(t, out, "✅ echo three")
	AssertContains(t, out, "3/3 commands ok")
}

func Test_Args_Fails_When_Single_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1") // Force agent mode to suppress output
	out, _, code := c.Run("exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "❌ exit 1")
	AssertContains(t, out, "0/1 commands ok, 1 failed")
}

func Test_Args_Reports_Mixed_Results_When_Some_Commands_Fail(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	out, _, code := c.Run("echo ok", "exit 1", "echo also ok")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "✅ echo ok")
	AssertContains(t, out, "❌ exit 1")
	AssertContains(t, out, "✅ echo also ok")
	AssertContains(t, out, "2/3 commands ok, 1 failed")
}

// ============================================================================
// Input Mode Tests - Line Stdin
// ============================================================================

func Test_Line_Stdin_Succeeds_When_Single_Command_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.RunWithInput("echo hello")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo hello")
}

func Test_Line_Stdin_Succeeds_When_Multiple_Commands_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.RunWithInput("echo one\necho two\necho three")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo one")
	AssertContains(t, out, "✅ echo two")
	AssertContains(t, out, "✅ echo three")
	AssertContains(t, out, "3/3 commands ok")
}

func Test_Line_Stdin_Ignores_Empty_Lines_When_Present(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.RunWithInput("\necho one\n\necho two\n\n")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "2/2 commands ok")
}

// ============================================================================
// Input Mode Tests - JSON Stdin
// ============================================================================

func Test_JSON_Stdin_Succeeds_When_Single_Command_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.RunWithInput(`[{"cmd": "echo hello"}]`, "--input-json")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo hello")
}

func Test_JSON_Stdin_Uses_Custom_Name_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.RunWithInput(`[{"cmd": "echo hello", "name": "greeting"}]`, "--input-json")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ greeting")
	AssertNotContains(t, out, "echo hello") // Name replaces cmd in output
}

func Test_JSON_Stdin_Applies_Env_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.RunWithInput(`[{"cmd": "echo $MYVAR", "env": {"MYVAR": "testvalue"}}]`, "--input-json")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo $MYVAR")
}

func Test_JSON_Stdin_Shows_Cmd_When_Custom_Name_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	out, _, code := c.RunWithInput(`[{"cmd": "exit 1", "name": "failing test"}]`, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "❌ failing test")
	AssertContains(t, out, "cmd: exit 1")
}

func Test_JSON_Stdin_Succeeds_When_Multiple_Commands_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	json := `[
		{"cmd": "echo one", "name": "first"},
		{"cmd": "echo two", "name": "second"},
		{"cmd": "echo three", "name": "third"}
	]`
	out, _, code := c.RunWithInput(json, "--input-json")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ first")
	AssertContains(t, out, "✅ second")
	AssertContains(t, out, "✅ third")
	AssertContains(t, out, "3/3 commands ok")
}

func Test_JSON_Stdin_Returns_Error_When_Invalid_JSON(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput(`[{"cmd": "echo"}`, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "agent-run: error:")
}

func Test_Input_JSON_Flag_Returns_Error_When_Invalid_JSON(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput("not json", "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "parsing JSON")
}

func Test_JSON_Stdin_Returns_Error_When_Unknown_Field_Present(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput(`[{"cmd": "echo hi", "unknown": "value"}]`, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "unknown field")
}

func Test_JSON_Stdin_Returns_Error_When_Cmd_Is_Empty(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput(`[{"cmd": "", "name": "empty"}]`, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "empty cmd")
}

func Test_JSON_Stdin_Returns_Error_When_Cmd_Is_Missing(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput(`[{"name": "no-cmd"}]`, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "empty cmd")
}

func Test_JSON_Stdin_Returns_Error_When_Cmd_Is_Whitespace(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput(`[{"cmd": "   ", "name": "whitespace"}]`, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "empty cmd")
}

// ============================================================================
// Shell Execution Tests
// ============================================================================

func Test_Shell_Executes_Via_Sh_When_Piping(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	// Pipe works because sh handles it
	out, _, code := c.Run("echo hello | cat")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Shell_Handles_Inline_Env_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("FOO=bar sh -c 'echo $FOO'")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

// ============================================================================
// Environment Tests
// ============================================================================

func Test_Commands_Inherit_Parent_Env_When_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("TESTVAR", "inherited_value")
	out, _, code := c.Run("sh -c 'test \"$TESTVAR\" = \"inherited_value\"'")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d; output: %s", code, out)
	}
}

func Test_JSON_Env_Merges_With_Parent_When_Both_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("PARENT", "parent_val")

	json := `[{"cmd": "sh -c 'test \"$PARENT\" = \"parent_val\" && test \"$CHILD\" = \"child_val\"'", "env": {"CHILD": "child_val"}}]`
	out, _, code := c.RunWithInput(json, "--input-json")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d; output: %s", code, out)
	}
}

// ============================================================================
// Agent Mode Tests
// ============================================================================

func Test_Agent_Mode_Hides_Output_When_CLAUDECODE_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("CLAUDECODE", "1")
	// The command outputs "UNIQUE_OUTPUT" but the command string itself doesn't contain that
	out, _, code := c.Run("sh -c 'printf UNIQUE; printf _OUTPUT; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// In agent mode, should NOT show the file content inline
	AssertNotContains(t, out, "UNIQUE_OUTPUT")
	AssertContains(t, out, "Output saved at")
}

func Test_Agent_Mode_Hides_Output_When_AGENT_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	out, _, code := c.Run("sh -c 'printf UNIQUE; printf _OUTPUT; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertNotContains(t, out, "UNIQUE_OUTPUT")
}

func Test_Agent_Mode_Hides_Output_When_ANTHROPIC_CLI_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("ANTHROPIC_CLI", "1")
	out, _, code := c.Run("sh -c 'printf UNIQUE; printf _OUTPUT; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertNotContains(t, out, "UNIQUE_OUTPUT")
}

func Test_Human_Mode_Shows_Output_When_No_Agent_Env(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	// No agent env vars set
	out, _, code := c.Run("sh -c 'printf UNIQUE; printf _OUTPUT; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// In human mode, file content SHOULD be shown
	AssertContains(t, out, "UNIQUE_OUTPUT")
}

func Test_Agent_Flag_Hides_Output_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Test all variants: -a, --agent, --agent=true
	for _, flag := range []string{"-a", "--agent", "--agent=true"} {
		out, _, code := c.Run(flag, "sh -c 'printf UNIQUE; printf _OUTPUT; exit 1'")

		if code != 1 {
			t.Errorf("%s: expected exit code 1, got %d", flag, code)
		}

		AssertNotContains(t, out, "UNIQUE_OUTPUT")
	}
}

func Test_Agent_Flag_False_Shows_Output_When_Agent_Env_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1") // Would normally be agent mode
	out, _, code := c.Run("--agent=false", "sh -c 'printf UNIQUE; printf _OUTPUT; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// With --agent=false, file content SHOULD be shown even though AGENT env is set
	AssertContains(t, out, "UNIQUE_OUTPUT")
}

// ============================================================================
// Exit Code Tests
// ============================================================================

func Test_Exit_Code_Is_Zero_When_All_Commands_Succeed(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, _, code := c.Run("exit 0", "exit 0")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}
}

func Test_Exit_Code_Is_One_When_Any_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	_, _, code := c.Run("exit 0", "exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}
}

func Test_Exit_Code_Is_One_When_All_Commands_Fail(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	_, _, code := c.Run("exit 1", "exit 2")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}
}

// ============================================================================
// Temp File Tests
// ============================================================================

func Test_Temp_File_Created_When_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	out, _, _ := c.Run("exit 1")

	AssertContains(t, out, "Output saved at")
	AssertContains(t, out, c.Dir)
}

func Test_Temp_File_Deleted_When_Command_Succeeds(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, _, code := c.Run("echo hello")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// Check no temp files remain in the agent-run dir
	agentRunDir := filepath.Join(c.Dir, "agent-run")

	// Give a moment for cleanup
	time.Sleep(10 * time.Millisecond)

	entries, err := os.ReadDir(agentRunDir)
	if err != nil {
		// Dir might not exist if nothing was written, that's fine
		return
	}

	// Look for date dirs
	for _, entry := range entries {
		if entry.IsDir() {
			dateDir := filepath.Join(agentRunDir, entry.Name())
			files, _ := os.ReadDir(dateDir)

			if len(files) > 0 {
				t.Errorf("expected no temp files on success, found %d in %s", len(files), dateDir)
			}
		}
	}
}

func Test_Temp_Uses_TMPDIR_When_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	out, _, _ := c.Run("exit 1")

	AssertContains(t, out, c.Dir)
}

// ============================================================================
// Rotation Tests
// ============================================================================

func Test_Rotation_Deletes_Old_Directories_When_Present(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Create old date directories
	agentRunDir := filepath.Join(c.Dir, "agent-run")
	oldDir1 := filepath.Join(agentRunDir, "2020-01-01")
	oldDir2 := filepath.Join(agentRunDir, "2020-01-02")

	_ = os.MkdirAll(oldDir1, 0o755)
	_ = os.MkdirAll(oldDir2, 0o755)

	// Write a file to ensure dirs aren't empty
	_ = os.WriteFile(filepath.Join(oldDir1, "test"), []byte("test"), 0o644)

	// Run a command to trigger rotation
	c.Run("echo trigger")

	// Give rotation goroutine time to run
	time.Sleep(50 * time.Millisecond)

	// Old dirs should be deleted
	_, statErr1 := os.Stat(oldDir1)
	if !os.IsNotExist(statErr1) {
		t.Errorf("expected %s to be deleted", oldDir1)
	}

	_, statErr2 := os.Stat(oldDir2)
	if !os.IsNotExist(statErr2) {
		t.Errorf("expected %s to be deleted", oldDir2)
	}
}

func Test_Rotation_Keeps_Today_When_Running(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Create today's directory
	agentRunDir := filepath.Join(c.Dir, "agent-run")
	today := time.Now().Format(time.DateOnly)
	todayDir := filepath.Join(agentRunDir, today)

	_ = os.MkdirAll(todayDir, 0o755)
	_ = os.WriteFile(filepath.Join(todayDir, "keep"), []byte("keep"), 0o644)

	// Run a command to trigger rotation
	c.Run("echo trigger")

	// Give rotation goroutine time to run
	time.Sleep(50 * time.Millisecond)

	// Today's dir should still exist
	_, statErr := os.Stat(todayDir)
	if os.IsNotExist(statErr) {
		t.Errorf("expected %s to be kept", todayDir)
	}
}

func Test_Rotation_Keeps_Recent_Directories_When_Within_Retention(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	agentRunDir := filepath.Join(c.Dir, "agent-run")
	recentDate := time.Now().Add(-48 * time.Hour).Format(time.DateOnly)
	recentDir := filepath.Join(agentRunDir, recentDate)

	_ = os.MkdirAll(recentDir, 0o755)
	_ = os.WriteFile(filepath.Join(recentDir, "keep"), []byte("keep"), 0o644)

	c.Run("echo trigger")

	time.Sleep(50 * time.Millisecond)

	_, statErr := os.Stat(recentDir)
	if os.IsNotExist(statErr) {
		t.Errorf("expected %s to be kept", recentDir)
	}
}

func Test_Rotation_Ignores_Non_Date_Dirs_When_Present(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Create a non-date directory
	agentRunDir := filepath.Join(c.Dir, "agent-run")
	otherDir := filepath.Join(agentRunDir, "not-a-date")

	_ = os.MkdirAll(otherDir, 0o755)

	// Run a command to trigger rotation
	c.Run("echo trigger")

	// Give rotation goroutine time to run
	time.Sleep(50 * time.Millisecond)

	// Non-date dir should still exist
	_, statErr := os.Stat(otherDir)
	if os.IsNotExist(statErr) {
		t.Errorf("expected %s to be kept (not a date pattern)", otherDir)
	}
}

// ============================================================================
// Output Stream Tests
// ============================================================================

func Test_Output_Writes_To_Stdout_When_Commands_Succeed(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, stderr, code := c.RunRaw("echo hello")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
	AssertNotContains(t, stderr, "✅")

	if strings.TrimSpace(stderr) != "" {
		t.Errorf("expected stderr to be empty, got: %q", stderr)
	}
}

func Test_Output_Writes_To_Stderr_When_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")

	out, stderr, code := c.RunRaw("exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "❌ exit 1")
	AssertNotContains(t, out, "❌ exit 1")

	if strings.TrimSpace(out) != "" {
		t.Errorf("expected stdout to be empty, got: %q", out)
	}
}

// ============================================================================
// Output Format Tests
// ============================================================================

func Test_Output_Shows_Duration_When_Command_Completes(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, _ := c.Run("echo hello")

	AssertContains(t, out, "took")
	AssertContains(t, out, "ms")
}

func Test_Output_Shows_Summary_When_Multiple_Commands(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, _ := c.Run("echo one", "echo two")

	AssertContains(t, out, "2/2 commands ok")
	AssertContains(t, out, "total")
}

func Test_Output_Shows_Lines_And_Size_When_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")
	out, _, _ := c.Run("sh -c 'echo line1; echo line2; exit 1'")

	AssertContains(t, out, "lines=")
	AssertContains(t, out, "size=")
}

func Test_Output_Prints_Long_Lines_When_Human_Mode(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	cmd := longLineCommand(70000)
	out, _, code := c.Run(cmd)

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	longChunk := strings.Repeat("A", 1024)
	AssertContains(t, out, longChunk)
}

func Test_Long_Output_Counts_As_One_Line_When_Output_Is_Single_Line(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")

	cmd := longLineCommand(70000)
	out, _, code := c.Run(cmd)

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	lines := extractLinesCount(t, out)
	if lines != 1 {
		t.Errorf("expected 1 line for long output, got %d", lines)
	}
}

// ============================================================================
// Parallel Execution Tests
// ============================================================================

func Test_Commands_Run_In_Parallel_When_Multiple_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv(maxParallelEnvVar, "2")

	start := time.Now()
	// Two commands that each sleep for 100ms
	_, _, code := c.Run("sleep 0.1", "sleep 0.1")
	duration := time.Since(start)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// If parallel, should take ~100ms. If serial, ~200ms.
	// Allow some buffer for test overhead.
	if duration > 180*time.Millisecond {
		t.Errorf("commands appear to run serially, took %v", duration)
	}
}

func Test_Max_Parallelism_Limits_Concurrency_When_Env_Is_Set(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv(maxParallelEnvVar, "2")

	start := time.Now()
	_, _, code := c.Run(
		"sleep 0.1",
		"sleep 0.1",
		"sleep 0.1",
		"sleep 0.1",
		"sleep 0.1",
		"sleep 0.1",
	)
	duration := time.Since(start)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	if duration < 200*time.Millisecond {
		t.Errorf("expected concurrency limit to slow execution, took %v", duration)
	}
}

func Test_Commands_Complete_When_One_Fails_Early(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv(maxParallelEnvVar, "3")

	markerOne := filepath.Join(c.Dir, "marker-one")
	markerTwo := filepath.Join(c.Dir, "marker-two")

	failCmd := "sleep 0.5; exit 1"
	okCmdOne := fmt.Sprintf("sleep 2; echo done > %q", markerOne)
	okCmdTwo := fmt.Sprintf("sleep 2; echo done > %q", markerTwo)

	out, _, code := c.Run(failCmd, okCmdOne, okCmdTwo)

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "❌ "+failCmd)
	AssertContains(t, out, "✅ "+okCmdOne)
	AssertContains(t, out, "✅ "+okCmdTwo)
	AssertContains(t, out, "2/3 commands ok, 1 failed")

	_, statErr := os.Stat(markerOne)
	if statErr != nil {
		t.Errorf("expected %s to be created: %v", markerOne, statErr)
	}

	_, statErr = os.Stat(markerTwo)
	if statErr != nil {
		t.Errorf("expected %s to be created: %v", markerTwo, statErr)
	}
}

func Test_Executor_Stops_Scheduling_When_Command_Start_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv(maxParallelEnvVar, "1")

	marker := filepath.Join(c.Dir, "marker-infra")

	badCmd := "printf bad\x00cmd"
	okCmd := fmt.Sprintf("echo ran > %q", marker)

	_, stderr, code := c.Run(badCmd, okCmd)

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "starting command")

	_, statErr := os.Stat(marker)
	if statErr == nil {
		t.Fatalf("expected %s to not be created", marker)
	} else if !os.IsNotExist(statErr) {
		t.Fatalf("unexpected stat error for %s: %v", marker, statErr)
	}
}

// ============================================================================
// Edge Cases
// ============================================================================

func Test_Command_Succeeds_When_Quotes_Present(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run(`echo "hello world"`)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Command_Succeeds_When_Special_Characters_Present(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run(`echo '$HOME'`)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Run_Returns_Error_When_Only_Empty_Lines_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	_, stderr, code := c.RunWithInput("\n\n\n")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "no commands provided")
}

func Test_Run_Returns_Error_When_Stdin_Too_Large(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	input := strings.Repeat("x", maxStdinBytes+1)
	_, stderr, code := c.RunWithInput(input)

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, stderr, "stdin exceeds")
}

// ============================================================================
// Shell Features Without Explicit sh -c
// ============================================================================

func Test_Pipes_Work_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo hello | cat | wc -c")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_And_Operator_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo one && echo two")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Or_Operator_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("false || echo fallback")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_For_Loop_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("for i in 1 2 3; do echo $i; done")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Variable_Expansion_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("MY_TEST_VAR", "test_value")
	// Use failure to see output
	out, _, code := c.Run("echo $MY_TEST_VAR; exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "test_value")
}

func Test_Subshell_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo $(echo nested)")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Redirection_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	tmpFile := filepath.Join(c.Dir, "redirect_test.txt")
	out, _, code := c.Run("echo redirected > " + tmpFile + " && cat " + tmpFile)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")

	// Verify file was created
	content, err := os.ReadFile(tmpFile)
	if err != nil {
		t.Errorf("expected file to exist: %v", err)
	}

	if !strings.Contains(string(content), "redirected") {
		t.Errorf("expected file to contain 'redirected', got %q", content)
	}
}

func Test_Semicolon_Works_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo first; echo second; echo third")

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅")
}

func Test_Backticks_Work_When_No_Sh_C_Wrapper(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	out, _, code := c.Run("echo `echo backtick`; exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "backtick")
}

// ============================================================================
// Full Workflow
// ============================================================================

func Test_Reports_Mixed_Results_When_Some_Commands_Fail(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")

	out, _, code := c.Run(
		"echo success1",
		"sleep 0.01 && echo success2",
		"echo fail1; exit 1",
		"echo success3",
		"exit 2",
	)

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "✅ echo success1")
	AssertContains(t, out, "✅ sleep 0.01 && echo success2")
	AssertContains(t, out, "❌ echo fail1; exit 1")
	AssertContains(t, out, "✅ echo success3")
	AssertContains(t, out, "❌ exit 2")
	AssertContains(t, out, "3/5 commands ok, 2 failed")
}

func Test_JSON_Uses_Names_And_Env_When_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("PARENT_VAR", "from_parent")

	json := `[
		{"cmd": "echo $PARENT_VAR $CHILD_VAR; exit 1", "name": "env-test", "env": {"CHILD_VAR": "from_json"}},
		{"cmd": "echo simple", "name": "simple-test"},
		{"cmd": "exit 1", "name": "failing-test"}
	]`
	out, _, code := c.RunWithInput(json, "--input-json")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// Check custom names are used
	AssertContains(t, out, "❌ env-test")
	AssertContains(t, out, "✅ simple-test")
	AssertContains(t, out, "❌ failing-test")

	// Check env vars were merged
	AssertContains(t, out, "from_parent from_json")

	// Check cmd shown for failures with custom name
	AssertContains(t, out, "cmd: echo $PARENT_VAR $CHILD_VAR; exit 1")
	AssertContains(t, out, "cmd: exit 1")

	AssertContains(t, out, "1/3 commands ok, 2 failed")
}

func Test_Line_Stdin_Runs_Commands_When_Newline_Separated(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	input := `echo line1
echo line2

echo line3
`
	out, _, code := c.RunWithInput(input)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "✅ echo line1")
	AssertContains(t, out, "✅ echo line2")
	AssertContains(t, out, "✅ echo line3")
	AssertContains(t, out, "3/3 commands ok")
}

func Test_Temp_File_Contains_Output_When_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")

	out, _, code := c.Run("echo LINE1; echo LINE2; echo LINE3; exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// Extract temp file path from output
	lines := strings.Split(out, "\n")

	var tempPath string

	for _, line := range lines {
		if strings.Contains(line, "Output saved at") {
			// Extract path between "at " and " ("
			start := strings.Index(line, "at ") + 3
			end := strings.Index(line, " (")

			if start > 3 && end > start {
				tempPath = line[start:end]
			}

			break
		}
	}

	if tempPath == "" {
		t.Fatal("could not find temp file path in output")
	}

	// Read and verify temp file contents
	content, err := os.ReadFile(tempPath)
	if err != nil {
		t.Fatalf("failed to read temp file: %v", err)
	}

	contentStr := string(content)
	if !strings.Contains(contentStr, "LINE1") ||
		!strings.Contains(contentStr, "LINE2") ||
		!strings.Contains(contentStr, "LINE3") {
		t.Errorf("temp file missing expected content, got: %q", contentStr)
	}
}

func Test_Human_Mode_Shows_Output_When_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	// No AGENT env - human mode

	out, _, code := c.Run("echo VISIBLE_LINE_1; echo VISIBLE_LINE_2; exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// Both lines should appear inline in human mode
	AssertContains(t, out, "VISIBLE_LINE_1")
	AssertContains(t, out, "VISIBLE_LINE_2")
}

func Test_Agent_Mode_Hides_Output_When_Command_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv("AGENT", "1")

	// Command outputs HIDDEN but that string isn't in the command itself
	out, _, code := c.Run("printf HID; printf DEN; exit 1")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// HIDDEN should NOT appear inline in agent mode
	AssertNotContains(t, out, "HIDDEN")
	AssertContains(t, out, "Output saved at")
}

func Test_Commands_Run_Parallel_When_Multiple_Provided(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SetEnv(maxParallelEnvVar, "2")

	start := time.Now()
	out, _, code := c.Run(
		"sleep 0.1",
		"sleep 0.1",
		"sleep 0.1",
		"sleep 0.1",
	)
	elapsed := time.Since(start)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	AssertContains(t, out, "4/4 commands ok")

	// If truly parallel: ~100ms. If serial: ~400ms
	// Allow generous buffer but catch serial execution
	if elapsed > 300*time.Millisecond {
		t.Errorf("commands appear to run serially, took %v (expected ~100ms)", elapsed)
	}
}

func Test_Results_Preserve_Order_When_Commands_Finish_Out_Of_Order(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Commands complete in different order than input
	out, _, code := c.Run(
		"sleep 0.05 && echo cmd1",
		"echo cmd2",
		"sleep 0.02 && echo cmd3",
		"echo cmd4",
	)

	if code != 0 {
		t.Errorf("expected exit code 0, got %d", code)
	}

	// Verify order in output matches input order, not completion order
	lines := strings.Split(out, "\n")

	var resultLines []string

	for _, line := range lines {
		if strings.HasPrefix(line, "✅") {
			resultLines = append(resultLines, line)
		}
	}

	if len(resultLines) != 4 {
		t.Fatalf("expected 4 result lines, got %d", len(resultLines))
	}

	if !strings.Contains(resultLines[0], "cmd1") ||
		!strings.Contains(resultLines[1], "cmd2") ||
		!strings.Contains(resultLines[2], "cmd3") ||
		!strings.Contains(resultLines[3], "cmd4") {
		t.Errorf("results not in input order: %v", resultLines)
	}
}

// ============================================================================
// Signal Handling Tests
// ============================================================================

func Test_Signal_Interrupts_Running_Commands_When_Received(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)

	// Start commands in goroutine since they'll block
	done := make(chan struct{})

	var (
		out  string
		code int
	)

	go func() {
		out, _, code = c.Run("sleep 10", "sleep 10")

		close(done)
	}()

	// Give commands time to start
	time.Sleep(50 * time.Millisecond)

	// Send interrupt signal
	c.SigChan <- os.Interrupt

	// Wait for completion
	select {
	case <-done:
		// Success
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for commands to be interrupted")
	}

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "interrupted")
	AssertContains(t, out, "⚠️")
}

func Test_Signal_Reports_Interrupted_Count_When_Multiple_Commands_Running(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)

	done := make(chan struct{})

	var out string

	go func() {
		out, _, _ = c.Run("sleep 10", "sleep 10", "sleep 10")

		close(done)
	}()

	time.Sleep(50 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}

	AssertContains(t, out, "0/3 commands ok, 3 interrupted")
}

func Test_Signal_Kills_Process_Group_When_Command_Spawns_Children(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)

	// Create a marker file that child process will delete if it survives
	markerFile := filepath.Join(c.Dir, "marker")
	_ = os.WriteFile(markerFile, []byte("exists"), 0o644)

	done := make(chan struct{})

	go func() {
		// Command spawns a background child that would delete marker after 1s
		// If process group kill works, child dies before deleting
		c.Run("sh -c 'sleep 1 && rm " + markerFile + " &' && sleep 10")
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}

	// Wait a bit longer than the child's sleep to verify it was killed
	time.Sleep(200 * time.Millisecond)

	// Marker should still exist (child was killed before it could delete)
	_, err := os.Stat(markerFile)
	if os.IsNotExist(err) {
		t.Error("child process survived and deleted marker - process group kill failed")
	}
}

func Test_Signal_Sends_SIGTERM_First_When_Interrupted(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)

	// Log file to verify SIGTERM was received
	logFile := filepath.Join(c.Dir, "signal.log")

	// Inline trap in the command - this runs directly in sh -c's shell
	cmd := "trap 'echo SIGTERM >> " + logFile + "; exit 0' TERM; sleep 10"

	done := make(chan struct{})

	go func() {
		c.Run(cmd)
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for graceful exit")
	}

	// Verify SIGTERM was received
	content, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatalf("failed to read log file: %v", err)
	}

	if !strings.Contains(string(content), "SIGTERM") {
		t.Errorf("expected SIGTERM to be logged, got: %q", content)
	}
}

func Test_Signal_Sends_SIGKILL_When_Process_Ignores_SIGTERM(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)

	// Use a command that ignores SIGTERM
	// trap '' TERM ignores the signal, busy loop keeps process alive
	// The shell itself ignores SIGTERM and keeps looping until SIGKILL
	cmd := "trap '' TERM; while true; do :; done"

	done := make(chan struct{})
	start := time.Now()

	go func() {
		c.Run(cmd)
		close(done)
	}()

	time.Sleep(100 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out - SIGKILL didn't work")
	}

	elapsed := time.Since(start)

	// Should take ~600ms total (100ms startup + 500ms grace period)
	// Allow buffer: 550ms - 900ms
	if elapsed < 550*time.Millisecond {
		t.Errorf("exited too fast (%v) - SIGTERM grace period is 500ms", elapsed)
	}

	if elapsed > 900*time.Millisecond {
		t.Errorf("took too long (%v) - SIGKILL should happen after 500ms grace", elapsed)
	}
}

func Test_Signal_Gives_Children_Full_Grace_Period_When_Leader_Exits_Early(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)

	// Marker file that child will create after 300ms (within grace period)
	markerFile := filepath.Join(c.Dir, "child_marker")

	// Child ignores SIGTERM (like a process doing cleanup work) and creates marker after 300ms.
	// If grace period works correctly, child survives SIGTERM and has 500ms to work before SIGKILL.
	// Without the grace period fix, child would be killed immediately when shell exits.
	cmd := "(trap '' TERM; sleep 0.3 && touch " + markerFile + ") & sleep 10"

	done := make(chan struct{})

	go func() {
		c.Run(cmd)
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}

	// Marker should exist - child got the full grace period to do its work
	_, err := os.Stat(markerFile)
	if os.IsNotExist(err) {
		t.Error("child process was killed before grace period - marker not created")
	}
}

func Test_Signal_Reports_Not_Started_Commands_When_Interrupted_Early(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)
	c.SetEnv(maxParallelEnvVar, "1") // Only 1 command at a time

	done := make(chan struct{})

	var out string

	go func() {
		// With parallelism=1, cmd2 and cmd3 won't start until cmd1 finishes
		out, _, _ = c.Run("sleep 10", "echo cmd2", "echo cmd3")

		close(done)
	}()

	time.Sleep(50 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}

	// All 3 commands should be reported
	AssertContains(t, out, "⚠️ sleep 10 (interrupted)")
	AssertContains(t, out, "⚠️ echo cmd2 (interrupted)")
	AssertContains(t, out, "⚠️ echo cmd3 (interrupted)")
	AssertContains(t, out, "0/3 commands ok, 3 interrupted")
}

func Test_Signal_Reports_All_Commands_When_Some_Not_Started(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	c.SigChan = make(chan os.Signal, 1)
	c.SetEnv(maxParallelEnvVar, "2") // 2 commands at a time

	done := make(chan struct{})

	var out string

	go func() {
		// cmd1 and cmd2 start immediately, cmd3 and cmd4 wait
		out, _, _ = c.Run("sleep 10", "sleep 10", "echo cmd3", "echo cmd4")

		close(done)
	}()

	time.Sleep(50 * time.Millisecond)

	c.SigChan <- os.Interrupt

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out")
	}

	// All 4 commands should be reported as interrupted
	AssertContains(t, out, "⚠️ sleep 10 (interrupted)")
	AssertContains(t, out, "⚠️ echo cmd3 (interrupted)")
	AssertContains(t, out, "⚠️ echo cmd4 (interrupted)")
	AssertContains(t, out, "0/4 commands ok, 4 interrupted")
}

// ============================================================================
// Sandbox Detection Tests
// ============================================================================

func Test_Sandbox_Enables_Agent_Mode_When_Check_Succeeds(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Create a fake agent-sandbox that exits 0
	binDir := filepath.Join(c.Dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)

	fakeSandbox := filepath.Join(binDir, "agent-sandbox")
	_ = os.WriteFile(fakeSandbox, []byte("#!/bin/sh\nexit 0\n"), 0o755)

	// Set PATH to include our fake binary
	c.SetEnv("PATH", binDir+":/usr/bin:/bin")

	// In agent mode, output content is NOT shown inline (only saved to file)
	// Use printf to avoid the string appearing in command name
	out, _, code := c.Run("sh -c 'printf SEC; printf RET; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	// "SECRET" should NOT appear (agent mode hides output)
	AssertNotContains(t, out, "SECRET")
	AssertContains(t, out, "Output saved at")
}

func Test_Sandbox_Does_Not_Enable_Agent_Mode_When_Not_In_Path(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)
	// Default PATH from NewCLI doesn't include agent-sandbox

	// Command output should be shown (human mode)
	out, _, code := c.Run("sh -c 'printf VISIBLE; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "VISIBLE")
}

func Test_Sandbox_Does_Not_Enable_Agent_Mode_When_Check_Fails(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Create a fake agent-sandbox that exits 1 (not in sandbox)
	binDir := filepath.Join(c.Dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)

	fakeSandbox := filepath.Join(binDir, "agent-sandbox")
	_ = os.WriteFile(fakeSandbox, []byte("#!/bin/sh\nexit 1\n"), 0o755)

	c.SetEnv("PATH", binDir+":/usr/bin:/bin")

	// Command output should be shown (human mode)
	out, _, code := c.Run("sh -c 'printf VISIBLE; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "VISIBLE")
}

func Test_Sandbox_Agent_Flag_Overrides_Detection_When_False(t *testing.T) {
	t.Parallel()

	c := NewCLI(t)

	// Create a fake agent-sandbox that exits 0
	binDir := filepath.Join(c.Dir, "bin")
	_ = os.MkdirAll(binDir, 0o755)

	fakeSandbox := filepath.Join(binDir, "agent-sandbox")
	_ = os.WriteFile(fakeSandbox, []byte("#!/bin/sh\nexit 0\n"), 0o755)

	c.SetEnv("PATH", binDir+":/usr/bin:/bin")

	// --agent=false should override sandbox detection
	out, _, code := c.Run("--agent=false", "sh -c 'printf VISIBLE; exit 1'")

	if code != 1 {
		t.Errorf("expected exit code 1, got %d", code)
	}

	AssertContains(t, out, "VISIBLE")
}
