package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/mcpserver"
	"github.com/xen0bit/dcide/internal/session"
	"github.com/xen0bit/dcide/internal/skill"
)

const mcpUsage = `Usage: dcide mcp [--no-daemon] [--socket S]
       dcide mcp install claude|opencode [flags]

Serves dcide to an agent over the Model Context Protocol, on stdin and
stdout: Claude Code, opencode or any MCP client starts it. Its tools ask
typed questions of text, files, pictures, video and sound (ask), of many
files matched by globs (ask_each), and run, check and test flows.

Questions are answered by the loaded model (dcide load) when one is
running, whatever it was loaded with. When none is, the first question
starts one exactly as a bare 'dcide load' would, with the configured
defaults (DCIDE_MODEL, DCIDE_DEVICE, 'dcide models use', DCIDE_HTTP), so
every agent session on this machine shares one model. --no-daemon loads a
model of the server's own instead.

'dcide mcp install claude' registers this dcide with Claude Code (claude mcp
add), 'dcide mcp install opencode' with opencode (opencode mcp add); both
also install the agent skill (dcide skill install). Over HTTP, 'dcide load
--http ADDR --mcp' serves the same tools at http://ADDR/mcp.

`

const mcpInstallUsage = `Usage: dcide mcp install claude|opencode [flags]

Registers this dcide as an MCP server with an agent, through the agent's
own command line (claude mcp add, opencode mcp add) so the entry has the
shape that version expects, and installs the agent skill beside it. With
--model or --device the server is pinned to them (as DCIDE_MODEL and
DCIDE_DEVICE in its environment); otherwise it follows the same defaults
as every dcide command. CLAUDE and OPENCODE name the agents' programs when
they are not on PATH.

`

// runMCP is `dcide mcp`: the stdio server, or `mcp install`.
func runMCP(ctx context.Context, args []string, env Env) error {
	if len(args) > 0 && args[0] == "install" {
		return runMCPInstall(args[1:], env)
	}
	fs := pflag.NewFlagSet("dcide mcp", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	defDaemon := os.Getenv("DCIDE_DAEMON")
	if defDaemon == "" {
		defDaemon = session.DaemonAuto
	}
	mode := fs.String("daemon", defDaemon, "auto: use the loaded model, starting one if none is running; never: load one for this server")
	noDaemon := fs.Bool("no-daemon", false, "same as --daemon never")
	socket := fs.String("socket", "", "the loaded model's socket (default $DCIDE_SOCKET, else the runtime folder)")
	verbose := fs.BoolP("verbose", "v", false, "log each tool call on stderr")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprint(env.Stdout, mcpUsage+fs.FlagUsages())
		return nil
	}
	if fs.NArg() > 0 {
		return usagef("dcide mcp has no %q; dcide mcp --help", fs.Arg(0))
	}
	if *noDaemon {
		*mode = session.DaemonNever
	}
	if *mode != session.DaemonAuto && *mode != session.DaemonNever {
		return usagef("--daemon is auto or never, not %q", *mode)
	}
	level := slog.LevelWarn
	if *verbose {
		level = slog.LevelInfo
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	b := mcpserver.NewLocalBackend(*mode, *socket, env.Exe, env.Version, session.Openers{Open: env.Open, OpenASR: env.OpenASR})
	defer b.Close()
	o := mcpserver.Options{Version: env.Version, Logger: mcpserver.NewLogger(level), Backend: b, Local: true}
	if *mode != session.DaemonNever {
		// What the agent asks is shown in the window as it asks it, by way
		// of the daemon that answers.
		p, err := mcpserver.NewPublisher(*socket)
		if err != nil {
			return err
		}
		defer p.Close()
		o.Activity = p
	}
	return mcpserver.Serve(ctx, o)
}

// installFlags are `dcide mcp install`'s.
type installFlags struct {
	project, noSkill, force, dryRun, fetch, noDaemon bool
	name, model, device                              string
}

func runMCPInstall(args []string, env Env) error {
	fs := pflag.NewFlagSet("dcide mcp install", pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	fs.SortFlags = false
	var f installFlags
	fs.BoolVar(&f.project, "project", false, "register for this project only (Claude Code: .mcp.json; opencode: ./opencode.json), and put the skill in it")
	fs.StringVar(&f.name, "name", "dcide", "the server's name in the agent")
	fs.StringVar(&f.model, "model", "", "pin the decision model (DCIDE_MODEL in the server's environment)")
	fs.StringVar(&f.device, "device", "", "pin the device (DCIDE_DEVICE in the server's environment)")
	fs.BoolVar(&f.noDaemon, "no-daemon", false, "the server loads a model of its own rather than sharing the loaded one")
	fs.BoolVar(&f.noSkill, "no-skill", false, "do not install the agent skill")
	fs.BoolVar(&f.force, "force", false, "replace an installed SKILL.md that differs from this version's, and an existing server entry (Claude Code)")
	fs.BoolVar(&f.fetch, "fetch", false, "download the model now (dcide fetch) rather than on the first question")
	fs.BoolVarP(&f.dryRun, "dry-run", "n", false, "print what would be done, change nothing")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprint(env.Stdout, mcpInstallUsage+fs.FlagUsages())
		return nil
	}
	if fs.NArg() != 1 {
		return usagef("which agent? dcide mcp install claude, or dcide mcp install opencode")
	}
	self := env.Exe
	if p, err := filepath.Abs(self); err == nil {
		self = p
	}
	if p, err := filepath.EvalSymlinks(self); err == nil {
		self = p
	}
	var err error
	switch fs.Arg(0) {
	case "claude", "claude-code":
		err = installClaude(env, f, self)
	case "opencode":
		err = installOpencode(env, f, self)
	default:
		return usagef("unknown agent %q (supported: claude, opencode)", fs.Arg(0))
	}
	if err != nil {
		return err
	}
	if f.fetch {
		return runProg(env, f.dryRun, self, "fetch")
	}
	_, _ = fmt.Fprintln(env.Stdout, "the first question downloads the model (about 2 GB) if it is not yet here; `dcide fetch` gets it now")
	return nil
}

// serverEnv is the environment the server is registered with.
func (f installFlags) serverEnv() []string {
	var out []string
	if f.model != "" {
		out = append(out, "DCIDE_MODEL="+f.model)
	}
	if f.device != "" {
		out = append(out, "DCIDE_DEVICE="+f.device)
	}
	return out
}

// serverArgs are the server's command line after the program.
func (f installFlags) serverArgs() []string {
	if f.noDaemon {
		return []string{"mcp", "--no-daemon"}
	}
	return []string{"mcp"}
}

// runProg runs a program, its output passed through, or says it would.
func runProg(env Env, dry bool, prog string, args ...string) error {
	if dry {
		_, _ = fmt.Fprintf(env.Stdout, "would run: %s %q\n", prog, args)
		return nil
	}
	cmd := exec.Command(prog, args...)
	cmd.Stdout, cmd.Stderr = env.Stdout, env.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s %s: %w", filepath.Base(prog), args[0], err)
	}
	return nil
}

