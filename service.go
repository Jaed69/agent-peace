package main

// `aforo servicio`: keeps the memory ceiling of the agents in step with the
// machine. It sleeps until the kernel reports memory pressure, or a slow tick.
// It writes nothing to disk and starts systemctl only to change something.

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strconv"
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
		return nil, fmt.Errorf("%s no es un archivo de presión del kernel", file)
	}
	if _, err := syscall.Write(fd, append([]byte(psiTrigger), 0)); err != nil {
		syscall.Close(fd)
		return nil, err
	}
	poller, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err == nil {
		err = syscall.EpollCtl(poller, syscall.EPOLL_CTL_ADD, fd, &syscall.EpollEvent{Events: syscall.EPOLLPRI, Fd: int32(fd)})
	}
	if err != nil {
		syscall.Close(fd)
		return nil, err
	}
	events := make(chan struct{}, 1)
	go func() {
		defer close(events)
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
func loop(events <-chan struct{}, stop <-chan os.Signal, interval, gap time.Duration, tick func()) {
	tick()
	last := time.Now()
	timer := time.NewTimer(interval)
	defer timer.Stop()
	soon := false
	for {
		select {
		case <-stop:
			return
		case _, ok := <-events:
			if !ok {
				events, interval = nil, min(interval, noPSIInterval)
				timer.Reset(interval)
			} else if !soon {
				soon = true
				timer.Reset(max(0, gap-time.Since(last)))
			}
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

func setProperties(warn io.Writer, unit string, properties ...string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	args := append([]string{"--user", "set-property", "--runtime", unit}, properties...)
	if out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput(); err != nil {
		fmt.Fprintf(warn, "aforo: systemctl falló: %v %s\n", err, out)
		return false
	}
	return true
}

type ceiling struct {
	r    *reader
	warn io.Writer

	configData []byte // to parse the config only when it changes
	cfg        config

	unit         string // unit we changed, "" if none
	lastMB       int    // last value set, 0 to set it again
	weightBefore string
}

func newCeiling(warn io.Writer) *ceiling {
	return &ceiling{r: newReader(), warn: warn, cfg: defaultConfig()}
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
	if c.unit != "" && c.unit != c.cfg.AgentUnit {
		c.release()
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
		if c.unit == "" {
			// 100 is the default and 60 is ours: both mean "reset it" later.
			if weight := c.r.text(dir + "/cpu.weight"); weight != "100" && weight != "60" {
				c.weightBefore = weight
			}
		}
		properties = append([]string{"CPUWeight=60"}, properties...)
	}
	if setProperties(c.warn, c.cfg.AgentUnit, properties...) {
		c.lastMB, c.unit = value, c.cfg.AgentUnit
	}
}

func (c *ceiling) release() {
	if c.unit != "" {
		setProperties(c.warn, c.unit, "MemoryHigh=infinity", "CPUWeight="+c.weightBefore)
		c.unit, c.lastMB, c.weightBefore = "", 0, ""
	}
}

// releaseCeiling lifts a ceiling left behind by a service that died.
func releaseCeiling(warn io.Writer) {
	cfg := loadConfig(warn)
	r := newReader()
	if dir, running := r.unitCgroup(cfg.AgentUnit); running {
		if high := r.text(dir + "/memory.high"); high == "" || high == "max" {
			return
		}
	} else {
		dropIn := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "systemd/user.control", cfg.AgentUnit+".d")
		if _, err := os.Stat(dropIn); err != nil || os.Getenv("XDG_RUNTIME_DIR") == "" {
			return
		}
	}
	setProperties(warn, cfg.AgentUnit, "MemoryHigh=infinity")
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
		fmt.Fprintf(warn, "aforo: sin avisos de presión de memoria (%v); reviso cada %v\n", err, noPSIInterval)
		interval = noPSIInterval
	}
	if test, err := time.ParseDuration(os.Getenv("AFORO_INTERVALO")); err == nil && test > 0 {
		interval = test
	}
	loop(events, stop, interval, pressureGap, c.tick)
	c.release()
}
