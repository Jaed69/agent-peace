package main

// What `measure` and `compare` found: summed up, shown, and kept so that a later
// run and `choose` can look back: a name, numbers and hashes. Never the command
// or a path.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const maxMeasures = 200

// measured is what one command took: the median of its runs, except the memory,
// which is the highest.
type measured struct {
	Name       string  `json:"name"`    // program and subcommand, or the name the user gave
	Project    string  `json:"project"` // projectHash of the folder it ran in
	Command    string  `json:"command"` // hash of the whole command; empty when the user gave the name
	Date       string  `json:"date"`    // YYYY-MM-DD
	Runs       int     `json:"runs"`
	Seconds    float64 `json:"seconds"`
	CPUSeconds float64 `json:"cpu_seconds"`
	MemoryMB   float64 `json:"memory_mb"`
	// MemoryBelow: it took less than MemoryMB, too little or too short to see.
	MemoryBelow bool    `json:"memory_below,omitempty"`
	WrittenMB   float64 `json:"written_mb"`
	Rest        *atRest `json:"rest,omitempty"`  // only of a program that stays on
	Group       string  `json:"group,omitempty"` // the same in every line of one `compare`
}

// atRest is what a program takes once it has started.
type atRest struct {
	Cores    float64 `json:"cores"`
	MemoryMB float64 `json:"memory_mb"`
}

func measuresPath() string { return statePath("measures.json") }

// readMeasures returns what was kept, the oldest first. A missing or damaged
// file holds nothing.
func readMeasures() []measured {
	info, err := os.Lstat(measuresPath())
	if err != nil || !info.Mode().IsRegular() || info.Size() > 1<<20 {
		return nil
	}
	data, err := os.ReadFile(measuresPath())
	var list []measured
	if err != nil || json.Unmarshal(data, &list) != nil {
		return nil
	}
	return list
}

