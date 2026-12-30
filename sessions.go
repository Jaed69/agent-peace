package main

// `checkup --time`: where the agents' time went, from their session logs. The
// logs are private: only times, tool names and the kind of each command are used,
// and only totals come out.

import (
	"bufio"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	timeDays    = 7
	maxLogLine  = 64 << 20
	oftenRuns   = 100
	slowSeconds = 0.1
	worthTotal  = 300 // seconds
)

var timeKinds = []string{"model", "tests and builds", "containers", "remote", "waits", "edits",
	"reads and searches", "subagents", "web", "memory", "other commands", "other tools"}

// commandKind sorts a command line into one kind.
func commandKind(text string, cfg config) string {
	switch classifyText(text, cfg.ExtraHeavy, 0) {
	case plainJob:
		return "tests and builds"
	case dockerJob:
		return "containers"
	}
	seen := map[string]bool{}
	var walk func(text string, depth int)
	walk = func(text string, depth int) {
		for _, words := range splitCommands(text) {
			words = normalise(words)
			if len(words) == 0 {
				continue
			}
			if script, ok := shellScript(words); ok && depth < 5 {
				walk(script, depth+1)
				continue
			}
			switch name, args := words[0], words[1:]; {
			case oneOf(name, "docker docker-compose docker-buildx podman podman-compose"):
				seen["containers"] = true
			case oneOf(name, "ssh agent-ssh gh curl wget"):
				seen["remote"] = true
			case name == "git":
				if rest := skipOptions(args, "-C -c --git-dir --work-tree"); len(rest) > 0 && oneOf(rest[0], "push fetch pull clone") {
					seen["remote"] = true
				}
			case name == "sleep":
				seen["waits"] = true
			}
		}
	}
	walk(text, 0)
	for _, kind := range []string{"containers", "remote", "waits"} {
		if seen[kind] {
			return kind
		}
	}
	return "other commands"
}

func toolKind(name string) string {
	switch {
	case oneOf(name, "edit write"):
		return "edits"
	case oneOf(name, "read grep find ls"):
		return "reads and searches"
	case strings.HasPrefix(name, "subagent_"):
		return "subagents"
	case strings.HasPrefix(name, "ask_user"):
		return "waits"
	case name == "infobueso" || name == "browser" || strings.HasPrefix(name, "web_") || strings.HasPrefix(name, "fetch_"):
		return "web"
	case strings.HasPrefix(name, "mem_"):
		return "memory"
	}
	return "other tools"
}

// simpleProgram names the program of a line that holds one command, "" otherwise.
// Moving to a folder and setting the shell up take no time: they do not count.
func simpleProgram(text string) string {
	commands := slices.DeleteFunc(splitCommands(text), func(words []string) bool { return oneOf(words[0], "cd set export") })
	if len(commands) != 1 {
		return ""
	}
	typed := dropPrefixWords(commands[0])
	if len(normalise(typed)) == 0 || strings.Contains(typed[0], "://") {
		return ""
	}
	name := jobName(typed)
	for _, word := range strings.Fields(name) {
		if !cleanName.MatchString(word) {
			return ""
		}
	}
	return name
}

type timeKind struct {
	Name    string  `json:"name"`
	Hours   float64 `json:"hours"`
	Percent float64 `json:"percent"`
	Calls   int     `json:"calls"`

	Mostly []string `json:"mostly,omitempty"` // the biggest of the other tools

	seconds float64
}

type timeProgram struct {
	Name     string  `json:"name"`
	Runs     int     `json:"runs"`
	MedianMS int     `json:"median_ms"`
	TotalS   float64 `json:"total_s"`

	times []float64
	kind  string
}

type timeReport struct {
	Days     int            `json:"days"`
	Scope    string         `json:"scope"` // "folder" or "all"
	Sessions int            `json:"sessions"`
	Hours    float64        `json:"total_hours"`
	Kinds    []*timeKind    `json:"categories"`
	Programs []*timeProgram `json:"programs"`
	Findings []finding      `json:"findings"`
}

type timeCount struct {
	cfg      config
	since    time.Time
	folder   string // "" for every session
	kinds    map[string]*timeKind
	programs map[string]*timeProgram
	others   map[string]float64 // seconds of each tool of no kind
	sessions int
	unread   int // files or folders that could not be read
}

func (t *timeCount) add(kind string, ms float64) {
	k := t.kinds[kind]
	k.Calls++
	k.seconds += max(ms, 0) / 1000
}

