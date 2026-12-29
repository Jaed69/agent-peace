package main

// What the kernel says about this machine. Only /proc, /sys and cgroup files are
// read, under $AGENT_PEACE_ROOT, and a missing file just means "not available".

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

// reader reads kernel files into one buffer that it reuses.
type reader struct {
	root string
	buf  []byte
}

func newReader() *reader {
	root := os.Getenv("AGENT_PEACE_ROOT")
	if root == "" {
		root = "/"
	}
	return &reader{root: root}
}

func (r *reader) path(name string) string { return filepath.Join(r.root, name) }

// read returns the file's content, valid until the next read.
func (r *reader) read(name string) []byte {
	file, err := os.Open(r.path(name))
	if err != nil {
		return nil
	}
	defer file.Close()
	r.buf = r.buf[:0]
	for {
		r.buf = slices.Grow(r.buf, 512)
		n, err := file.Read(r.buf[len(r.buf):cap(r.buf)])
		r.buf = r.buf[:len(r.buf)+n]
		if err == io.EOF {
			return r.buf
		}
		if err != nil {
			return nil
		}
	}
}

func (r *reader) text(name string) string { return string(bytes.TrimSpace(r.read(name))) }

func (r *reader) number(name string) (int64, bool) {
	value, err := strconv.ParseInt(r.text(name), 10, 64)
	return value, err == nil
}

func (r *reader) list(name string) []string {
	entries, err := os.ReadDir(r.path(name))
	if err != nil {
		return nil
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}

// keyed reads "key value" lines such as meminfo, memory.stat or status.
func (r *reader) keyed(name string) map[string]int64 {
	values := map[string]int64{}
	for _, line := range strings.Split(string(r.read(name)), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 {
			if value, err := strconv.ParseInt(fields[1], 10, 64); err == nil {
				values[strings.TrimSuffix(fields[0], ":")] = value
			}
		}
	}
	return values
}

func (r *reader) memory() (totalKB, availableKB int64) {
	info := r.keyed("proc/meminfo")
	availableKB, ok := info["MemAvailable"]
	if !ok {
		availableKB = info["MemFree"] + info["Cached"]
	}
	return info["MemTotal"], availableKB
}

func (r *reader) cores() int {
	count := 0
	for _, part := range strings.Split(r.text("sys/devices/system/cpu/online"), ",") {
		first, last, isRange := strings.Cut(part, "-")
		if !isRange {
			last = first
		}
		from, err1 := strconv.Atoi(first)
		to, err2 := strconv.Atoi(last)
		if err1 == nil && err2 == nil {
			count += to - from + 1
		}
	}
	if count == 0 {
		count = bytes.Count(r.read("proc/cpuinfo"), []byte("\nprocessor")) + 1
		if count == 1 {
			count = runtime.NumCPU()
		}
	}
	return count
}

type swapInfo struct {
	zramSizeKB, zramUsedKB, zramFreeKB int64 // zram devices used as swap
	storedBytes, compressedBytes       int64 // every zram device
	zramMemoryBytes                    int64 // RAM they really occupy
	diskKB, diskUsedKB                 int64
	zramDevices                        []string // the zram devices used as swap
}

func (r *reader) swap() swapInfo {
	var s swapInfo
	for _, line := range strings.Split(string(r.read("proc/swaps")), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		size, err1 := strconv.ParseInt(fields[2], 10, 64)
		used, err2 := strconv.ParseInt(fields[3], 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		device := filepath.Base(fields[0])
		if !strings.HasPrefix(device, "zram") {
			s.diskKB += size
			s.diskUsedKB += used
			continue
		}
		s.zramDevices = append(s.zramDevices, device)
		if disksize, ok := r.number("sys/block/" + device + "/disksize"); ok {
			size = disksize / 1024
		}
		s.zramSizeKB += size
		s.zramUsedKB += used
		s.zramFreeKB += max(0, size-used)
	}
	for _, device := range r.list("sys/block") {
		if !strings.HasPrefix(device, "zram") {
			continue
		}
		// orig_data_size compr_data_size mem_used_total ...
		fields := strings.Fields(r.text("sys/block/" + device + "/mm_stat"))
		if len(fields) < 3 {
			continue
		}
		stored, _ := strconv.ParseInt(fields[0], 10, 64)
		compressed, _ := strconv.ParseInt(fields[1], 10, 64)
		used, _ := strconv.ParseInt(fields[2], 10, 64)
		s.storedBytes += stored
		s.compressedBytes += compressed
		s.zramMemoryBytes += used
	}
	return s
}

// pressure is the "some avg10" of a PSI file: % of the last 10 s spent waiting.
func (r *reader) pressure(kind string) float64 {
	_, rest, found := strings.Cut(string(r.read("proc/pressure/"+kind)), "some avg10=")
	if !found {
		return 0
	}
	value, _, _ := strings.Cut(rest, " ")
	number, _ := strconv.ParseFloat(value, 64)
	return number
}

// cpuTemperature only opens CPU sensors: reading others (wifi) can hang.
func (r *reader) cpuTemperature() *int {
	var hottest *int
	for _, hwmon := range r.list("sys/class/hwmon") {
		dir := "sys/class/hwmon/" + hwmon
		switch r.text(dir + "/name") {
		case "k10temp", "coretemp", "zenpower", "cpu_thermal":
		default:
			continue
		}
		for _, file := range r.list(dir) {
			if !strings.HasPrefix(file, "temp") || !strings.HasSuffix(file, "_input") {
				continue
			}
			if value, ok := r.number(dir + "/" + file); ok {
				degrees := int(value / 1000)
				if hottest == nil || degrees > *hottest {
					hottest = &degrees
				}
			}
		}
	}
	return hottest
}

type batteryInfo struct {
	Percent     int  `json:"percent"`
	Discharging bool `json:"discharging"`
}

func (r *reader) battery() *batteryInfo {
	var battery *batteryInfo
	for _, supply := range r.list("sys/class/power_supply") {
		dir := "sys/class/power_supply/" + supply
		// "Device" scope is a mouse or a headset, not the laptop.
		if r.text(dir+"/type") != "Battery" || r.text(dir+"/scope") == "Device" {
			continue
		}
		percent, ok := r.number(dir + "/capacity")
		if ok && (battery == nil || int(percent) < battery.Percent) {
			battery = &batteryInfo{int(percent), r.text(dir+"/status") == "Discharging"}
		}
	}
	return battery
}

// now is the time since boot in seconds, comparable with a process start time.
func (r *reader) now() float64 {
	first, _, _ := strings.Cut(r.text("proc/uptime"), " ")
	seconds, _ := strconv.ParseFloat(first, 64)
	return seconds
}