// saveMeasures adds to what was kept.
func saveMeasures(added []measured) error {
	folder := filepath.Dir(measuresPath())
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	dir, err := os.Open(folder)
	if err != nil {
		return err
	}
	defer dir.Close() // releases the lock
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	if info, err := os.Lstat(measuresPath()); err == nil && !info.Mode().IsRegular() {
		return errors.New(measuresPath() + " is not a file")
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	list := append(readMeasures(), added...)
	data, err := json.Marshal(list[max(0, len(list)-maxMeasures):])
	if err != nil {
		return err
	}
	return writeAtomic(measuresPath(), data, 0o600)
}

// --- several runs ---

// runsResult is the runs of one command as one result.
type runsResult struct {
	measured
	MinSeconds float64 `json:"min_seconds"`
	MaxSeconds float64 `json:"max_seconds"`
}

func round(value float64, decimals int) float64 {
	scale := math.Pow(10, float64(decimals))
	return math.Round(value*scale) / scale
}

func median(runs []oneRun, of func(oneRun) float64) float64 {
	values := make([]float64, len(runs))
	for i, r := range runs {
		values[i] = of(r)
	}
	slices.Sort(values)
	return (values[(len(values)-1)/2] + values[len(values)/2]) / 2
}

// summarise takes the median of each number, except the memory: the highest.
func summarise(runs []oneRun) *runsResult {
	seconds := func(r oneRun) float64 { return r.Seconds }
	s := &runsResult{measured: measured{
		Project: currentProject(), Date: time.Now().Format(time.DateOnly), Runs: len(runs),
		Seconds:    round(median(runs, seconds), 4),
		CPUSeconds: round(median(runs, func(r oneRun) float64 { return r.CPUSeconds }), 4),
		WrittenMB:  round(median(runs, func(r oneRun) float64 { return r.WrittenMB }), 1),
	}}
	s.MemoryBelow = !slices.ContainsFunc(runs, func(r oneRun) bool { return !r.MemoryBelow })
	var rest []oneRun
	low, high := math.MaxFloat64, 0.0
	for _, r := range runs {
		low, high = min(low, r.Seconds), max(high, r.Seconds)
		if r.MemoryBelow == s.MemoryBelow { // a real peak says more than a bound
			s.MemoryMB = max(s.MemoryMB, round(r.MemoryMB, 1))
		}
		if r.Rest != nil {
			rest = append(rest, r)
		}
	}
	s.MinSeconds, s.MaxSeconds = round(low, 4), round(high, 4)
	if len(rest) > 0 {
		s.Rest = &atRest{Cores: round(median(rest, func(r oneRun) float64 { return r.Rest.Cores }), 2)}
		for _, r := range rest {
			s.Rest.MemoryMB = max(s.Rest.MemoryMB, r.Rest.MemoryMB)
		}
	}
	return s
}

// hashOf tells two commands apart without keeping them.
func hashOf(parts ...string) string { return projectHash(strings.Join(parts, "\x00")) }

// --- words ---

func duration(seconds float64) string {
	switch {
	case seconds > 0 && seconds < 0.00995:
		return fmt.Sprintf("%.1f ms", seconds*1000)
	case seconds < 0.9995:
		return fmt.Sprintf("%.0f ms", seconds*1000)
	case seconds < 60:
		return fmt.Sprintf("%.2f s", seconds)
	}
	return (time.Duration(seconds) * time.Second).String()
}

func size(mb float64) string {
	switch {
	case mb == 0:
		return "0 MB"
	case mb < 10:
		return fmt.Sprintf("%.1f MB", mb)
	case mb < 1023.5:
		return fmt.Sprintf("%.0f MB", mb)
	}
	return fmt.Sprintf("%.2f GB", mb/1024)
}

func (m measured) memoryText() string {
	if m.MemoryBelow {
		return "under " + size(m.MemoryMB)
	}
	return size(m.MemoryMB)
}

func (a atRest) text() string { return fmt.Sprintf("%.2f cores, %s", a.Cores, size(a.MemoryMB)) }

// against says how a number differs from the earlier one.
func against(now, before float64, was string) string {
	difference := math.Abs(now - before)
	word := "more"
	if now < before {
		word = "less"
	}
	switch {
	case difference == 0 || difference < 0.1*before:
		return "about the same (was " + was + ")"
	case before == 0:
		return word + " (was " + was + ")"
	}
	return fmt.Sprintf("%.0f %% %s (was %s)", difference/before*100, word, was)
}

const busyNote = "The machine was busy: the numbers may be high."

const containerNote = "Containers were sampled; what the engine itself does (e.g. `docker build`) is not counted."

const leftNote = "A container it started is still running."

func printMeasure(out io.Writer, now *runsResult, before *measured) {
	header := fmt.Sprintf("%s: %d run", now.Name, now.Runs)
	if now.Runs > 1 {
		header += "s"
	}
	if before != nil {
		header += ", compared with " + before.Date
	}
	fmt.Fprintln(out, header)
	line := func(label, value string, difference func() string) {
		if before != nil && difference != nil {
			value = fmt.Sprintf("%-28s %s", value, difference())
		}
		fmt.Fprintf(out, "  %-8s %s\n", label, value)
	}
	seconds := duration(now.Seconds)
	if now.Runs > 1 {
		seconds += " (" + duration(now.MinSeconds) + " to " + duration(now.MaxSeconds) + ")"
	}
	line("time", seconds, func() string { return against(now.Seconds, before.Seconds, duration(before.Seconds)) })
	line("cpu", duration(now.CPUSeconds), func() string {
		return against(now.CPUSeconds, before.CPUSeconds, duration(before.CPUSeconds))
	})
	line("memory", now.memoryText(), func() string {
		if now.MemoryBelow || before.MemoryBelow {
			return "(was " + before.memoryText() + ")"
		}
		return against(now.MemoryMB, before.MemoryMB, before.memoryText())
	})
	line("written", size(now.WrittenMB), func() string { return against(now.WrittenMB, before.WrittenMB, size(before.WrittenMB)) })
	if now.Rest != nil {
		var difference func() string
		if before != nil && before.Rest != nil {
			difference = func() string { return "(was " + before.Rest.text() + ")" }
		}
		line("at rest", now.Rest.text(), difference)
	}
}

// shown is a typed command as it fits in the table.
func shown(text string) string {
	runes := []rune(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, text))
	if len(runes) > 40 {
		return string(runes[:39]) + "…"
	}
	return string(runes)
}

