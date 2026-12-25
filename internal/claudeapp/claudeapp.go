// Package claudeapp makes a shared Claude Code session show up in the Claude
// app (and claude.ai/code) as well, by turning on Claude Code's own Remote
// Control in the command setu runs. setu never talks to Anthropic itself.
package claudeapp

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"unicode"
)

const flagName = "--remote-control"

// Note says what Remote Control means for a share: it is a second way in,
// which nothing setu enforces applies to.
const Note = "Claude app: the session also appears in the Claude app and at claude.ai/code, for the account Claude Code is signed in to. " +
	"That path goes through Anthropic, which stores the transcript; setu's links, passwords, pairing, block lists and audit log do not cover it."

// subcommands of claude run something other than an interactive session, and
// ignore --remote-control without saying so.
var subcommands = []string{
	"accept-program", "agents", "attach", "auth", "auto-mode", "doctor", "gateway", "import",
	"install", "kill", "logs", "mcp", "plugin", "plugins", "purge", "rc", "remote-control",
	"respawn", "rm", "setup-token", "stop", "ultrareview", "update", "upgrade",
}

// IsClaude reports whether command runs Claude Code itself.
func IsClaude(command []string) bool {
	if len(command) == 0 {
		return false
	}
	// Both separators, whatever the OS: filepath.Base would not do.
	base := strings.ToLower(command[0][strings.LastIndexAny(command[0], `/\`)+1:])
	for _, ext := range []string{".exe", ".cmd", ".bat", ".ps1"} {
		base = strings.TrimSuffix(base, ext)
	}
	return base == "claude"
}

// options returns claude's arguments up to "--": what follows is the prompt.
func options(command []string) []string {
	args := command[1:]
	if i := slices.Index(args, "--"); i >= 0 {
		args = args[:i]
	}
	return args
}

func isFlag(arg string) bool {
	return arg == flagName || strings.HasPrefix(arg, flagName+"=") || arg == "--rc" || strings.HasPrefix(arg, "--rc=")
}

// Enabled reports whether command already turns Remote Control on.
func Enabled(command []string) bool {
	return IsClaude(command) && slices.ContainsFunc(options(command), isFlag)
}

// Enable returns command with Remote Control on, naming the session in the
// app. A command that already asks for it is returned unchanged.
func Enable(command []string, name string) ([]string, error) {
	if !IsClaude(command) {
		return nil, errors.New("--claude-app needs Claude Code itself as the command, for example: -- claude")
	}
	if Enabled(command) {
		return command, nil
	}
	args := options(command)
	if len(args) > 0 && slices.Contains(subcommands, args[0]) {
		return nil, fmt.Errorf("--claude-app works with an interactive session, not `claude %s`", args[0])
	}
	for _, a := range args {
		switch a {
		case "-p", "--print", "--bg", "--background":
			return nil, fmt.Errorf("--claude-app works with an interactive session, not `claude %s`", a)
		}
	}
	// The name is an optional value, so it must be attached with "=": as a
	// separate argument, or left out, claude could take the prompt for it.
	out := []string{command[0], flagName + "=" + cleanName(name)}
	return append(out, command[1:]...), nil
}

// Disable returns command without the flag that Enable adds. Forms a person
// wrote with a separate name are refused: the name could be a prompt.
func Disable(command []string) ([]string, error) {
	if !Enabled(command) {
		return command, nil
	}
	n := len(options(command)) + 1
	var out []string
	for i, a := range command {
		if i > 0 && i < n && isFlag(a) {
			if !strings.Contains(a, "=") && i+1 < n && !strings.HasPrefix(command[i+1], "-") {
				return nil, fmt.Errorf("cannot tell whether %q is a session name or a prompt: add the profile again without %s", command[i+1], a)
			}
			continue
		}
		out = append(out, a)
	}
	return out, nil
}

// cleanName keeps a session name to characters that need no quoting in any
// shell: on Windows the command line may pass through cmd.exe.
func cleanName(name string) string {
	name = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || strings.ContainsRune("._-", r) {
			return r
		}
		return '-'
	}, name)
	if r := []rune(name); len(r) > 64 {
		name = string(r[:64])
	}
	if name = strings.Trim(name, "-."); name == "" {
		return "setu"
	}
	return name
}

// Blockers names the environment variables set here that keep Remote Control
// off: it needs a claude.ai login and Anthropic's own API endpoint. Claude
// Code starts normally with them, so the session would just never appear.
func Blockers() []string {
	var out []string
	for _, k := range []string{
		"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
		"CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC", "CLAUDE_CODE_DISABLE_FEATURE_FLAGS",
	} {
		if v := os.Getenv(k); v != "" && v != "0" && v != "false" {
			out = append(out, k)
		}
	}
	if u := os.Getenv("ANTHROPIC_BASE_URL"); u != "" && strings.TrimRight(u, "/") != "https://api.anthropic.com" {
		out = append(out, "ANTHROPIC_BASE_URL")
	}
	return out
}