// call counts one tool call; command is only there for the shell tools.
func (t *timeCount) call(name, command string, ms float64) {
	if name != "bash" && name != "bash_background" {
		kind := toolKind(name)
		t.add(kind, ms)
		if kind == "other tools" && cleanName.MatchString(name) {
			t.others[name] += max(ms, 0) / 1000
		}
		return
	}
	kind := commandKind(command, t.cfg)
	t.add(kind, ms)
	// A background job's time is not the time its launch took.
	if program := simpleProgram(command); name == "bash" && program != "" && ms > 0 {
		p := t.programs[program]
		if p == nil {
			p = &timeProgram{Name: program, kind: kind}
			t.programs[program] = p
		}
		p.times = append(p.times, ms/1000)
	}
}

// Only what is needed is decoded: no text, output or result.
type logLine struct {
	Type      string `json:"type"`
	Cwd       string `json:"cwd"`
	Timestamp string `json:"timestamp"`
	Message   struct {
		Role       string  `json:"role"`
		DurationMS float64 `json:"durationMs"`
		ToolCallID string  `json:"toolCallId"`
		ToolName   string  `json:"toolName"`
		Content    []struct {
			Type      string          `json:"type"`
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		} `json:"content"`
		NestedCalls *struct {
			Calls []struct {
				Name       string          `json:"name"`
				DurationMS float64         `json:"durationMs"`
				Arguments  json.RawMessage `json:"arguments"`
			} `json:"calls"`
		} `json:"nestedCalls"`
	} `json:"message"`
}

func commandOf(arguments json.RawMessage) string {
	var a struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(arguments, &a)
	return a.Command
}

