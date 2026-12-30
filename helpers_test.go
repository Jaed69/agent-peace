package main

// Fake machines and a sandboxed environment. Nothing here touches the real HOME.
// The test binary doubles as the CLI (AGENT_PEACE_AS_CLI=1), so tests go through the
// public interface without building anything else.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	gb       = 1024 * 1024 // in kB
	mb       = 1024        // in kB
	laptopKB = 15624624    // MemTotal of a 16 GB laptop
)

func TestMain(m *testing.M) {
	if os.Getenv("AGENT_PEACE_AS_CLI") == "1" {
		os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
	}
	os.Exit(m.Run())
}

type sandbox struct {
	t                         *testing.T
	tmp, home, bin, run, root string
	env                       map[string]string
	counters                  []func(seconds float64) // of the jobs made busy
	elapsed                   time.Duration           // on their clock
}

func newSandbox(t *testing.T) *sandbox {
	t.Helper()
	tmp := t.TempDir()
	s := &sandbox{t: t, tmp: tmp,
		home: filepath.Join(tmp, "home"), bin: filepath.Join(tmp, "bin"),
		run: filepath.Join(tmp, "run"), root: filepath.Join(tmp, "root")}
	for _, dir := range []string{s.home, s.bin, s.run, s.root} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s.env = map[string]string{
		"HOME": s.home, "PATH": s.bin + ":/usr/bin:/bin", "XDG_RUNTIME_DIR": s.run,
		"TMPDIR": tmp, "AGENT_PEACE_ROOT": s.root, "AGENT_PEACE_AS_CLI": "1", "LANG": "C.UTF-8",
	}
	return s
}

func (s *sandbox) environ() []string {
	list := []string{}
	for key, value := range s.env {
		list = append(list, key+"="+value)
	}
	return list
}

func (s *sandbox) writeFile(path, content string, mode os.FileMode) {
	s.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		s.t.Fatal(err)
	}
	// Atomic, because a running `agent-peace service` may be reading it.
	scratch := path + ".new"
	if err := os.WriteFile(scratch, []byte(content), mode); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Chmod(scratch, mode); err != nil {
		s.t.Fatal(err)
	}
	if err := os.Rename(scratch, path); err != nil {
		s.t.Fatal(err)
	}
}

func (s *sandbox) read(path string) string {
	s.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		s.t.Fatal(err)
	}
	return string(data)
}

func (s *sandbox) config(json string) {
	s.writeFile(filepath.Join(s.home, ".config/agent-peace/config.json"), json, 0o644)
}

// script puts a shell script on the sandbox PATH.
func (s *sandbox) script(name, body string) string {
	path := filepath.Join(s.bin, name)
	s.writeFile(path, "#!/bin/sh\n"+body, 0o755)
	return path
}

type result struct {
	code        int
	out, errOut string
}

func (s *sandbox) command(stdin string, args ...string) *exec.Cmd {
	self, err := os.Executable()
	if err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command(self, args...)
	cmd.Env = s.environ()
	cmd.Stdin = strings.NewReader(stdin)
	return cmd
}

func (s *sandbox) exec(cmd *exec.Cmd) result {
	s.t.Helper()
	if self, _ := os.Executable(); s.counters != nil && cmd.Path == self {
		return s.here(cmd)
	}
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return result{cmd.ProcessState.ExitCode(), out.String(), errOut.String()}
}

func (s *sandbox) cliIn(stdin string, args ...string) result {
	s.t.Helper()
	return s.exec(s.command(stdin, args...))
}

func (s *sandbox) cli(args ...string) result {
	s.t.Helper()
	return s.cliIn("", args...)
}

type reply struct {
	Allowed  bool   `json:"allowed"`
	Heavy    bool   `json:"heavy"`
	Running  int    `json:"running"`
	Limit    int    `json:"limit"`
	Reason   string `json:"reason"`
	Approval string `json:"approval"`
	Sibling  bool   `json:"sibling"`
}

func (s *sandbox) parse(r result, into any) {
	s.t.Helper()
	if err := json.Unmarshal([]byte(r.out), into); err != nil {
		s.t.Fatalf("not JSON: %q (stderr %q, exit %d)", r.out, r.errOut, r.code)
	}
}

