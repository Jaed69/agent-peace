package main

// `agent-peace service`: keeps the memory ceiling of the agents in step with the
// machine. It sleeps until the kernel reports memory pressure, or a slow tick.
// It starts systemctl only to change something, and writes one small record in
// the runtime folder (memory, not disk) with what the unit had before.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	calmInterval  = 30 * time.Second
	noPSIInterval = 10 * time.Second
	pressureGap   = 2 * time.Second
	// 200 ms stalled within 2 s. Unprivileged windows must be multiples of 2 s.
	psiTrigger     = "some 200000 2000000"
	procSuperMagic = 0x9fa0
)

// pressureEvents registers a PSI trigger and delivers one value per event.
// See https://docs.kernel.org/accounting/psi.html
func pressureEvents(file string) (<-chan struct{}, error) {
	fd, err := syscall.Open(file, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Fstatfs(fd, &fs); err != nil || int64(fs.Type) != procSuperMagic {
		syscall.Close(fd)
		return nil, fmt.Errorf("%s is not a kernel pressure file", file)
	}
	if _, err := syscall.Write(fd, append([]byte(psiTrigger), 0)); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	poller, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	if err := syscall.EpollCtl(poller, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLPRI, Fd: int32(fd)}); err != nil {
		syscall.Close(poller)
		syscall.Close(fd)
		return nil, err
	}
	events := make(chan struct{}, 1)
	go func() {
		defer close(events)
		defer syscall.Close(fd)
		defer syscall.Close(poller)
		var ready [1]syscall.EpollEvent
		for {
			n, err := syscall.EpollWait(poller, ready[:], -1)
			if err == syscall.EINTR {
				continue
			}
			if err != nil || n < 1 || ready[0].Events&syscall.EPOLLERR != 0 {
				return
			}
			select {
			case events <- struct{}{}:
			default: // one is already waiting
			}
		}
	}()
	return events, nil
}

// loop calls tick now, every interval, and after an event, but never twice
// within gap because of events.
func loop(events, wake <-chan struct{}, stop <-chan os.Signal, interval, gap time.Duration, tick func()) {
	tick()
	last := time.Now()
	timer := time.NewTimer(interval)
	defer timer.Stop()
	soon := false
	hurry := func() { // tick as soon as the gap allows
		if !soon {
			soon = true
			timer.Reset(max(0, gap-time.Since(last)))
		}
	}
	for {
		select {
		case <-stop:
			return
		case _, ok := <-events:
			if !ok {
				events, interval = nil, min(interval, noPSIInterval)
				timer.Reset(interval)
			} else {
				hurry()
			}
		case <-wake:
			hurry()
		case <-timer.C:
			tick()
			last, soon = time.Now(), false
			timer.Reset(interval)
		}
	}
}

// unitCgroup finds the folder of a running user unit.
func (r *reader) unitCgroup(unit string) (string, bool) {
	uid := os.Getuid()
	base := fmt.Sprintf("sys/fs/cgroup/user.slice/user-%d.slice/user@%d.service", uid, uid)
	for _, pattern := range []string{"app.slice", "", "*", "*/*"} {
		dir := filepath.Join(base, pattern, unit)
		if pattern == "*" || pattern == "*/*" {
			matches, _ := filepath.Glob(r.path(dir))
			if len(matches) == 0 {
				continue
			}
			dir, _ = filepath.Rel(r.root, matches[0])
		}
		if info, err := os.Stat(r.path(dir)); err == nil && info.IsDir() {
			return dir, true
		}
	}
	return "", false
}

// errNoManager: there is no user service manager to talk to, so nothing runs under it.
var errNoManager = errors.New("no user service manager")

// The bus socket is not there, as opposed to a manager that refused or failed.
var unreachable = regexp.MustCompile(`Failed to connect to .*(No such file or directory|No medium found|not defined)`)

// errNoUnit: the unit does not exist, so it has no limits.
var errNoUnit = errors.New("the unit no longer exists")

var notFound = regexp.MustCompile(`Unit \S+ not found`)

func runSystemctl(args ...string) error {
	limit := 10 * time.Second
	if args[0] == "restart" || args[0] == "disable" {
		limit = 2 * time.Minute // stopping a unit may take its stop timeout, 90 s by default
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	args = append([]string{"--user"}, args...)
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C") // for the message above
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if unreachable.Match(out) {
		err = errNoManager
	} else if notFound.Match(out) {
		err = errNoUnit
	}
	return fmt.Errorf("systemctl %s: %w %s", strings.Join(args, " "), err, out)
}

func setProperties(unit string, properties ...string) error {
	return runSystemctl(append([]string{"set-property", "--runtime", unit}, properties...)...)
}

// limits is what a unit had before agent-peace changed it.
type limits struct {
	Unit   string `json:"unit"` // "" means nothing was changed
	High   string `json:"memory_high"`
	Weight string `json:"cpu_weight"` // "" resets it
}

func limitsPath() string { return filepath.Join(stateDir(), "ceiling.json") }

// readLimits is empty only if there is no record. One that cannot be read, or is
// damaged, is an error: what the unit had is unknown, not "nothing was changed".
func readLimits(path string) (limits, error) {
	var l limits
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return l, nil
	}
	if err != nil { // it may be whole: no advice to delete it
		return limits{}, fmt.Errorf("cannot read the record of the previous limits: %w", err)
	}
	err = json.Unmarshal(data, &l)
	if err == nil && (l.Unit == "" || l.High == "") {
		err = errors.New("it is incomplete")
	}
	if err != nil {
		return limits{}, fmt.Errorf("%s is damaged (%w); check the limits of the unit and delete it", path, err)
	}
	return l, nil
}

