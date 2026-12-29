package main

// What the machine can take right now.

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReserve(t *testing.T) {
	s := newSandbox(t)
	for _, c := range []struct{ totalKB, want int }{
		{16 * gb, 4096}, {32 * gb, 8192}, {64 * gb, 8192}, {8 * gb, 2048},
		{laptopKB, laptopKB / 4 / 1024}, {4 * gb, 1228}, // small: at most 30 %
	} {
		s.idle(c.totalKB, 8)
		if got := s.status().ReserveMB; got != c.want {
			t.Errorf("total %d kB: reserve %d, want %d", c.totalKB, got, c.want)
		}
	}
	s.config(`{"reserve_mb": 3000}`)
	s.idle(16*gb, 8)
	if got := s.status().ReserveMB; got != 3000 {
		t.Errorf("configured reserve ignored: %d", got)
	}
}

func TestZramGain(t *testing.T) {
	s := newSandbox(t)
	for _, c := range []struct {
		name                        string
		disksize, used, orig, compr int
		want                        int
	}{
		{"default ratio below 256 MB stored", 16 * gb, 0, 100 << 20, 10 << 20, 2457},
		{"measured ratio 3", 16 * gb, 0, 600 << 20, 200 << 20, 2730},
		{"ratio clamped to 4", 16 * gb, 0, 1000 << 20, 10 << 20, 3072},
		{"ratio clamped to 1.5", 16 * gb, 0, 600 << 20, 590 << 20, 1365},
		{"only free zram counts", 4 * gb, 3 * gb, 0, 0, 614},
	} {
		s.machine(16*gb, 16, 8*gb).zram(c.disksize, c.used, c.orig, c.compr, 0)
		st := s.status()
		if st.ZramGainMB != c.want || st.EffectiveMB != st.AvailableMB+st.ZramGainMB {
			t.Errorf("%s: gain %d effective %d, want gain %d", c.name, st.ZramGainMB, st.EffectiveMB, c.want)
		}
	}
}

func TestDiskSwapNeverCounts(t *testing.T) {
	s := newSandbox(t)
	m := s.machine(16*gb, 16, 8*gb)
	before := s.status()
	m.diskSwap(64*gb, 0)
	after := s.status()
	if after.ZramGainMB != 0 || after.EffectiveMB != 8192 || after.Agents.Limit != before.Agents.Limit {
		t.Errorf("disk swap counted: %+v -> %+v", before, after)
	}
}

func TestLimit(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16) // 9830 effective - 4096 reserve = 5734, 1200 each
	if got := s.status().Agents; got.Limit != 4 || got.CostMB != 1200 {
		t.Errorf("idle: %+v", got)
	}
	s.machine(16*gb, 16, 8*gb).subagents(3, 100*mb)
	if got := s.status().Agents; got.CostMB != 1000 || got.Running != 3 || got.Limit != 7 {
		t.Errorf("floor of 600 plus 400, running added: %+v", got)
	}
}

func TestCostIsTheMeanOfTheProcessTrees(t *testing.T) {
	s := newSandbox(t)
	m := s.machine(64*gb, 16, 30*gb)
	m.subagents(2, 800*mb)
	m.process(proc{pid: 300, comm: "node", ppid: 200, pssKB: 600 * mb})
	m.process(proc{pid: 301, comm: "node", ppid: 300, rssKB: 200 * mb}) // no Pss: Rss
	if got := s.status().Agents.CostMB; got != (800+600+200+800)/2+400 {
		t.Errorf("cost %d", got)
	}
	m = s.machine(64*gb, 16, 30*gb)
	m.subagents(1, 1000*mb)
	m.process(proc{pid: 300, comm: "pi", ppid: 200, pssKB: 1000 * mb})
	if got := s.status().Agents; got.Running != 2 || got.CostMB != 1400 {
		t.Errorf("nested subagent counted twice: %+v", got)
	}
}

func TestWhatIsASubagent(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(16*gb, 16)
	m.process(proc{pid: 50, comm: "node"})
	m.process(proc{pid: 100, comm: "pi", ppid: 50})
	m.process(proc{pid: 101, comm: "pi", ppid: 50})
	if got := s.status().Agents.Running; got != 0 {
		t.Errorf("chats counted as subagents: %d", got)
	}
	m.process(proc{pid: 102, comm: "bash", ppid: 100})
	m.process(proc{pid: 103, comm: "pi", ppid: 102, pssKB: mb})
	if got := s.status().Agents.Running; got != 0 {
		t.Errorf("a pi started by a command of a chat is not a subagent: %d", got)
	}
	m.process(proc{pid: 104, comm: "pi", ppid: 100, pssKB: mb})
	if got := s.status().Agents.Running; got != 1 {
		t.Errorf("a direct child is a subagent: %d", got)
	}
	s.config(`{"process_names": ["robot"]}`)
	m = s.idle(16*gb, 16)
	m.process(proc{pid: 100, comm: "robot"})
	m.process(proc{pid: 101, comm: "robot", ppid: 100, pssKB: mb})
	if got := s.status().Agents.Running; got != 1 {
		t.Errorf("process_names ignored: %d", got)
	}
}

