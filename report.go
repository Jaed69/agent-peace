package main

// `agent-peace report`, and the count it reads: how the calls of agents ended.
// Both stay on this computer. The count holds numbers, days and the fixed codes
// below, never a name, a command or a path, so that a report can be shared.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"
)

// refusals are the reasons a call is refused for, by code. A code that is not
// here is kept as the last one, whoever says it.
var refusals = []struct{ code, text string }{
	{"queue", "others waiting first"},
	{"slots", "no free turn (heavy_slots)"},
	{"not-started", "an approved command has not started yet"},
	{"settling", "a new job is not measured yet"},
	{"max-jobs", "the most jobs for the cores"},
	{"memory", "not enough memory"},
	{"cpu", "not enough CPU"},
	{"low-memory", "almost no free memory"},
	{"max-agents", "the most subagents for the machine"},
	{"share", "another chat's turn"},
	{"sibling", "another call of the same message"},
	{"memory-pressure", "memory pressure"},
	{"disk-pressure", "disk saturated"},
	{"cpu-pressure", "CPU saturated"},
	{"disk-swap", "writing to disk swap"},
	{"temperature", "CPU too hot"},
	{"battery", "low battery"},
	{"other", "another reason"},
}

const (
	countsVersion = 1
	countsBytes   = 4096 // a count is far under this; a bigger file is not one
)

// Upper bounds of the groups, in milliseconds; the last group has none.
var (
	waitBounds   = [...]int{5_000, 10_000, 30_000}
	answerBounds = [...]int{50, 200, 1_000, 3_000}
)

type tally struct {
	AtOnce  int            `json:"at_once"`
	Waited  int            `json:"after_waiting"`
	Refused map[string]int `json:"refused,omitempty"`
}

// counts is written by the program only.
type counts struct {
	Version   int    `json:"version"`
	Since     string `json:"since"`
	Heavy     tally  `json:"heavy"`
	Subagents tally  `json:"subagents"`
	Waits     [4]int `json:"waits"`
	LongestMs int    `json:"longest_wait_ms"`
	Answers   [5]int `json:"answer_times"`
	SlowestMs int    `json:"slowest_answer_ms"`
	Errors    int    `json:"errors"` // answered yes because something failed
}

// failures is written by the extension only: what the program cannot see.
type failures struct {
	Version int    `json:"version"`
	Since   string `json:"since"`
	Missing int    `json:"missing"`
	Error   int    `json:"error"`
	Slow    int    `json:"slow"`
}

// ending is how one call of an agent ended.
type ending struct {
	heavy          bool
	refused        string // the code; empty if it was let through
	failed         bool
	waitedMs, took int // took: how long an answer took to arrive; -1 unknown
}

func countsPath() string   { return statePath("counts.json") }
func failuresPath() string { return statePath("failures.json") }

func statePath(name string) string {
	return filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), "agent-peace", name)
}

// readNumbers reads one of the two files. Without one, or with one that cannot
// be understood, it starts from nothing. newer: a later version wrote it.
func readNumbers[T any](path string) (numbers T, newer bool, err error) {
	var none T
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return none, false, nil
	case err != nil:
		return none, false, err
	case !info.Mode().IsRegular(): // a pipe would hang whoever reads it
		return none, false, fmt.Errorf("%s is not a file", path)
	case info.Size() > countsBytes:
		return none, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return none, false, err
	}
	var head struct{ Version int }
	_ = json.Unmarshal(data, &head)
	if head.Version > countsVersion {
		return none, true, nil
	}
	if head.Version != countsVersion || json.Unmarshal(data, &numbers) != nil {
		return none, false, nil
	}
	return numbers, false, nil
}