// ClaudeEnv and OpencodeEnv name the agents' programs, for when they are
// not on PATH nor where their installers put them.
const (
	ClaudeEnv   = "CLAUDE"
	OpencodeEnv = "OPENCODE"
)

// findAgent looks in $envName, then PATH, then where the agent's installer
// puts it, which is often not on PATH for a non-interactive shell.
func findAgent(name, envName string, homeDirs ...string) (string, error) {
	if p := os.Getenv(envName); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, d := range homeDirs {
			p := filepath.Join(home, d, name)
			if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
				return p, nil
			}
		}
	}
	return "", fmt.Errorf("%s not found on PATH (set %s to its path)", name, envName)
}

func installClaude(env Env, f installFlags, self string) error {
	scope := "user"
	if f.project {
		scope = "project"
	}
	cl, err := findAgent("claude", ClaudeEnv, filepath.Join(".claude", "local"), filepath.Join(".local", "bin"))
	if err != nil {
		return fmt.Errorf("%w\n\nOr register dcide by hand:\n  claude mcp add --scope %s %s -- %s", err, scope, f.name, shellJoin(append([]string{self}, f.serverArgs()...)))
	}
	if f.force {
		// An entry of that name is refused by add: remove it first. Its
		// absence is no error worth stopping for.
		if f.dryRun {
			_, _ = fmt.Fprintf(env.Stdout, "would run: %s %q\n", cl, []string{"mcp", "remove", "--scope", scope, f.name})
		} else {
			_ = exec.Command(cl, "mcp", "remove", "--scope", scope, f.name).Run()
		}
	}
	args := []string{"mcp", "add", "--scope", scope, f.name}
	for _, e := range f.serverEnv() {
		args = append(args, "-e", e)
	}
	args = append(append(args, "--", self), f.serverArgs()...)
	if err := runProg(env, f.dryRun, cl, args...); err != nil {
		return fmt.Errorf("%w (if it is already registered, --force replaces it)", err)
	}
	if f.noSkill {
		return nil
	}
	dir := filepath.Join(".claude", "skills", "dcide")
	if !f.project {
		home, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		dir = filepath.Join(home, dir)
	}
	return installSkill(env, dir, f.force, f.dryRun)
}