func (s *sandbox) agent(args ...string) reply {
	s.t.Helper()
	var a reply
	s.parse(s.cli(append([]string{"subagent", "--json"}, args...)...), &a)
	return a
}

func (s *sandbox) heavy(command string) reply {
	s.t.Helper()
	var a reply
	s.parse(s.cliIn(command, "heavy", "--json"), &a)
	return a
}

type summary struct {
	ReserveMB   int                    `json:"reserve_mb"`
	AvailableMB int                    `json:"available_mb"`
	ZramGainMB  int                    `json:"zram_gain_mb"`
	EffectiveMB int                    `json:"effective_mb"`
	Temperature *int                   `json:"temperature_c"`
	Battery     *struct{ Percent int } `json:"battery"`
	Agents      struct {
		Running int `json:"running"`
		Limit   int `json:"limit"`
		CostMB  int `json:"cost_mb"`
	} `json:"agents"`
	Heavy struct {
		Running int `json:"running"`
		Slots   int `json:"slots"`
	} `json:"heavy"`
}

func (s *sandbox) status() summary {
	s.t.Helper()
	var st summary
	s.parse(s.cli("status", "--json"), &st)
	return st
}

// forget drops granted approvals between independent questions.
func (s *sandbox) forget() {
	if err := os.RemoveAll(filepath.Join(s.run, "agent-peace")); err != nil {
		s.t.Fatal(err)
	}
}

// machine is a fake /proc and /sys tree.
type machine struct {
	s       *sandbox
	totalKB int
	swaps   []string
}

func (s *sandbox) machine(totalKB, cores, availableKB int) *machine {
	if err := os.RemoveAll(s.root); err != nil {
		s.t.Fatal(err)
	}
	m := &machine{s: s, totalKB: totalKB}
	m.memory(availableKB)
	m.write("sys/devices/system/cpu/online", fmt.Sprintf("0-%d\n", cores-1))
	m.uptime(1000)
	m.writeSwaps()
	return m
}

// idle is a machine with 60 % of its memory available.
func (s *sandbox) idle(totalKB, cores int) *machine { return s.machine(totalKB, cores, totalKB*6/10) }

func (m *machine) write(path, content string) {
	m.s.writeFile(filepath.Join(m.s.root, path), content, 0o644)
}

func (m *machine) memory(availableKB int) {
	m.write("proc/meminfo", fmt.Sprintf("MemTotal: %d kB\nMemFree: %d kB\nMemAvailable: %d kB\n",
		m.totalKB, availableKB/2, availableKB))
}

func (m *machine) uptime(seconds int) { m.write("proc/uptime", fmt.Sprintf("%d.00 0.00\n", seconds)) }

func (m *machine) writeSwaps() {
	m.write("proc/swaps", "Filename\tType\tSize\tUsed\tPriority\n"+strings.Join(m.swaps, ""))
}

func (m *machine) zram(disksizeKB, usedKB, orig, compr, memUsed int) {
	m.write("sys/block/zram0/disksize", fmt.Sprintf("%d\n", disksizeKB*1024))
	m.write("sys/block/zram0/mm_stat", fmt.Sprintf("%d %d %d 0 %d 0 0 0 0\n", orig, compr, memUsed, memUsed))
	m.swaps = append(m.swaps, fmt.Sprintf("/dev/zram0\tpartition\t%d\t%d\t100\n", disksizeKB, usedKB))
	m.writeSwaps()
}

func (m *machine) diskSwap(sizeKB, usedKB int) {
	m.swaps = append(m.swaps, fmt.Sprintf("/swap/swapfile\tfile\t%d\t%d\t10\n", sizeKB, usedKB))
	m.writeSwaps()
}

func (m *machine) pressure(kind string, avg10 float64) {
	m.write("proc/pressure/"+kind, fmt.Sprintf(
		"some avg10=%.2f avg60=0.00 avg300=0.00 total=1\nfull avg10=0.00 avg60=0.00 avg300=0.00 total=0\n", avg10))
}

func (m *machine) sensor(index int, name string, millidegrees int) {
	m.write(fmt.Sprintf("sys/class/hwmon/hwmon%d/name", index), name+"\n")
	m.write(fmt.Sprintf("sys/class/hwmon/hwmon%d/temp1_input", index), fmt.Sprintf("%d\n", millidegrees))
}

