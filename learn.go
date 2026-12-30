package main

// What heavy commands really take. An approved one goes on a watch list in the
// ledger; while that list is not empty the service measures those jobs, and when
// one ends it writes one line of history: its short name, a hash of the project
// folder and what it took. Never the command, its arguments or a path.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	maxHistory       = 500
	maxWatched       = 16
	lastRuns         = 5 // the runs an estimate looks at
	minEstimateMB    = 512
	minEstimateCores = 1.0
	minSamples       = 3 // fewer may all have missed the peak
	// How long a line with steps to go waits for the next one once its shell
	// has ended: a background call is never released.
	stepSeconds = 60
	// Early samples may cost 1/sampleShare of a core (0.33 %), with room for the
	// few that a new job gets. With everything else it stays under 0.5 % while jobs run.
	sampleShare = 300
	sampleBurst = 20 * time.Second
)

// cpuTime is what this process has used.
func cpuTime() time.Duration {
	var use syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &use)
	return time.Duration(use.Utime.Nano() + use.Stime.Nano())
}

// watched is an approved heavy command whose job is being measured.
type watched struct {
	Approval  string    `json:"approval"`
	Project   string    `json:"project"`
	Label     string    `json:"label"`             // of its first heavy command: names the run
	Waiting   []string  `json:"waiting,omitempty"` // heavy commands of the line not seen yet
	Granted   float64   `json:"granted"`
	Ended     float64   `json:"ended,omitempty"` // when its call ended
	processID           // of the job seen now; zero until there is one
	Began     float64   `json:"began,omitempty"`
	Seen      float64   `json:"seen,omitempty"`
	MemoryMB  int       `json:"memory_mb,omitempty"` // highest measured
	Cores     float64   `json:"cores,omitempty"`     // highest measured
	Samples   int       `json:"samples,omitempty"`
	Shell     processID `json:"shell"` // the parent of the job: it runs while the line does
}

// pastRun is one line of history.
type pastRun struct {
	Label    string  `json:"label"`
	Project  string  `json:"project"`
	Seconds  int     `json:"seconds"`
	MemoryMB int     `json:"memory_mb"`
	Cores    float64 `json:"cores"`
	Samples  int     `json:"samples"`
}

// estimate is what a command is expected to take.
type estimate struct {
	memoryMB int
	cores    float64
	// thin: no run was sampled enough, so it may only raise the rule for a
	// command nobody knows.
	thin bool
}

// labelled is a running heavy job and its short name.
type labelled struct {
	job   processID
	label string
}

func projectHash(dir string) string {
	sum := sha256.Sum256([]byte(dir))
	return hex.EncodeToString(sum[:6])
}

// currentProject identifies the folder the question comes from.
func currentProject() string {
	dir, err := os.Getwd()
	if err != nil {
		return ""
	}
	return projectHash(dir)
}

// heavyLabels are the short names of the heavy commands of a typed line: the
// names that their processes will have.
func heavyLabels(text string, extra []*regexp.Regexp, depth int) (labels []string) {
	for _, words := range splitCommands(text) {
		labels = append(labels, commandLabels(words, extra, depth)...)
	}
	return labels
}

func commandLabels(words []string, extra []*regexp.Regexp, depth int) (labels []string) {
	if classify(words, extra, true, depth) == notHeavy {
		return nil
	}
	program := normalise(words)
	if script, ok := shellScript(program); ok {
		return heavyLabels(script, extra, depth+1)
	}
	if program[0] == "agent-peace" {
		for _, inner := range evaluated(program) {
			labels = append(labels, commandLabels(inner, extra, depth+1)...)
		}
		return labels
	}
	return []string{jobName(words)}
}

func (r *reader) labelledJobs(jobs []*process) []labelled {
	running := make([]labelled, len(jobs))
	for i, p := range jobs {
		running[i] = labelled{processID{p.pid, p.start}, jobName(r.argvOf(p.pid))}
	}
	return running
}

// --- the watch list ---