// count adds one call. Whatever fails, a count is lost and nothing else: it says
// nothing, and it waits for others about a second at most. The answer is out
// by then, and the extension does not wait for this.
func count(o ending) {
	path := countsPath()
	// The folder is there wherever agent-peace is on; it is not made here.
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return
	}
	defer dir.Close() // releases the lock
	for tries := 0; ; tries++ {
		err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) || tries == 1000 {
			return
		}
		time.Sleep(time.Millisecond)
	}
	c, newer, err := readNumbers[counts](path)
	if newer || err != nil {
		return
	}
	c.add(o)
	if data, err := json.Marshal(c); err == nil {
		_ = writeAtomic(path, data, 0o600)
	}
}

func (c *counts) add(o ending) {
	c.Version = countsVersion
	c.Since = day(c.Since)
	calls := &c.Subagents
	if o.heavy {
		calls = &c.Heavy
	}
	switch {
	case o.failed:
		c.Errors++
	case o.refused != "":
		calls.Refused = fold(calls.Refused)
		if calls.Refused == nil {
			calls.Refused = map[string]int{}
		}
		calls.Refused[codeOf(o.refused)]++
	case o.waitedMs > 0:
		calls.Waited++
	default:
		calls.AtOnce++
	}
	if o.waitedMs > 0 {
		c.Waits[group(o.waitedMs, waitBounds[:])]++
		c.LongestMs = max(c.LongestMs, o.waitedMs)
	}
	if o.took >= 0 {
		c.Answers[group(o.took, answerBounds[:])]++
		c.SlowestMs = max(c.SlowestMs, o.took)
	}
}

// day is since if it is a day, else today.
func day(since string) string {
	if _, err := time.Parse(time.DateOnly, since); err == nil {
		return since
	}
	return time.Now().UTC().Format(time.DateOnly)
}

func codeOf(code string) string {
	for _, r := range refusals {
		if r.code == code {
			return code
		}
	}
	return "other"
}

// fold puts whatever else a file holds into the last code.
func fold(refused map[string]int) map[string]int {
	if refused == nil {
		return nil
	}
	kept := map[string]int{}
	for code, n := range refused {
		kept[codeOf(code)] += n
	}
	return kept
}

func group(ms int, bounds []int) int {
	if i := slices.IndexFunc(bounds, func(bound int) bool { return ms <= bound }); i >= 0 {
		return i
	}
	return len(bounds)
}

// --- the report ---

const (
	reportTitle = "agent-peace report\n" // also how a report of ours is recognised
	reportName  = "agent-peace-report.txt"
	issueURL    = "https://github.com/Jaed69/agent-peace/issues/new?template=report.md"
)

// writeReport is `agent-peace report`.
func writeReport(out, errOut io.Writer) int {
	home, err := os.UserHomeDir()
	path := filepath.Join(home, reportName)
	if err == nil && !replaceable(path) {
		err = fmt.Errorf("%s is not a report of agent-peace; move it away and run this again", path)
	}
	if err == nil {
		err = writeAtomic(path, []byte(reportText(newReader())), 0o600)
	}
	if err != nil {
		fmt.Fprintf(errOut, "agent-peace: no report was written: %v\n", err)
		return 1
	}
	fmt.Fprintf(out, "Report written to %s\nNothing was sent. To share it, read it and paste it into a new issue (issues are public):\n%s\n",
		path, issueURL)
	return 0
}

// replaceable: there is nothing at path, or an earlier report.
func replaceable(path string) bool {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	start := make([]byte, len(reportTitle))
	_, err = io.ReadFull(file, start)
	return err == nil && string(start) == reportTitle
}

var (
	// Only these systems are named: any other name could be someone's own.
	distributions = []string{"almalinux", "alpine", "arch", "cachyos", "centos", "debian", "elementary", "endeavouros",
		"fedora", "gentoo", "kali", "linuxmint", "manjaro", "nixos", "opensuse-leap", "opensuse-tumbleweed", "pop",
		"raspbian", "rhel", "rocky", "ubuntu", "void", "zorin"}
	versionNumber = regexp.MustCompile(`^[0-9]{1,8}(\.[0-9]{1,4}){0,2}`)
)