func (m *machine) battery(percent int, state string) {
	m.write("sys/class/power_supply/BAT0/type", "Battery\n")
	m.write("sys/class/power_supply/BAT0/capacity", fmt.Sprintf("%d\n", percent))
	m.write("sys/class/power_supply/BAT0/status", state+"\n")
}

type proc struct {
	pid, ppid    int
	comm         string
	argv         []string
	pssKB, rssKB int
	start        int // seconds since boot
	cpuTicks     int
}

func (m *machine) process(p proc) {
	if p.ppid == 0 {
		p.ppid = 1
	}
	if p.argv == nil {
		p.argv = []string{p.comm}
	}
	if p.comm == "" {
		p.comm = filepath.Base(p.argv[0])
		if len(p.comm) > 15 {
			p.comm = p.comm[:15]
		}
	}
	if p.start == 0 {
		p.start = 1
	}
	base := fmt.Sprintf("proc/%d/", p.pid)
	// state ppid, 9 fields, utime stime, 6 fields, starttime (see proc(5))
	rest := fmt.Sprintf("S %d%s %d 0%s %d 0 0 0 0 0", p.ppid, strings.Repeat(" 0", 9), p.cpuTicks,
		strings.Repeat(" 0", 6), p.start*100)
	m.write(base+"stat", fmt.Sprintf("%d (%s) %s\n", p.pid, p.comm, rest))
	m.write(base+"cmdline", strings.Join(p.argv, "\x00")+"\x00")
	if p.pssKB > 0 {
		m.write(base+"smaps_rollup", fmt.Sprintf("00-ff ---p 0 00:00 0 [rollup]\nRss: %d kB\nPss: %d kB\n", p.pssKB*2, p.pssKB))
	}
	if p.rssKB > 0 {
		m.write(base+"status", fmt.Sprintf("Name:\t%s\nVmRSS:\t%d kB\n", p.comm, p.rssKB))
	}
}

// subagents adds one chat (`pi`) with count subagents, pids from 200.
func (m *machine) subagents(count, pssKB int) {
	m.process(proc{pid: 100, comm: "pi"})
	for pid := 200; pid < 200+count; pid++ {
		m.process(proc{pid: pid, comm: "pi", ppid: 100, pssKB: pssKB})
	}
}

// --- `measure` and `compare` ---

type measurement struct {
	measured
	Min    float64   `json:"min_seconds"`
	Max    float64   `json:"max_seconds"`
	Busy   bool      `json:"busy"`
	Before *measured `json:"before"`
}

type comparison struct {
	Results []struct {
		Command  int     `json:"command"`
		Name     string  `json:"name"`
		Failed   bool    `json:"failed"`
		ExitCode int     `json:"exit_code"`
		Seconds  float64 `json:"seconds"`
	} `json:"results"`
	SameOutput bool `json:"same_output"`
}

// in runs the program from a folder.
func (s *sandbox) in(dir string, args ...string) result {
	s.t.Helper()
	cmd := s.command("", args...)
	cmd.Dir = dir
	return s.exec(cmd)
}

func (s *sandbox) measure(args ...string) measurement {
	s.t.Helper()
	var m measurement
	r := s.cli(append([]string{"measure", "--json"}, args...)...)
	if r.code != 0 {
		s.t.Fatalf("measure %q: %+v", args, r)
	}
	s.parse(r, &m)
	return m
}

func (s *sandbox) saved() string {
	return s.read(filepath.Join(s.home, ".local/state/agent-peace/measures.json"))
}

func contains(t *testing.T, text string, wanted ...string) {
	t.Helper()
	for _, w := range wanted {
		if !strings.Contains(text, w) {
			t.Errorf("no %q in:\n%s", w, text)
		}
	}
}

func gone(pid string) bool {
	data, err := os.ReadFile("/proc/" + strings.TrimSpace(pid) + "/stat")
	return err != nil || strings.Contains(string(data), ") Z ")
}

func readMeasuresOf(s *sandbox) (list []measured) {
	s.t.Helper()
	s.parse(result{out: s.saved()}, &list)
	return list
}