func printCompareJSON(out io.Writer, list []contender, same, wasBusy bool) {
	type compared struct {
		Command     int    `json:"command"` // its place; the text is not repeated
		Name        string `json:"name"`
		Failed      bool   `json:"failed,omitempty"`
		ExitCode    int    `json:"exit_code"`
		*runsResult        // nothing if it failed
	}
	results := make([]compared, len(list))
	for i, c := range list {
		results[i] = compared{Command: i + 1, Name: c.result.Name, Failed: c.code != 0, ExitCode: c.code}
		if c.code == 0 {
			results[i].runsResult = c.result
		}
	}
	printJSON(out, struct {
		Results    []compared `json:"results"`
		SameOutput bool       `json:"same_output"`
		Busy       bool       `json:"busy"`
	}{results, same, wasBusy})
}

func printTable(out io.Writer, list []contender, stayOn bool) {
	row := "%-3s%-40s %9s %9s %14s %9s"
	fmt.Fprintf(out, row, "", "command", "time", "cpu", "memory", "written")
	if stayOn {
		fmt.Fprint(out, "  at rest")
	}
	fmt.Fprintln(out)
	var passed []int
	for i, c := range list {
		number := strconv.Itoa(i + 1)
		if c.code != 0 {
			fmt.Fprintf(out, "%-3s%-40s failed (exit %d)\n", number, shown(c.text), c.code)
			continue
		}
		passed = append(passed, i)
		r := c.result
		fmt.Fprintf(out, row, number, shown(c.text), duration(r.Seconds), duration(r.CPUSeconds), r.memoryText(), size(r.WrittenMB))
		if r.Rest != nil {
			fmt.Fprint(out, "  "+r.Rest.text())
		}
		fmt.Fprintln(out)
	}
	if len(passed) < 2 {
		return
	}
	// Programs we stopped all ran for as long: there is no fastest.
	if !stayOn {
		verdict(out, list, passed, "Fastest", "Time", func(r *runsResult) float64 { return r.Seconds },
			func(best, other *runsResult) bool {
				return other.Seconds < best.Seconds*1.1 || other.MinSeconds <= best.MaxSeconds
			})
	}
	verdict(out, list, passed, "Least memory", "Memory", func(r *runsResult) float64 { return r.MemoryMB },
		func(best, other *runsResult) bool {
			return other.MemoryMB < best.MemoryMB*1.1 || other.MemoryBelow // under a bound may be under anything
		})
}

// verdict names the best command, or those that cannot be told apart from it.
func verdict(out io.Writer, list []contender, passed []int, title, subject string,
	value func(*runsResult) float64, tied func(best, other *runsResult) bool) {
	best := slices.MinFunc(passed, func(a, b int) int {
		return int(math.Copysign(1, value(list[a].result)-value(list[b].result)))
	})
	var tie []string
	for _, i := range passed {
		if i == best || tied(list[best].result, list[i].result) {
			tie = append(tie, strconv.Itoa(i+1))
		}
	}
	if len(tie) == 1 {
		fmt.Fprintf(out, "%s: %d, %s\n", title, best+1, shown(list[best].text))
		return
	}
	last := len(tie) - 1
	fmt.Fprintf(out, "%s: a tie between %s and %s\n", subject, strings.Join(tie[:last], ", "), tie[last])
}