func installOpencode(env Env, f installFlags, self string) error {
	oc, err := findAgent("opencode", OpencodeEnv, filepath.Join(".opencode", "bin"))
	if err != nil {
		return fmt.Errorf("%w\n\nOr add this to opencode.json by hand:\n%s", err, opencodeSnippet(f, self))
	}
	args := []string{"mcp", "add", f.name}
	if !f.project {
		args = append(args, "--global")
	}
	for _, e := range f.serverEnv() {
		args = append(args, "--env", e)
	}
	args = append(append(args, "--", self), f.serverArgs()...)
	if err := runProg(env, f.dryRun, oc, args...); err != nil {
		return err
	}
	if !f.dryRun {
		_, _ = fmt.Fprintln(env.Stdout, "if opencode is already running, `opencode reload` picks this up")
	}
	if f.noSkill {
		return nil
	}
	dir, loaded, err := opencodeSkillDir(f.project)
	if err != nil {
		return err
	}
	if loaded != "" {
		_, _ = fmt.Fprintf(env.Stdout, "skill: opencode already loads %s\n", loaded)
		return nil
	}
	return installSkill(env, dir, f.force, f.dryRun)
}

// opencodeSkillDir is where opencode looks for skills: the project's
// .opencode/skills, or the global config's skills folder. opencode also
// reads ~/.claude/skills, so a skill already installed there for Claude
// Code is enough, and a second copy would only show it twice.
func opencodeSkillDir(project bool) (dir, alreadyLoaded string, err error) {
	if project {
		return filepath.Join(".opencode", "skills", "dcide"), "", nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", "", err
	}
	claude := filepath.Join(home, ".claude", "skills", "dcide", "SKILL.md")
	if _, err := os.Stat(claude); err == nil {
		return "", claude, nil
	}
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	return filepath.Join(cfg, "opencode", "skills", "dcide"), "", nil
}

func opencodeSnippet(f installFlags, self string) string {
	cmd := append([]string{self}, f.serverArgs()...)
	quoted := ""
	for i, c := range cmd {
		if i > 0 {
			quoted += ", "
		}
		quoted += fmt.Sprintf("%q", c)
	}
	envs := ""
	if e := f.serverEnv(); len(e) > 0 {
		envs = ",\n      \"environment\": {"
		for i, kv := range e {
			k, v, _ := bytes.Cut([]byte(kv), []byte("="))
			if i > 0 {
				envs += ", "
			}
			envs += fmt.Sprintf("%q: %q", k, v)
		}
		envs += "}"
	}
	return fmt.Sprintf(`{
  "mcp": {
    %q: {
      "type": "local",
      "command": [%s]%s
    }
  }
}`, f.name, quoted, envs)
}

// shellJoin is args as a shell line, quoted where needed.
func shellJoin(args []string) string {
	out := ""
	for i, a := range args {
		if i > 0 {
			out += " "
		}
		if a == "" || bytes.ContainsAny([]byte(a), " \t\"'$`\\") {
			a = fmt.Sprintf("%q", a)
		}
		out += a
	}
	return out
}

const skillUsage = `Usage: dcide skill install [--dir DIR] [--force] [-n|--dry-run]
       dcide skill print

Installs the agent skill, SKILL.md: when to reach for dcide, the shapes of
its MCP tools' arguments, how to write questions, and the pitfalls. Claude
Code reads it from ~/.claude/skills/dcide (the default), opencode from
there too. 'dcide mcp install' installs it already.

`

// runSkill is `dcide skill`.
func runSkill(args []string, env Env) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" {
		_, _ = fmt.Fprint(env.Stdout, skillUsage)
		return nil
	}
	sub := args[0]
	fs := pflag.NewFlagSet("dcide skill "+sub, pflag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	dir := fs.String("dir", "", "the skill's folder (default ~/.claude/skills/dcide)")
	force := fs.Bool("force", false, "replace a SKILL.md that differs from this version's")
	dry := fs.BoolP("dry-run", "n", false, "print what would be done, change nothing")
	if err := fs.Parse(args[1:]); err != nil {
		return usageError{Err: err}
	}
	switch sub {
	case "print":
		_, err := env.Stdout.Write(skill.Content)
		return err
	case "install":
		d := *dir
		if d == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			d = filepath.Join(home, ".claude", "skills", "dcide")
		}
		return installSkill(env, d, *force, *dry)
	}
	return usagef("dcide skill has no %q (install, print)", sub)
}

// installSkill writes SKILL.md into dir. One already there is kept when it
// is this version's, and refused when it differs (edited, or another
// version's) unless force.
func installSkill(env Env, dir string, force, dry bool) error {
	path := filepath.Join(dir, "SKILL.md")
	if cur, err := os.ReadFile(path); err == nil {
		if bytes.Equal(cur, skill.Content) {
			_, _ = fmt.Fprintf(env.Stdout, "skill: %s is up to date\n", path)
			return nil
		}
		if !force {
			return fmt.Errorf("%s exists and differs from this dcide's skill (edited, or from another version); --force replaces it", path)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if dry {
		_, _ = fmt.Fprintf(env.Stdout, "would write %s\n", path)
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, skill.Content, 0o644); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(env.Stdout, "skill: wrote %s\n", path)
	return nil
}