// inside reports whether the folder dir is the wanted one or below it.
func (t *timeCount) inside(dir string) bool {
	if t.folder == "" {
		return true
	}
	if dir == "" {
		return false
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	return len(switches{Projects: []string{t.folder}}.covering(dir)) > 0
}

// read goes through one log line by line: lines can be many MB.
func (t *timeCount) read(file string) {
	open, err := os.Open(file)
	if err != nil {
		t.unread++
		return
	}
	defer open.Close()
	input := bufio.NewReaderSize(open, 64<<10)
	commands := map[string]string{} // of the calls waiting for their result
	var line []byte
	wanted, counted, tooLong := t.folder == "", false, false
	for first := true; ; {
		chunk, err := input.ReadSlice('\n')
		if tooLong = tooLong || len(line)+len(chunk) > maxLogLine; !tooLong {
			line = append(line, chunk...)
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		var entry logLine
		var wrongType *json.UnmarshalTypeError // e.g. a text where blocks are usual
		if decode := json.Unmarshal(line, &entry); !tooLong && (decode == nil || errors.As(decode, &wrongType)) {
			if first && entry.Type == "session" {
				wanted = t.inside(entry.Cwd)
			}
			if !wanted {
				return
			}
			if at, bad := time.Parse(time.RFC3339Nano, entry.Timestamp); entry.Type == "message" && bad == nil && !at.Before(t.since) {
				counted = true
				t.message(&entry, commands)
			}
		}
		first, tooLong, line = false, false, line[:0]
		if err != nil {
			break
		}
	}
	if counted {
		t.sessions++
	}
}

func (t *timeCount) message(entry *logLine, commands map[string]string) {
	m := &entry.Message
	switch m.Role {
	case "assistant":
		t.add("model", m.DurationMS)
		for _, block := range m.Content {
			if block.Type == "toolCall" && (block.Name == "bash" || block.Name == "bash_background") {
				commands[block.ID] = commandOf(block.Arguments)
			}
		}
	case "toolResult":
		command := commands[m.ToolCallID]
		delete(commands, m.ToolCallID)
		if m.NestedCalls != nil && len(m.NestedCalls.Calls) > 0 {
			for _, inner := range m.NestedCalls.Calls { // a script's calls, not the script
				t.call(inner.Name, commandOf(inner.Arguments), inner.DurationMS)
			}
			return
		}
		t.call(m.ToolName, command, m.DurationMS)
	}
}

func (t *timeCount) report() timeReport {
	report := timeReport{Days: timeDays, Scope: "folder", Sessions: t.sessions,
		Kinds: []*timeKind{}, Programs: []*timeProgram{}, Findings: []finding{}}
	if t.folder == "" {
		report.Scope = "all"
	}
	var total float64
	for _, k := range t.kinds {
		total += k.seconds
	}
	round := func(v float64) float64 { return float64(int(v*100+0.5)) / 100 }
	report.Hours = round(total / 3600)
	for _, name := range timeKinds {
		if k := t.kinds[name]; k.Calls > 0 {
			k.Hours = round(k.seconds / 3600)
			if total > 0 {
				k.Percent = round(100 * k.seconds / total)
			}
			if name == "other tools" { // a large share says nothing without names
				names := slices.Sorted(maps.Keys(t.others))
				k.Mostly = biggest(names, 2, func(n string) float64 { return t.others[n] }, func(n string) string { return n })
			}
			report.Kinds = append(report.Kinds, k)
		}
	}
	var programs []*timeProgram
	for _, p := range t.programs {
		slices.Sort(p.times)
		middle := len(p.times) / 2
		median := p.times[middle]
		if len(p.times)%2 == 0 {
			median = (median + p.times[middle-1]) / 2
		}
		for _, seconds := range p.times {
			p.TotalS += seconds
		}
		p.Runs, p.MedianMS, p.TotalS = len(p.times), int(median*1000+0.5), round(p.TotalS)
		programs = append(programs, p)
	}
	slices.SortFunc(programs, func(a, b *timeProgram) int {
		return cmp.Or(cmp.Compare(b.TotalS, a.TotalS), cmp.Compare(a.Name, b.Name))
	})
	report.Programs = append(report.Programs, programs[:min(8, len(programs))]...)
	for _, p := range programs {
		if p.Runs >= oftenRuns && float64(p.MedianMS) >= slowSeconds*1000 && p.TotalS >= worthTotal && p.kind != "waits" {
			report.Findings = append(report.Findings, finding{Kind: "often and slow", Name: p.Name,
				Found: fmt.Sprintf("%s ran %d times, median %s, %s in all", p.Name, p.Runs, took(float64(p.MedianMS)/1000), took(p.TotalS)),
				Do:    "worth measuring with `agent-peace measure` before changing anything",
				Saves: "unknown until measured"})
			break
		}
	}
	return report
}

func took(seconds float64) string {
	switch {
	case seconds >= 3600:
		return fmt.Sprintf("%.1f h", seconds/3600)
	case seconds >= 60:
		return fmt.Sprintf("%.1f min", seconds/60)
	case seconds >= 1:
		return fmt.Sprintf("%.1f s", seconds)
	}
	return fmt.Sprintf("%.0f ms", seconds*1000)
}

func checkupTime(cfg config, all, asJSON bool, out, errOut io.Writer) int {
	t := &timeCount{cfg: cfg, since: time.Now().Add(-timeDays * 24 * time.Hour),
		kinds: map[string]*timeKind{}, programs: map[string]*timeProgram{}, others: map[string]float64{}}
	for _, name := range timeKinds {
		t.kinds[name] = &timeKind{Name: name}
	}
	if !all {
		folder, err := realFolder()
		if err != nil {
			fmt.Fprintln(errOut, "agent-peace: cannot tell which folder this is; use: agent-peace checkup --time --all")
			return 1
		}
		t.folder = folder
	}
	root := filepath.Join(locate().agentHome, "sessions")
	if real, err := filepath.EvalSymlinks(root); err == nil {
		root = real
	}
	_ = filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.unread++
		}
		if err != nil || entry.IsDir() || !strings.HasSuffix(file, ".jsonl") {
			return nil
		}
		if info, err := entry.Info(); err == nil && info.Mode().IsRegular() && !info.ModTime().Before(t.since) {
			t.read(file)
		}
		return nil
	})
	if t.unread > 0 {
		fmt.Fprintf(errOut, "agent-peace: %d session file(s) or folder(s) could not be read: the times are too low.\n", t.unread)
	}
	report := t.report()
	if asJSON {
		printJSON(out, report)
		return 0
	}
	what := "sessions of this folder and below (--all: every session)"
	if all {
		what = "every session"
	}
	fmt.Fprintf(out, "Where agent time went in the last %d days: %s.\n", timeDays, what)
	if report.Sessions == 0 {
		fmt.Fprintln(out, "No session logs with messages from those days.")
		return 0
	}
	fmt.Fprintf(out, "%d session(s), %s in all. Calls made in parallel count each.\n\n", report.Sessions, took(report.Hours*3600))
	fmt.Fprintf(out, "%10s %6s %7s  %s\n", "time", "%", "calls", "in")
	for _, k := range report.Kinds {
		name := k.Name
		if len(k.Mostly) > 0 {
			name += " (mostly " + strings.Join(k.Mostly, ", ") + ")"
		}
		fmt.Fprintf(out, "%10s %4.0f %% %7d  %s\n", took(k.seconds), k.Percent, k.Calls, name)
	}
	if len(report.Programs) > 0 {
		fmt.Fprintf(out, "\nCommands run alone, by total time:\n%10s %6s %8s  %s\n", "total", "runs", "median", "program")
		for _, p := range report.Programs {
			fmt.Fprintf(out, "%10s %6d %8s  %s\n", took(p.TotalS), p.Runs, took(float64(p.MedianMS)/1000), p.Name)
		}
	}
	for _, f := range report.Findings {
		fmt.Fprintf(out, "\n%s: %s.\n", f.Found, f.Do)
	}
	return 0
}
