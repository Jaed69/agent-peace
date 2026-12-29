package main

// The rate of writes to swap on disk. Swap that is full does no harm; writing to
// it all the time does. The kernel counts every page sent to swap (pswpout),
// zram included, so zram's own writes are taken off. A rate needs two readings:
// whoever asks, and the service, leave one in the runtime folder (memory, not
// disk), so nobody has to wait for the second.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	swapBrakeMBs   = 10.0
	minSwapSeconds = 2.0   // closer readings are too noisy
	maxSwapSeconds = 120.0 // older ones say nothing about now
	sectorBytes    = 512   // the unit of /sys/block/*/stat
)

type swapMark struct {
	At    float64 `json:"at"` // seconds since boot
	Pages int64   `json:"pages"`
}

// swapMarks are the last two readings, so that a question right after another
// still has one old enough to compare with.
type swapMarks struct {
	Previous swapMark `json:"previous"`
	Last     swapMark `json:"last"`
}

// diskSwapPages is how many pages have gone to swap on disk since boot. It is
// unknown without swap on disk, or if zram's share cannot be told.
func (r *reader) diskSwapPages() (int64, bool) {
	swap := r.swap()
	if swap.diskKB == 0 {
		return 0, false
	}
	var zram int64
	for _, device := range swap.zramDevices {
		fields := strings.Fields(r.text("sys/block/" + device + "/stat"))
		if len(fields) < 7 {
			return 0, false
		}
		sectors, err := strconv.ParseInt(fields[6], 10, 64) // sectors written
		if err != nil {
			return 0, false
		}
		zram += sectors * sectorBytes / int64(os.Getpagesize())
	}
	all, ok := r.keyed("proc/vmstat")["pswpout"]
	return max(0, all-zram), ok
}

func swapPath() string { return filepath.Join(stateDir(), "swap.json") }

func readSwapMarks() (marks swapMarks) {
	data, err := os.ReadFile(swapPath())
	if err != nil || json.Unmarshal(data, &marks) != nil {
		return swapMarks{}
	}
	return marks
}

// diskSwapRate is in MB/s since a reading of a while ago; 0 if there is none.
func (r *reader) diskSwapRate() float64 {
	pages, ok := r.diskSwapPages()
	if !ok {
		return 0
	}
	now, marks := r.now(), readSwapMarks()
	for _, mark := range []swapMark{marks.Last, marks.Previous} {
		if age := now - mark.At; mark.At > 0 && age >= minSwapSeconds {
			if age > maxSwapSeconds {
				return 0
			}
			return float64(max(0, pages-mark.Pages)) * float64(os.Getpagesize()) / mib / age
		}
	}
	return 0
}

// noteSwap leaves a reading for later. It is only a hint: failures are ignored.
func (r *reader) noteSwap() {
	pages, ok := r.diskSwapPages()
	if !ok {
		return
	}
	now, marks := r.now(), readSwapMarks()
	if marks.Last.At > 0 && now >= marks.Last.At && now-marks.Last.At < minSwapSeconds {
		return
	}
	marks.Previous, marks.Last = marks.Last, swapMark{now, pages}
	if data, err := json.Marshal(marks); err == nil && privateDir(stateDir()) == nil {
		_ = writeAtomic(swapPath(), data, 0o600)
	}
}