func (l *ledger) watch(approval, project string, labels []string, now float64) {
	if len(labels) == 0 || project == "" {
		return
	}
	// Only the service sees a run, and it writes what it saw; what nobody has seen
	// is dropped here by age, also where no service runs.
	l.Watch = slices.DeleteFunc(l.Watch, func(w watched) bool { return w.Seen == 0 && now-w.Granted > jobSeconds })
	l.Watch = append(l.Watch, watched{Approval: approval, Project: project, Label: labels[0], Waiting: labels, Granted: now})
	l.Watch = l.Watch[max(0, len(l.Watch)-maxWatched):]
}

func (l *ledger) ended(approval string, now float64) {
	for i := range l.Watch {
		if l.Watch[i].Approval == approval {
			l.Watch[i].Ended = now
		}
	}
}

// claim gives each entry whose job is not running one that started after it was
// approved and runs a command of its line that has not been seen: entries with
// nothing yet go first, then those that may be at their next step.
func (l *ledger) claim(running []labelled) {
	taken := map[processID]bool{}
	for _, w := range l.Watch {
		taken[w.processID] = true
	}
	for _, seenBefore := range []bool{false, true} {
		for i := range l.Watch {
			w := &l.Watch[i]
			if w.Ended > 0 || (w.PID != 0) != seenBefore ||
				slices.ContainsFunc(running, func(j labelled) bool { return j.job == w.processID }) {
				continue
			}
			for _, j := range running {
				started := float64(j.job.Start) / ticksPerSecond
				step := slices.Index(w.Waiting, j.label)
				if taken[j.job] || started+0.01 < w.Granted || step < 0 {
					continue
				}
				w.processID, taken[j.job] = j.job, true
				w.Waiting = slices.Delete(slices.Clone(w.Waiting), step, step+1)
				if w.Began == 0 {
					w.Began = started
				}
				break
			}
		}
	}
}

// finished takes off the list what is over and returns the runs worth keeping.
func (l *ledger) finished(alive func(processID) bool, now float64) (runs []pastRun) {
	l.Watch = slices.DeleteFunc(l.Watch, func(w watched) bool {
		age := now - w.Granted
		switch {
		case age < -1: // left from another boot
			return true
		case w.PID == 0: // nothing seen yet
			return w.Ended > 0 || age > jobSeconds
		case alive(w.processID) && now-w.Began < jobSeconds:
			return false
		case w.Ended == 0 && len(w.Waiting) > 0 && age < jobSeconds &&
			(alive(w.Shell) || now-max(w.Seen, w.Began) < stepSeconds):
			return false // the line goes on: the next step may still come
		}
		if w.Seen > 0 {
			// A call in the background ends before its job does.
			seconds := int(math.Round(max(w.Seen, w.Ended) - w.Began))
			runs = append(runs, pastRun{w.Label, w.Project, seconds, w.MemoryMB, w.Cores, w.Samples})
		}
		return true
	})
	return runs
}

// learn measures the jobs on the watch list and writes down those that ended.
// With an empty list nothing else is read: at rest /proc is never walked.
func (c *ceiling) learn() {
	watch := readLedger().Watch
	if len(watch) == 0 {
		return
	}
	// A job is sampled soon after it starts, so that a short one is not missed,
	// and then less and less often: at about 2, 4, 8 and 16 s, up to the slow tick.
	floor := min(pressureGap, c.every)
	age := youngestWatched(watch, c.r.now())
	pause := min(max(age/2, floor), c.every)                    // between two samples
	if wait := pause - time.Since(c.sampled); wait > pause/10 { // a timer may be early
		c.nudgeIn(wait)
		return
	}
	// Quick commands one after another would ask for early samples without end.
	// The slow sample always passes: otherwise a steady flow of new jobs would
	// keep the older ones from ever being measured.
	if wait := time.Until(c.paid); wait > 0 && pause < c.every && time.Since(c.sampled) < c.every*9/10 {
		c.nudgeIn(wait)
		return
	}
	c.sampled = time.Now()
	if next := max(age, floor); next < c.every {
		c.nudgeIn(next)
	}
	defer func(before time.Duration) {
		debug.FreeOSMemory() // reading /proc grows the heap: hand it back
		if oldest := time.Now().Add(-sampleBurst); c.paid.Before(oldest) {
			c.paid = oldest
		}
		c.paid = c.paid.Add((cpuTime() - before) * sampleShare)
	}(cpuTime())
	use := c.r.measureJobs(c.cfg)
	running := make([]labelled, len(use))
	for i, u := range use {
		running[i] = labelled{u.job, u.label}
	}
	var runs []pastRun
	err := withLedger(func(l *ledger) {
		now := c.r.now()
		l.claim(running)
		for i := range l.Watch {
			w := &l.Watch[i]
			for _, u := range use {
				if u.job == w.processID {
					w.Seen, w.MemoryMB, w.Cores = now, max(w.MemoryMB, u.MemoryMB), max(w.Cores, u.Cores)
					w.Samples++
					w.Shell = c.r.parentOf(u.job)
				}
			}
		}
		// Read here: a question may have claimed a job since the measurement.
		runs = l.finished(func(id processID) bool {
			p := c.r.process(id.PID)
			return p != nil && p.start == id.Start
		}, now)
	})
	if err == nil && len(runs) > 0 {
		err = appendHistory(runs)
	}
	if err != nil {
		fmt.Fprintf(c.warn, "agent-peace: could not record what was learned: %v\n", err)
	}
}

