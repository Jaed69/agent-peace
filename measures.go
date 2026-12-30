package main

// What `measure` and `compare` found: summed up, shown, and kept so that a later
// run and `choose` can look back: a name, numbers and hashes. Never the command
// or a path.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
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
