// agent-peace decides how much work a machine can take right now: how many
// coding subagents, how many heavy commands, and how much memory the agents may
// use.
package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
)

const help = `agent-peace: how much work this machine can take right now.

  agent-peace [status] [--json]   the machine, the limits of this moment and what
                                  each running heavy command takes
  agent-peace on [--project|--all]    turn it on for this chat, this folder or everything
  agent-peace off [--project|--all]   turn it off (/agent-peace does the same in a chat)
  agent-peace learned [--all] [--json]
                                  what it has learned about each heavy command of
                                  this folder; with --all, of every project
  agent-peace install [--dry-run]     install for your user, without root, turned off
  agent-peace uninstall [--dry-run]   turn everything off and leave it all as it was
  agent-peace help                this help
  agent-peace --version           the version

Used by the extension and the service:
  agent-peace subagent [--json]   may another subagent start? (yes keeps a place)
  agent-peace heavy [--json]      may this command start? (read from standard input)
                                  Who waits goes in order. --turn names its place in
                                  the queue, --chat the asking process, --keep the
                                  approvals it still holds.
  agent-peace release ID          give back an approval that will not be used
  agent-peace service [--release] keep the memory ceiling of the agents (run by
                                  systemd); --release gives back the previous limits
                                  (exit 1 if it cannot)

Exit code of subagent and heavy: 0 yes, 1 no.
Optional settings: ~/.config/agent-peace/config.json
`

// options accepted by each command.
var commands = map[string][]string{
	"status":      {"--json", "--chat"},
	"subagent":    {"--json", "--keep", "--turn", "--chat"},
	"heavy":       {"--json", "--keep", "--turn", "--chat"},
	"learned":     {"--json", "--all"},
	"on":          {"--project", "--all", "--chat"},
	"off":         {"--project", "--all", "--chat"},
	"service":     {"--release"},
	"install":     {"--dry-run"},
	"uninstall":   {"--dry-run"},
	"docker-json": {"add", "remove"}, // used by docker/install-docker.sh
}

type options struct {
	flags map[string]bool
	asker asker
}

// takesValue are the options followed by their value.
var takesValue = []string{"--keep", "--turn", "--chat"}

func run(args []string, in io.Reader, out, errOut io.Writer) int {
	command := "status"
	if len(args) > 0 && args[0] != "--json" {
		command, args = args[0], args[1:]
	}
	if command == "help" || command == "--help" || command == "-h" {
		fmt.Fprint(out, help)
		return 0
	}
	if command == "--version" {
		version := "(unknown)"
		if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
			version = info.Main.Version // the tag, when built with `go install`
		}
		fmt.Fprintln(out, "agent-peace", version)
		return 0
	}
	if command == "release" && len(args) == 1 {
		if err := release(args[0]); err != nil {
			fmt.Fprintf(errOut, "agent-peace: %v\n", err) // the approval expires by itself
		}
		return 0
	}
	accepted, known := commands[command]
	opts := options{flags: map[string]bool{}}
	for i := 0; known && i < len(args); i++ {
		switch {
		case !slices.Contains(accepted, args[i]):
			known = false
		case !slices.Contains(takesValue, args[i]):
			opts.flags[args[i]] = true
		case i+1 == len(args):
			known = false
		case args[i] == "--keep":
			i++
			opts.asker.keep = append(opts.asker.keep, args[i])
		case args[i] == "--turn":
			i++
			opts.asker.turn = args[i]
		default: // --chat
			chat, err := strconv.Atoi(args[i+1])
			if known = err == nil && chat > 0; known {
				i++
				opts.asker.chat = chat
			}
		}
	}
	if opts.flags["--project"] && opts.flags["--all"] {
		known = false
		args = []string{"--project", "--all"}
	}
	if !known {
		fmt.Fprintf(errOut, "agent-peace: wrong usage: %q. See: agent-peace help\n", strings.Join(append([]string{command}, args...), " "))
		return 2
	}

	switch command {
	case "status":
		s := status(loadConfig(errOut), opts.asker.chat)
		if opts.flags["--json"] {
			printJSON(out, s)
		} else {
			fmt.Fprint(out, s.text())
		}
	case "subagent", "heavy":
		a := decide(command, in, opts.asker, errOut)
		if opts.flags["--json"] {
			printJSON(out, a)
		} else {
			fmt.Fprintln(out, a.text())
		}
		if !a.Allowed {
			return 1
		}
	case "learned":
		list := learned(currentProject(), opts.flags["--all"])
		// A command is about where it runs unless a wider scope is named; the rest is
		// announced.
		if others := len(learned("", true)) - len(list); others > 0 {
			fmt.Fprintf(errOut, "agent-peace: only this folder; %d learned command(s) in others: agent-peace learned --all\n", others)
		}
		if opts.flags["--json"] {
			printJSON(out, list)
		} else {
			printLearned(out, list)
		}
	case "on", "off":
		return toggle(command == "on", opts, out, errOut)
	case "service":
		if opts.flags["--release"] {
			if err := releaseCeiling(limitsPath()); err != nil {
				fmt.Fprintf(errOut, "agent-peace: %v\n", err)
				return 1
			}
		} else {
			serve(errOut)
		}
	case "install":
		return install(opts.flags["--dry-run"], out, errOut)
	case "uninstall":
		return uninstall(opts.flags["--dry-run"], out, errOut)
	case "docker-json":
		return dockerJSON(opts.flags["remove"], in, out, errOut)
	}
	return 0
}

func printJSON(out io.Writer, value any) {
	encoder := json.NewEncoder(out)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(value)
}

func main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