// parentOf is the process that started id; zero if that cannot be told.
func (r *reader) parentOf(id processID) processID {
	if p := r.process(id.PID); p != nil {
		if parent := r.process(p.ppid); parent != nil {
			return processID{parent.pid, parent.start}
		}
	}
	return processID{}
}

// youngestWatched is how long ago the newest watched job started, or was approved.
func youngestWatched(watch []watched, now float64) time.Duration {
	age := math.MaxFloat64
	for _, w := range watch {
		age = min(age, now-max(w.Granted, float64(w.Start)/ticksPerSecond))
	}
	return time.Duration(max(age, 0) * float64(time.Second))
}

// nudgeIn wakes the service after wait, for the next sample.
func (c *ceiling) nudgeIn(wait time.Duration) {
	if c.wake == nil {
		return
	}
	if c.nudge == nil {
		c.nudge = time.AfterFunc(wait, c.wake)
	} else {
		c.nudge.Reset(wait)
	}
}

// --- history ---

func historyPath() string {
	return filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), "agent-peace/history.jsonl")
}

// loadHistory is empty if there is no history, or if it is damaged: it starts
// again. Any other problem is an error: the file may be whole.
func loadHistory() (runs []pastRun, err error) {
	data, err := os.ReadFile(historyPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, line := range bytes.Split(bytes.TrimSpace(data), []byte("\n")) {
		var r pastRun
		if json.Unmarshal(line, &r) != nil || r.Label == "" || r.Project == "" {
			return nil, nil
		}
		runs = append(runs, r)
	}
	return runs, nil
}

// readHistory is for who only uses it: what cannot be read is not known.
func readHistory() []pastRun {
	runs, _ := loadHistory()
	return runs
}

// appendHistory is only called by the service, once for each job that ends.
func appendHistory(runs []pastRun) error {
	old, err := loadHistory()
	if err != nil {
		return err
	}
	all := append(old, runs...)
	var lines bytes.Buffer
	encoder := json.NewEncoder(&lines)
	for _, r := range all[max(0, len(all)-maxHistory):] {
		if err := encoder.Encode(r); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(filepath.Dir(historyPath()), 0o700); err != nil {
		return err
	}
	return writeAtomic(historyPath(), lines.Bytes(), 0o600)
}

// estimateFor is the highest of the last runs of this command in this folder,
// plus 20 %. Runs sampled too little count if they are higher, but do not push
// the others out: only the last ones of those are looked at, in their own count.
func estimateFor(history []pastRun, project, label string) (estimate, bool) {
	var e estimate
	found, full, thin := 0, 0, 0
	for i := len(history) - 1; i >= 0 && full < lastRuns; i-- {
		if r := history[i]; r.Project == project && r.Label == label {
			if r.Samples >= minSamples {
				full++
			} else if thin++; thin > lastRuns {
				continue
			}
			found++
			e.memoryMB, e.cores = max(e.memoryMB, r.MemoryMB), max(e.cores, r.Cores)
		}
	}
	e.thin = full == 0
	e.memoryMB = max(e.memoryMB*6/5, minEstimateMB)
	e.cores = max(math.Round(e.cores*12)/10, minEstimateCores)
	return e, found > 0
}

// --- using it ---

// heavyLoadOf says what is holding heavy turns. A job that has just started
// counts as what the same command took before, if that is known.
func heavyLoadOf(l *ledger, history []pastRun, running []labelled, use []jobUse, now float64) heavyLoad {
	l.claim(running)
	load := heavyLoad{running: len(running), waiting: len(l.Heavy.Approvals), youngest: math.MaxFloat64}
	young := map[processID]estimate{}
	for _, j := range running {
		age := now - float64(j.job.Start)/ticksPerSecond
		if age >= settledSeconds {
			continue
		}
		i := slices.IndexFunc(l.Watch, func(w watched) bool { return w.processID == j.job })
		if i >= 0 {
			if e, ok := estimateFor(history, l.Watch[i].Project, l.Watch[i].Label); ok && !e.thin {
				young[j.job] = e
				continue
			}
		}
		load.youngest = min(load.youngest, age)
	}
	if use != nil {
		load.use = slices.Clone(use)
		for i, u := range load.use {
			if e, ok := young[u.job]; ok {
				load.coming += max(0, e.memoryMB-u.MemoryMB)
				load.use[i].MemoryMB, load.use[i].Cores = max(u.MemoryMB, e.memoryMB), max(u.Cores, e.cores)
				delete(young, u.job)
			}
		}
		for job, e := range young { // started after the measurement: all of it is still to come
			load.coming += e.memoryMB
			load.use = append(load.use, jobUse{MemoryMB: e.memoryMB, Cores: e.cores, job: job})
		}
	}
	return load
}

// --- `agent-peace learned` ---

type known struct {
	Label         string  `json:"label"`
	Project       string  `json:"project"`
	Runs          int     `json:"runs"`
	LastSeconds   int     `json:"last_seconds"`
	EstimateMB    int     `json:"estimate_mb"`
	EstimateCores float64 `json:"estimate_cores"`
	FewSamples    bool    `json:"few_samples,omitempty"` // the estimate is at least that of an unknown command
}

// learned lists what is known of project, or of every one.
func learned(project string, every bool) []known {
	history := readHistory()
	list := []known{}
	for _, r := range history {
		if !every && r.Project != project {
			continue
		}
		i := slices.IndexFunc(list, func(k known) bool { return k.Label == r.Label && k.Project == r.Project })
		if i < 0 {
			e, _ := estimateFor(history, r.Project, r.Label)
			if e.thin {
				e.memoryMB, e.cores = max(e.memoryMB, minJobMB), max(e.cores, minJobCores)
			}
			list = append(list, known{Label: r.Label, Project: r.Project, EstimateMB: e.memoryMB, EstimateCores: e.cores, FewSamples: e.thin})
			i = len(list) - 1
		}
		list[i].Runs++
		list[i].LastSeconds = r.Seconds
	}
	slices.SortFunc(list, func(a, b known) int { return strings.Compare(a.Label+" "+a.Project, b.Label+" "+b.Project) })
	return list
}

func printLearned(out io.Writer, list []known) {
	if len(list) == 0 {
		fmt.Fprintln(out, "agent-peace has learned nothing here yet: it learns from the heavy commands it approves "+
			"while it is on for everything (--all). Other folders: agent-peace learned --all")
		return
	}
	here := currentProject()
	fmt.Fprintln(out, "agent-peace: what it expects each heavy command to take (a project is a fingerprint of its folder)")
	for _, k := range list {
		project := k.Project
		if project == here {
			project += " (this folder)"
		}
		note := ""
		if k.FewSamples {
			note = "; few samples: at least as much as an unknown command"
		}
		fmt.Fprintf(out, "  %s · project %s: %s and %.1f cores (%d runs, the last %d s%s)\n",
			k.Label, project, gigabytes(k.EstimateMB), k.EstimateCores, k.Runs, k.LastSeconds, note)
	}
}
