package main

// Where aforo is on. It is off until the user says where: a chat, a project or
// everything. The extension reads the same file before doing anything, so that
// a chat where it is off starts no process. No file means off everywhere.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

type switches struct {
	Todos bool `json:"todos,omitempty"`
}

func switchesPath() string {
	return filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), "aforo/on.json")
}

// readSwitches is all off without a file. One that cannot be read or is damaged
// is an error: the extension takes it as off, and it must not be overwritten.
func readSwitches() (on switches, err error) {
	data, err := os.ReadFile(switchesPath())
	if errors.Is(err, fs.ErrNotExist) {
		return on, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &on)
	}
	if err != nil {
		return switches{}, fmt.Errorf("no puedo leer %s (%w); corrígelo o bórralo", switchesPath(), err)
	}
	return on, nil
}

func (s switches) write() error {
	if !s.Todos {
		if err := os.Remove(switchesPath()); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(switchesPath()), 0o700); err != nil {
		return err
	}
	return writeAtomic(switchesPath(), data, 0o600)
}

// changeSwitches changes them while nobody else does.
func changeSwitches(change func(*switches)) error {
	var failed error
	err := withLedger(func(*ledger) { // the lock of the approvals
		on, err := readSwitches()
		if err != nil {
			failed = err
			return
		}
		change(&on)
		failed = on.write()
	})
	return errors.Join(err, failed)
}

// toggle is `aforo activar --todos` and `aforo apagar --todos`.
func toggle(activate bool, opts options, out, errOut io.Writer) int {
	if !opts.flags["--todos"] {
		fmt.Fprintln(errOut, "aforo: di dónde: --todos")
		return 1
	}
	if !activate {
		return deactivateEverything(loadConfig(errOut), out, errOut)
	}
	record, err := readRecord(locate().record)
	if err == nil && len(record.AgentHomes) == 0 {
		err = errors.New("no está instalado; primero: aforo instalar")
	}
	if err != nil {
		fmt.Fprintln(errOut, "aforo:", err)
		return 1
	}
	return activateEverything(loadConfig(errOut), out, errOut)
}

// onReport is where aforo is on, for `aforo estado`.
type onReport struct {
	Todos bool `json:"todos"`
}

func (o onReport) text() string {
	if !o.Todos {
		return "Apagado: no frena nada. Para encenderlo: aforo activar --todos"
	}
	return "Encendido en: todo (--todos)"
}