// system is the distribution and its version, if it is a public one.
func (r *reader) system() string {
	values := map[string]string{}
	for _, line := range strings.Split(string(r.read("etc/os-release")), "\n") {
		key, value, _ := strings.Cut(line, "=")
		values[key] = strings.Trim(value, `"'`)
	}
	if !slices.Contains(distributions, values["ID"]) {
		return "another Linux"
	}
	return strings.TrimSpace(values["ID"] + " " + versionNumber.FindString(values["VERSION_ID"]))
}

func version() string {
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version // the tag, when built with `go install`
	}
	return "(unknown)"
}

func reportText(r *reader) string {
	var out strings.Builder
	line := func(format string, values ...any) { fmt.Fprintf(&out, format+"\n", values...) }
	row := func(name, format string, values ...any) { line("%-16s"+format, append([]any{name}, values...)...) }

	totalKB, _ := r.memory()
	swap := r.swap()
	out.WriteString(reportTitle)
	line("Made on this computer on %s. agent-peace sent nothing.", day(""))
	line("")
	row("agent-peace", "%s", version())
	row("system", "%s", r.system())
	// The rest of the kernel's name is chosen by whoever built it.
	row("kernel", "%s", versionNumber.FindString(r.text("proc/sys/kernel/osrelease")))
	row("memory", "%s", gigabytes(int(totalKB/1024)))
	row("cores", "%d", r.cores())
	row("zram", "%s", gigabytes(int(swap.zramSizeKB/1024)))
	row("swap on disk", "%s", gigabytes(int(swap.diskKB/1024)))
	if s := r.serviceCost(r.processes(), r.now()); s != nil {
		row("service", "%.1f MB of memory, %.3f %% of a core", s.MemoryMB, s.CPUPercent)
	} else {
		row("service", "not running")
	}
	line("")

	c, newerCounts, countsErr := readNumbers[counts](countsPath())
	f, newerFailures, failuresErr := readNumbers[failures](failuresPath())
	if newerCounts || newerFailures {
		line("Part of the count was written by a newer version of agent-peace and is not shown.")
	}
	if countsErr != nil || failuresErr != nil {
		line("Part of the count could not be read.")
	}
	if c.Version == 0 && f.Version == 0 {
		if newerCounts || newerFailures || countsErr != nil || failuresErr != nil {
			return out.String()
		}
		line("Nothing has been counted yet: only the calls of agents where agent-peace is on are counted.")
		return out.String()
	}
	since := ""
	for _, v := range []struct {
		version int
		since   string
	}{{c.Version, c.Since}, {f.Version, f.Since}} {
		if v.version != 0 && (since == "" || day(v.since) < since) {
			since = day(v.since)
		}
	}
	line("Calls of agents where agent-peace was on, counting since %s", since)
	for _, calls := range []struct {
		name string
		tally
	}{{"heavy commands", c.Heavy}, {"subagents", c.Subagents}} {
		refused, why := fold(calls.Refused), []string{}
		total := 0
		for _, reason := range refusals {
			if n := refused[reason.code]; n > 0 {
				total += n
				why = append(why, fmt.Sprintf("%s %d", reason.text, n))
			}
		}
		row(calls.name, "at once %d · after waiting %d · refused %d", calls.AtOnce, calls.Waited, total)
		if total > 0 {
			line("  refused: %s", strings.Join(why, " · "))
		}
	}
	row("waits", "up to 5 s: %d · up to 10 s: %d · up to 30 s: %d · longer: %d · longest %.1f s",
		c.Waits[0], c.Waits[1], c.Waits[2], c.Waits[3], float64(c.LongestMs)/1000)
	a := c.Answers
	row("answers", "%d timed: up to 50 ms: %d · up to 200 ms: %d · up to 1 s: %d · up to 3 s: %d · longer: %d · slowest %.2f s",
		a[0]+a[1]+a[2]+a[3]+a[4], a[0], a[1], a[2], a[3], a[4], float64(c.SlowestMs)/1000)
	row("failures", "not found: %d · errors: %d · too slow: %d", f.Missing, f.Error+c.Errors, f.Slow)
	return out.String()
}