func TestCapByCoresAndMaxAgents(t *testing.T) {
	s := newSandbox(t)
	limit := func(cores, availableKB int) int {
		s.machine(64*gb, cores, availableKB)
		return s.status().Agents.Limit
	}
	got := []int{limit(32, 60*gb), limit(6, 60*gb), limit(2, 60*gb), limit(32, 2*gb)}
	if want := []int{8, 3, 2, 1}; !slices.Equal(got, want) {
		t.Errorf("limits %v, want %v", got, want)
	}
	s.config(`{"max_agents": 12}`)
	if got := limit(32, 60*gb); got != 12 {
		t.Errorf("max_agents: %d", got)
	}
}

func TestLimitsRiseWithRAMAndFallWithLoad(t *testing.T) {
	s := newSandbox(t)
	s.config(`{"max_agents": 32}`)
	sizes := []struct{ totalKB, cores int }{{8 * gb, 8}, {laptopKB, 16}, {32 * gb, 16}, {64 * gb, 32}}
	for _, withZram := range []bool{false, true} {
		var idle, loaded []int
		for _, size := range sizes {
			for _, percent := range []int{60, 25} {
				m := s.machine(size.totalKB, size.cores, size.totalKB*percent/100)
				if withZram {
					m.zram(size.totalKB, 0, 0, 0, 0)
					m.diskSwap(16*gb, 0)
				}
				if percent == 60 {
					idle = append(idle, s.status().Agents.Limit)
				} else {
					loaded = append(loaded, s.status().Agents.Limit)
				}
			}
		}
		for i := range idle {
			if i > 0 && idle[i] <= idle[i-1] {
				t.Errorf("zram=%v: must rise with RAM: %v", withZram, idle)
			}
			if loaded[i] >= idle[i] {
				t.Errorf("zram=%v: must fall with load: %v -> %v", withZram, idle, loaded)
			}
		}
	}
}

func TestBrakes(t *testing.T) {
	s := newSandbox(t)
	calm := func() *machine {
		m := s.machine(16*gb, 16, 10*gb)
		m.subagents(1, 500*mb)
		return m
	}
	ask := func() reply {
		defer s.forget()
		return s.agent()
	}
	braked := func(word string) {
		t.Helper()
		if a := ask(); a.Allowed || !strings.Contains(a.Reason, word) {
			t.Errorf("want brake %q, got %+v", word, a)
		}
	}

	m := calm()
	m.pressure("memory", 10)
	m.pressure("io", 40)
	m.pressure("cpu", 60)
	m.sensor(0, "k10temp", 89000)
	m.battery(15, "Discharging")
	if a := ask(); !a.Allowed {
		t.Errorf("at the thresholds nothing brakes: %+v", a)
	}
	for _, c := range []struct {
		kind  string
		value float64
		word  string
	}{{"memory", 10.5, "memory pressure"}, {"io", 41, "disk"}, {"cpu", 61, "CPU"}} {
		calm().pressure(c.kind, c.value)
		braked(c.word)
	}
	for _, name := range []string{"k10temp", "coretemp", "zenpower", "cpu_thermal"} {
		calm().sensor(3, name, 90000)
		braked("is hot")
	}
	m = calm()
	m.battery(14, "Discharging")
	braked("low battery")
	m.battery(14, "Charging")
	if a := ask(); !a.Allowed {
		t.Errorf("charging must not brake: %+v", a)
	}

	m = s.machine(16*gb, 16, 2*gb)
	m.pressure("memory", 90)
	m.sensor(0, "coretemp", 99000)
	if a := ask(); !a.Allowed {
		t.Errorf("with zero running one is always allowed: %+v", a)
	}
	s.machine(16*gb, 16, 16*gb*7/100)
	braked("8 %")
}

