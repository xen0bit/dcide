package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/skill"
)

// fakeAgentEnv makes this test binary act as claude or opencode: it writes
// its arguments, one a line, to the file named, and exits.
const fakeAgentEnv = "DCIDE_TEST_FAKE_AGENT"

func TestMain(m *testing.M) {
	if log := os.Getenv(fakeAgentEnv); log != "" {
		f, err := os.OpenFile(log, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			os.Exit(3)
		}
		_, _ = f.WriteString(strings.Join(os.Args[1:], "\n") + "\n--end--\n")
		_ = f.Close()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeAgent points CLAUDE and OPENCODE at this test binary, and HOME at a
// fresh folder; it returns the folder and a function reading the calls made.
func fakeAgent(t *testing.T) (string, func() [][]string) {
	t.Helper()
	isolate(t)
	t.Chdir(t.TempDir()) // --project writes into the working folder
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	log := filepath.Join(t.TempDir(), "calls")
	t.Setenv(fakeAgentEnv, log)
	t.Setenv(ClaudeEnv, os.Args[0])
	t.Setenv(OpencodeEnv, os.Args[0])
	return home, func() [][]string {
		b, _ := os.ReadFile(log)
		var calls [][]string
		for _, c := range strings.Split(string(b), "--end--\n") {
			if c = strings.TrimSuffix(c, "\n"); c != "" {
				calls = append(calls, strings.Split(c, "\n"))
			}
		}
		return calls
	}
}

func runCLI(t *testing.T, args ...string) fakeRun {
	t.Helper()
	var out, errb bytes.Buffer
	exe := filepath.Join(t.TempDir(), "dcide")
	code := Main(args, Env{Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb, Version: "test", Exe: exe})
	return fakeRun{code: code, stdout: out.String(), stderr: errb.String()}
}

func TestMCPInstallClaude(t *testing.T) {
	home, calls := fakeAgent(t)
	r := runCLI(t, "mcp", "install", "claude", "--device", "cpu")
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	c := calls()
	if len(c) != 1 {
		t.Fatalf("calls %q", c)
	}
	got := strings.Join(c[0], " ")
	if !strings.HasPrefix(got, "mcp add --scope user dcide -e DCIDE_DEVICE=cpu -- ") || !strings.HasSuffix(got, "dcide mcp") {
		t.Errorf("claude %s", got)
	}
	sk := filepath.Join(home, ".claude", "skills", "dcide", "SKILL.md")
	if b, err := os.ReadFile(sk); err != nil || !bytes.Equal(b, skill.Content) {
		t.Errorf("skill not installed at %s: %v", sk, err)
	}

	// Again: the skill is up to date; an edited one is kept unless --force,
	// which also replaces the server entry.
	if r := runCLI(t, "mcp", "install", "claude"); r.code != ExitOK || !strings.Contains(r.stdout, "up to date") {
		t.Errorf("again: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if err := os.WriteFile(sk, []byte("mine"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := runCLI(t, "mcp", "install", "claude"); r.code != ExitError || !strings.Contains(r.stderr, "--force") {
		t.Errorf("edited skill: %d %s", r.code, r.stderr)
	}
	before := len(calls())
	if r := runCLI(t, "mcp", "install", "claude", "--force", "--project", "--no-daemon"); r.code != ExitOK {
		t.Fatalf("--force: %d %s", r.code, r.stderr)
	}
	c = calls()[before:]
	if len(c) != 2 || strings.Join(c[0], " ") != "mcp remove --scope project dcide" || !strings.HasSuffix(strings.Join(c[1], " "), "dcide mcp --no-daemon") {
		t.Errorf("--force --project calls %q", c)
	}
}

func TestMCPInstallOpencode(t *testing.T) {
	home, calls := fakeAgent(t)
	r := runCLI(t, "mcp", "install", "opencode", "--model", "d1-omni-2B", "--name", "dc")
	if r.code != ExitOK {
		t.Fatalf("exit %d: %s", r.code, r.stderr)
	}
	c := calls()
	if len(c) != 1 || !strings.HasPrefix(strings.Join(c[0], " "), "mcp add dc --global --env DCIDE_MODEL=d1-omni-2B -- ") {
		t.Errorf("opencode calls %q", c)
	}
	if _, err := os.Stat(filepath.Join(home, ".config", "opencode", "skills", "dcide", "SKILL.md")); err != nil {
		t.Errorf("skill: %v", err)
	}
	// With the skill where Claude Code reads it, opencode reads it there.
	if r := runCLI(t, "skill", "install"); r.code != ExitOK {
		t.Fatal(r.stderr)
	}
	if r := runCLI(t, "mcp", "install", "opencode"); !strings.Contains(r.stdout, "already loads") {
		t.Errorf("opencode with the Claude skill: %s", r.stdout)
	}
}

func TestMCPInstallWithoutTheAgent(t *testing.T) {
	_, calls := fakeAgent(t)
	t.Setenv(OpencodeEnv, "")
	t.Setenv(ClaudeEnv, "")
	t.Setenv("PATH", t.TempDir())
	r := runCLI(t, "mcp", "install", "opencode", "--device", "cpu")
	if r.code != ExitError || !strings.Contains(r.stderr, `"type": "local"`) || !strings.Contains(r.stderr, `"DCIDE_DEVICE": "cpu"`) {
		t.Errorf("no opencode: %d %s", r.code, r.stderr)
	}
	// The snippet is JSON.
	snip := opencodeSnippet(installFlags{name: "dcide", device: "cpu"}, "/x/dcide")
	var v map[string]any
	if err := json.Unmarshal([]byte(snip), &v); err != nil {
		t.Errorf("snippet: %v\n%s", err, snip)
	}
	if r := runCLI(t, "mcp", "install", "claude"); r.code != ExitError || !strings.Contains(r.stderr, "claude mcp add --scope user dcide -- ") {
		t.Errorf("no claude: %d %s", r.code, r.stderr)
	}
	if len(calls()) != 0 {
		t.Errorf("calls %q", calls())
	}
}

func TestMCPInstallDryRun(t *testing.T) {
	home, calls := fakeAgent(t)
	r := runCLI(t, "mcp", "install", "claude", "-n", "--fetch")
	if r.code != ExitOK || !strings.Contains(r.stdout, "would run") || !strings.Contains(r.stdout, `"fetch"`) || !strings.Contains(r.stdout, "would write") {
		t.Errorf("dry run: %d %s %s", r.code, r.stdout, r.stderr)
	}
	if len(calls()) != 0 {
		t.Errorf("calls %q", calls())
	}
	if _, err := os.Stat(filepath.Join(home, ".claude")); err == nil {
		t.Error("the dry run wrote the skill")
	}
	if r := runCLI(t, "mcp", "install", "cursor"); r.code != ExitError {
		t.Errorf("unknown agent: %d", r.code)
	}
}

func TestSkillPrint(t *testing.T) {
	r := runCLI(t, "skill", "print")
	if r.code != ExitOK || !strings.HasPrefix(r.stdout, "---\nname: dcide\n") {
		t.Errorf("%d %q", r.code, r.stdout[:min(len(r.stdout), 40)])
	}
	if r := runCLI(t, "skill", "nope"); r.code != ExitError {
		t.Errorf("unknown: %d", r.code)
	}
}

func TestMCPUsage(t *testing.T) {
	if r := runCLI(t, "mcp", "--help"); r.code != ExitOK || !strings.Contains(r.stdout, "dcide mcp install") {
		t.Errorf("%d %s", r.code, r.stdout)
	}
	if r := runCLI(t, "mcp", "--daemon", "sometimes"); r.code != ExitError {
		t.Errorf("bad --daemon: %d", r.code)
	}
	if r := runCLI(t, "load", "--mcp"); r.code != ExitError || !strings.Contains(r.stderr, "--http") {
		t.Errorf("--mcp without --http: %d %s", r.code, r.stderr)
	}
}
