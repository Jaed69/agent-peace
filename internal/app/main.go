// agent-peace decides how much work a machine can take right now: how many
// coding subagents, how many heavy commands, and how much memory the agents may
// use.
package app

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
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
  agent-peace report              write ~/agent-peace-report.txt: the machine and how
                                  the calls of agents went; nothing is sent

Evaluate tools, only when you ask:
  agent-peace choose "WHAT YOU NEED"
                                  before building or installing: what this machine
                                  has, what was measured, and what to answer first
  agent-peace measure [--runs N] [--seconds N] [--name NAME] [--json] -- COMMAND
                                  time, CPU, memory and disk of a command, against the
                                  last time; --seconds for programs that stay on
  agent-peace compare [--runs N] [--seconds N] [--json] "COMMAND" "COMMAND"...
                                  the same task with several tools (5 runs of each)
  agent-peace checkup [--all] [--time] [--json]
                                  what this chat wastes; --all, the whole machine;
                                  --time, where the agents' time went in 7 days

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
                                  --waited MS says an agent's call asks, so that it
                                  is counted, and --took MS how long an answer took.
  agent-peace release ID          give back an approval that will not be used
                                  (--refused heavy:CODE|subagent:CODE counts a call
                                  that gave up)
  agent-peace service [--release] keep the memory ceiling of the agents (run by
                                  systemd); --release gives back the previous limits
                                  (exit 1 if it cannot)

Exit code of subagent and heavy: 0 yes, 1 no.
Optional settings: ~/.config/agent-peace/config.json
`

// options accepted by each command.
var commands = map[string][]string{
	"status":      {"--json", "--chat"},
	"subagent":    {"--json", "--keep", "--turn", "--chat", "--waited", "--took"},
	"heavy":       {"--json", "--keep", "--turn", "--chat", "--waited", "--took"},
	"release":     {"--refused", "--waited", "--took"}, // after the id
	"report":      {},
	"learned":     {"--json", "--all"},
	"on":          {"--project", "--all", "--chat"},
	"off":         {"--project", "--all", "--chat"},
	"service":     {"--release"},
	"install":     {"--dry-run"},
	"uninstall":   {"--dry-run"},
	"docker-json": {"add", "remove"}, // used by docker/install-docker.sh
}

// evaluators read their own arguments: a command or a text of the user.
var evaluators = map[string]func(args []string, out, errOut io.Writer) int{
	"measure": runMeasure,
	"compare": runCompare,
	"choose":  runChoose,
	"checkup": runCheckup,
}

type options struct {
	flags        map[string]bool
	asker        asker
	waited, took int    // milliseconds, for the count; -1 not said
	refused      string // kind:code of a call that gave up
}

// takesValue are the options followed by their value.
var takesValue = []string{"--keep", "--turn", "--chat", "--waited", "--took", "--refused"}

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
		fmt.Fprintln(out, "agent-peace", version())
		return 0
	}
	if evaluate, ok := evaluators[command]; ok {
		if slices.Contains([]string{"--help", "-h"}, append(args, "")[0]) {
			fmt.Fprint(out, help)
			return 0
		}
		return evaluate(args, out, errOut)
	}
	accepted, known := commands[command]
	opts := options{flags: map[string]bool{}, waited: -1, took: -1}
	given, id := args, ""
	if command == "release" {
		if known = len(args) > 0 && !strings.HasPrefix(args[0], "-"); known {
			id, args = args[0], args[1:]
		}
	}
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
		case args[i] == "--waited" || args[i] == "--took":
			ms, err := strconv.Atoi(args[i+1])
			if known = err == nil && ms >= 0; known {
				if args[i] == "--waited" {
					opts.waited = ms
				} else {
					opts.took = ms
				}
				i++
			}
		case args[i] == "--refused":
			kind, code, _ := strings.Cut(args[i+1], ":")
			if known = (kind == "heavy" || kind == "subagent") && code != ""; known {
				i++
				opts.refused = args[i]
			}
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
		given = []string{"--project", "--all"}
	}
	if !known {
		fmt.Fprintf(errOut, "agent-peace: wrong usage: %q. See: agent-peace help\n", strings.Join(append([]string{command}, given...), " "))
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
		// The answer is out before anything is counted.
		// Only an agent's call says how long it has waited. A refusal is final if
		// it will not ask again; otherwise `release` says how it ended.
		final := a.Allowed || a.Sibling || opts.asker.turn == ""
		if opts.waited >= 0 && final && (a.Heavy == nil || *a.Heavy) {
			refused := ""
			if !a.Allowed {
				refused = codeOf(a.Code) // never counted as let through
			}
			count(ending{command == "heavy", refused, a.failed, opts.waited, opts.took})
		}
		if !a.Allowed {
			return 1
		}
	case "release":
		if err := release(id); err != nil {
			fmt.Fprintf(errOut, "agent-peace: %v\n", err) // the approval expires by itself
		}
		if opts.refused != "" {
			fmt.Fprintln(out, "{}") // the place is free: nobody waits for the count
			kind, code, _ := strings.Cut(opts.refused, ":")
			count(ending{kind == "heavy", code, false, max(opts.waited, 0), opts.took})
		}
	case "report":
		return writeReport(out, errOut)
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

// Main runs the program with the arguments of the command line.
func Main() { os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