func TestOtherSensorsAreNeverRead(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(16*gb, 16)
	m.write("sys/class/hwmon/hwmon9/name", "mt7921_phy0\n")
	// Opening a FIFO nobody writes to would hang, like a stuck wifi driver.
	if err := syscall.Mkfifo(filepath.Join(s.root, "sys/class/hwmon/hwmon9/temp1_input"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := s.command("", "status", "--json")
	timer := time.AfterFunc(5*time.Second, func() { _ = cmd.Process.Kill() })
	defer timer.Stop()
	if r := s.exec(cmd); r.code != 0 || r.out == "" {
		t.Errorf("hung or failed: %+v", r)
	}
}

func TestMissingFilesDegrade(t *testing.T) {
	s := newSandbox(t)
	for _, command := range []string{"status", "subagent", "heavy"} {
		if r := s.cliIn("cargo build", command); r.code != 0 || strings.Contains(r.errOut, "panic") {
			t.Errorf("empty tree, %s: %+v", command, r)
		}
	}
	s.forget()
	s.writeFile(filepath.Join(s.root, "proc/meminfo"), "MemTotal: 16777216 kB\nMemAvailable: 8388608 kB\n", 0o644)
	st := s.status()
	if st.Temperature != nil || st.Battery != nil || st.ZramGainMB != 0 {
		t.Errorf("%+v", st)
	}
	if a := s.agent(); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

func TestInvalidConfigWarnsAndUsesDefaults(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	s.config(`{"max_agents": 0, "reserve_mb": "4", "heavy_slots": true, "extra_heavy_patterns": ["("],
		"agent_unit": "--x", "process_names": [], "nope": 1}`)
	r := s.cli("status", "--json")
	var st summary
	s.parse(r, &st)
	if r.code != 0 || st.ReserveMB != 4096 || st.Agents.Limit != 4 || st.Heavy.Slots != 4 {
		t.Errorf("%+v %+v", r, st)
	}
	for _, key := range []string{"max_agents", "reserve_mb", "heavy_slots", "extra_heavy_patterns",
		"agent_unit", "process_names", "nope"} {
		if !strings.Contains(r.errOut, key) {
			t.Errorf("no warning for %s: %q", key, r.errOut)
		}
	}
	s.config("{nope")
	if r := s.cli("status"); r.code != 0 || !strings.Contains(r.errOut, "config.json") {
		t.Errorf("broken JSON: %+v", r)
	}
}

func TestXDGConfigHome(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	cfg := filepath.Join(s.tmp, "cfg")
	s.writeFile(filepath.Join(cfg, "agent-peace/config.json"), `{"reserve_mb": 3000}`, 0o644)
	s.env["XDG_CONFIG_HOME"] = cfg
	if got := s.status().ReserveMB; got != 3000 {
		t.Errorf("reserve %d", got)
	}
}

func TestCommands(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16).zram(16*gb, 0, 0, 0, 0)
	plain, named := s.cli(), s.cli("status")
	if plain.code != 0 || plain.out != named.out {
		t.Errorf("no argument must be status: %+v %+v", plain, named)
	}
	for _, word := range []string{"Reserved", "zram", "Subagents", "Heavy commands", "Why"} {
		if !strings.Contains(plain.out, word) {
			t.Errorf("status lacks %q:\n%s", word, plain.out)
		}
	}
	for _, flag := range []string{"help", "--help"} {
		r := s.cli(flag)
		for _, command := range []string{"status", "subagent", "heavy", "service", "install", "uninstall"} {
			if r.code != 0 || !strings.Contains(r.out, command) {
				t.Errorf("%s lacks %s: %+v", flag, command, r)
			}
		}
	}
	for _, args := range [][]string{{"nada"}, {"install", "--nada"}, {"subagent", "--keep"}} {
		if r := s.cli(args...); r.code != 2 || !strings.Contains(r.errOut, "agent-peace help") || r.out != "" {
			t.Errorf("%v: %+v", args, r)
		}
	}
	if _, err := os.Stat(filepath.Join(s.home, ".local")); err == nil {
		t.Error("rejected input changed the home")
	}
}

func TestStatusGrantsNothing(t *testing.T) {
	s := newSandbox(t)
	s.machine(16*gb, 16, 5*gb)
	s.cli()
	if a := s.agent(); !a.Allowed {
		t.Errorf("%+v", a)
	}
}

// Every question must be fast. The fake tree is as large as a busy laptop: 600 processes, 8 subagents.
func TestAnswersAreFast(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(64*gb, 16)
	m.subagents(8, 300*mb)
	for pid := 1000; pid < 1600; pid++ {
		m.process(proc{pid: pid, comm: "node", argv: []string{"node", "server.js"}})
	}
	for _, args := range [][]string{{"subagent"}, {"heavy"}} {
		var times []time.Duration
		for range 7 {
			start := time.Now()
			s.cliIn("cargo build", args...)
			times = append(times, time.Since(start))
		}
		slices.Sort(times)
		t.Logf("%s: median %v", args[0], times[3])
		if times[3] > 50*time.Millisecond {
			t.Errorf("%s takes %v", args[0], times[3])
		}
	}
}

// The help offers `agent-peace [status] [--json]`.
func TestJSONWithoutCommand(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	if r := s.cli("--json"); r.code != 0 {
		t.Errorf("%+v", r)
	}
}

func TestVersion(t *testing.T) {
	s := newSandbox(t)
	r := s.cli("--version")
	name, version, _ := strings.Cut(strings.TrimSuffix(r.out, "\n"), " ")
	if r.code != 0 || r.errOut != "" || name != "agent-peace" || version == "" || strings.Contains(version, "\n") {
		t.Errorf("%+v", r)
	}
	if help := s.cli("help"); !strings.Contains(help.out, "--version") {
		t.Errorf("%s", help.out)
	}
}