func (r *reader) limitsOf(unit, dir string) limits {
	l := limits{Unit: unit, High: r.text(dir + "/memory.high"), Weight: r.text(dir + "/cpu.weight")}
	if l.High == "" || l.High == "max" {
		l.High = "infinity"
	}
	if l.Weight == "100" { // the default
		l.Weight = ""
	}
	return l
}

func saveLimits(l limits) error {
	if err := privateDir(stateDir()); err != nil {
		return err
	}
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	return writeAtomic(limitsPath(), data, 0o600)
}

func forgetLimits(path string) error {
	if err := os.Remove(path); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// restoreLimits gives a unit back what it had. The record stays unless it worked
// or the unit is gone.
func restoreLimits(l limits, path string) error {
	if l.Unit == "" {
		return nil
	}
	if err := setProperties(l.Unit, "MemoryHigh="+l.High, "CPUWeight="+l.Weight); err != nil && !errors.Is(err, errNoUnit) {
		return err
	}
	return forgetLimits(path)
}

type ceiling struct {
	r    *reader
	warn io.Writer

	configData []byte // to parse the config only when it changes
	cfg        config

	before   limits // of the unit we changed; kept on file for a restart after a crash
	lastMB   int    // last value set, 0 to set it again
	reported bool   // the damaged record, once

	every   time.Duration // how often the watched jobs are measured
	sampled time.Time
	wake    func()      // makes the loop tick soon; nil outside the service
	nudge   *time.Timer // the next early sample
	paid    time.Time   // until when the CPU of past samples is paid for
}

func newCeiling(warn io.Writer) *ceiling {
	before, _ := readLimits(limitsPath()) // tick reports a damaged one
	return &ceiling{r: newReader(), warn: warn, cfg: defaultConfig(), before: before}
}

func (c *ceiling) reloadConfig() {
	data, err := os.ReadFile(configPath())
	if err != nil {
		data = []byte("{}")
	}
	if string(data) != string(c.configData) {
		c.configData, c.cfg = data, parseConfig(data, c.warn)
	}
}

func (c *ceiling) tick() {
	c.reloadConfig()
	if c.before.Unit != "" && c.before.Unit != c.cfg.AgentUnit && !c.release() {
		return // tried again on the next tick
	}
	dir, running := c.r.unitCgroup(c.cfg.AgentUnit)
	if !running {
		c.lastMB = 0
		return
	}
	value := ceilingMB(c.r, c.cfg)
	if value <= 0 || c.lastMB > 0 && max(value-c.lastMB, c.lastMB-value)*20 <= c.lastMB {
		return
	}
	properties := []string{"MemoryHigh=" + strconv.Itoa(value) + "M"}
	if c.lastMB == 0 {
		properties = append([]string{"CPUWeight=60"}, properties...)
	}
	saved, err := readLimits(limitsPath())
	if c.before.Unit == "" {
		if err != nil {
			// The unit may still hold our values: they are not what it had.
			if !c.reported {
				fmt.Fprintf(c.warn, "agent-peace: %v\n", err)
				c.reported = true
			}
			return
		}
		c.before, c.reported = c.r.limitsOf(c.cfg.AgentUnit, dir), false
	}
	// Recorded first: what cannot be undone is not changed. Written only if the
	// record is missing or differs (`--release` by hand removes it).
	if err != nil || saved != c.before {
		if err := saveLimits(c.before); err != nil {
			fmt.Fprintf(c.warn, "agent-peace: cannot record the previous limits: %v\n", err)
			return
		}
	}
	if err := setProperties(c.cfg.AgentUnit, properties...); err != nil {
		fmt.Fprintf(c.warn, "agent-peace: %v\n", err)
		return
	}
	c.lastMB = value
}

// release forgets the unit only if it got its own limits back.
func (c *ceiling) release() bool {
	if err := restoreLimits(c.before, limitsPath()); err != nil {
		fmt.Fprintf(c.warn, "agent-peace: %v\n", err)
		return false
	}
	c.before, c.lastMB = limits{}, 0
	return true
}

// releaseCeiling undoes what a service that died left behind, from its record.
func releaseCeiling(record string) error {
	before, err := readLimits(record)
	if err != nil {
		return err
	}
	return restoreLimits(before, record)
}

func serve(warn io.Writer) {
	// Small on purpose: one thread of Go code and an eager collector.
	runtime.GOMAXPROCS(1)
	debug.SetGCPercent(20)

	stop := make(chan os.Signal, 1)
	signal.Notify(stop, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	c := newCeiling(warn)
	events, err := pressureEvents(c.r.path("proc/pressure/memory"))
	interval := calmInterval
	if err != nil {
		fmt.Fprintf(warn, "agent-peace: no memory pressure events (%v); checking every %v\n", err, noPSIInterval)
		interval = noPSIInterval
	}
	if test, err := time.ParseDuration(os.Getenv("AGENT_PEACE_INTERVAL")); err == nil && test > 0 {
		interval = test
	}
	c.every = interval
	wake := make(chan struct{}, 1)
	c.wake = func() {
		select {
		case wake <- struct{}{}:
		default: // one is waiting already
		}
	}
	// The job starts just after its approval: look once it has had time to.
	if err := listen(func() { time.AfterFunc(min(pressureGap, c.every), c.wake) }); err != nil {
		fmt.Fprintf(warn, "agent-peace: cannot be woken (%v); short jobs may be missed\n", err)
	}
	defer os.Remove(wakePath())
	loop(events, wake, stop, interval, pressureGap, func() {
		c.tick()
		c.learn()
		c.r.noteSwap()
	})
	c.release()
}
