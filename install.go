package main

// `aforo instalar` and `desinstalar`, for the current user and without root.
// Installing only puts the program and the extension in place, turned off. What
// every chat shares (the service, its limits and max_concurrency) changes only
// with `aforo activar --todos`. The only agent settings file ever opened is
// subagents.json.

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

//go:embed aforo.service
var unitTemplate string

//go:embed extension/aforo.ts
var extensionSource []byte

// Marks that tell our files from someone else's with the same name.
const (
	binaryMarker    = "aforo:binary:5f0c2a"
	unitMarker      = "# aforo:"
	extensionMarker = "// aforo:"
	concurrencyKey  = "max_concurrency"
)

type places struct{ binary, unit, record, agentHome string }

func locate() places {
	home, _ := os.UserHomeDir()
	p := places{
		binary: filepath.Join(home, ".local/bin/aforo"),
		unit:   filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "systemd/user/aforo.service"),
		record: filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), "aforo/install.json"),
	}
	switch {
	case os.Getenv("GENTLE_PI_AGENT_HOME") != "":
		p.agentHome = os.Getenv("GENTLE_PI_AGENT_HOME")
	case os.Getenv("PI_CODING_AGENT_DIR") != "":
		p.agentHome = os.Getenv("PI_CODING_AGENT_DIR")
	default:
		p.agentHome = filepath.Join(home, ".gentle-shell/agent")
		if info, err := os.Stat(p.agentHome); err != nil || !info.IsDir() {
			p.agentHome = filepath.Join(home, ".pi/agent")
		}
	}
	return p
}

func extensionPath(agentHome string) string { return filepath.Join(agentHome, "extensions/aforo.ts") }
func settingsPath(agentHome string) string  { return filepath.Join(agentHome, "subagents.json") }

// previous is what max_concurrency was before we set it.
type previous struct {
	Had   bool            `json:"had"`
	Value json.RawMessage `json:"value,omitempty"`
	Set   string          `json:"set"`
	// Replaced is our earlier value, still in the file until Set is written.
	Replaced string `json:"replaced,omitempty"`
	Created  bool   `json:"created"` // the file did not exist
}

// ours reports whether aforo wrote this value.
func (p previous) ours(value string) bool {
	return value == p.Set || p.Replaced != "" && value == p.Replaced
}

type installRecord struct {
	AgentHomes []string `json:"agent_homes"`
	// Settings is what each settings file had; empty while nothing was changed.
	Settings map[string]previous `json:"settings"`
}

// encode cannot fail: the record holds only values read from valid JSON.
func (r installRecord) encode() []byte {
	data, _ := json.MarshalIndent(r, "", "  ")
	return data
}

// readRecord is empty only if there is no file: a damaged one is an error, since
// going on would lose what has to be restored.
func readRecord(path string) (installRecord, error) {
	empty := installRecord{Settings: map[string]previous{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	var record installRecord
	if err == nil {
		err = json.Unmarshal(data, &record)
	}
	if err == nil && (len(record.AgentHomes) == 0 || record.Settings == nil) {
		err = errors.New("está incompleto")
	}
	if err != nil {
		return empty, fmt.Errorf("%s está dañado (%w); corrígelo, o bórralo y revisa tú %s", path, err, concurrencyKey)
	}
	return record, nil
}

// step is one change, described before it is made.
type step struct {
	text  string
	apply func() error
}

// put writes a file only if its content or type differs.
func put(path string, data []byte, mode os.FileMode) []step {
	info, err := os.Lstat(path)
	if current, readErr := os.ReadFile(path); err == nil && readErr == nil &&
		info.Mode().IsRegular() && bytes.Equal(current, data) {
		return nil
	}
	return []step{{"escribir " + path, func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return writeAtomic(path, data, mode)
	}}}
}

// foreign reports a file that exists and was not written by aforo.
func foreign(path string, ours func([]byte) bool) error {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !ours(data):
		return fmt.Errorf("%s ya existe y no es de aforo; muévelo o bórralo tú", path)
	}
	return nil
}

func isBinary(data []byte) bool    { return bytes.Contains(data, []byte(binaryMarker)) }
func isUnit(data []byte) bool      { return bytes.HasPrefix(data, []byte(unitMarker)) }
func isExtension(data []byte) bool { return bytes.HasPrefix(data, []byte(extensionMarker)) }

// readSettings returns the file's object, its mode and whether it exists.
func readSettings(path string) (*object, os.FileMode, bool, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return &object{indent: "  ", newline: true}, 0o600, false, nil
	}
	if err != nil {
		return nil, 0, false, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, 0, false, err
	}
	o, err := parseObject(data)
	if err != nil {
		return nil, 0, false, fmt.Errorf("%s %w; corrígelo primero", path, err)
	}
	return o, info.Mode().Perm(), true, nil
}

// realPath follows a symlinked settings file, so that the link survives.
func realPath(path string) string {
	if target, err := filepath.EvalSymlinks(path); err == nil {
		return target
	}
	return path
}

func systemctl(args ...string) step {
	return step{"systemctl --user " + strings.Join(args, " "), func() error { return runSystemctl(args...) }}
}

func serviceRunning() bool {
	r := newReader()
	for pid := range r.processes() {
		if argv := r.argv(pid); len(argv) > 1 && filepath.Base(argv[0]) == "aforo" && argv[1] == "servicio" {
			return true
		}
	}
	return false
}

// unlessGone lets uninstall go on when there is no service manager and no
// service: there is nothing to stop. gone then does by hand what is left.
func unlessGone(s step, gone func() error) step {
	apply := s.apply
	s.apply = func() error {
		err := apply()
		if errors.Is(err, errNoManager) && !serviceRunning() {
			return gone()
		}
		return err
	}
	return s
}

// carryOut prints or applies the steps. A failed one does not stop the rest.
func carryOut(steps []step, dryRun bool, out, errOut io.Writer) int {
	code := 0
	for _, s := range steps {
		if dryRun {
			fmt.Fprintln(out, "haría:", s.text)
			continue
		}
		if err := s.apply(); err != nil {
			fmt.Fprintln(errOut, "aforo:", err)
			code = 1
		} else {
			fmt.Fprintln(out, "hecho:", s.text)
		}
	}
	return code
}

func install(dryRun bool, out, errOut io.Writer) int {
	p := locate()
	self, err := os.Executable()
	var program []byte
	if err == nil {
		program, err = os.ReadFile(self)
	}
	record, recordErr := readRecord(p.record)
	on, switchesErr := readSwitches()
	problems := errors.Join(err, recordErr, switchesErr,
		foreign(p.binary, isBinary), foreign(extensionPath(p.agentHome), isExtension))
	if !slices.Contains(record.AgentHomes, p.agentHome) {
		record.AgentHomes = append(record.AgentHomes, p.agentHome)
	}
	var keep []step
	var change [][]step
	if problems == nil && on.Todos { // the new program and settings take over
		keep, change, problems = sharedSteps(p, loadConfig(errOut), record)
	} else if problems == nil {
		// An older version turned everything on without the switch: it is given back.
		keep = put(p.record, record.encode(), 0o600)
		change, problems = sharedUndo(p, record, out)
		if len(record.Settings) > 0 {
			record.Settings = map[string]previous{}
			change = append(change, put(p.record, record.encode(), 0o600))
		}
	}
	if problems != nil {
		fmt.Fprintf(errOut, "aforo: no instalé nada.\n%v\n", problems)
		return 1
	}
	files := append(put(p.binary, program, 0o755), put(extensionPath(p.agentHome), extensionSource, 0o644)...)
	// The record goes first and alone: without it nothing could be restored. The
	// settings only change once the files that need them are there.
	code := runSteps(append([][]step{keep, files}, change...), dryRun, "aforo instalar", out, errOut)
	if code == 0 && !dryRun {
		fmt.Fprintln(out, "Listo. Las sesiones nuevas de pi ya tienen aforo; las abiertas, al reiniciarlas.")
		if !on.Todos && len(on.Chats) == 0 && len(on.Projects) == 0 {
			fmt.Fprintln(out, "Está apagado y no frena nada: enciéndelo con aforo activar (este chat), --proyecto o --todos.")
		}
	}
	return code
}

// ours reports a file that is there and was written by aforo.
func ours(path string, is func([]byte) bool) bool {
	data, err := os.ReadFile(path)
	return err == nil && is(data)
}

// runSteps applies groups in order and stops after the first that fails.
func runSteps(groups [][]step, dryRun bool, again string, out, errOut io.Writer) int {
	for _, group := range groups {
		if code := carryOut(group, dryRun, out, errOut); code != 0 {
			fmt.Fprintln(errOut, "aforo: no terminé. Corrige lo de arriba y vuelve a correr:", again)
			return code
		}
	}
	return 0
}

// sharedSteps turn on what every chat shares: the service, which sets the memory
// ceiling and the CPU weight, and max_concurrency. keep records the settings as
// they were; it has to be done before change.
func sharedSteps(p places, cfg config, record installRecord) (keep []step, change [][]step, err error) {
	wanted := strconv.Itoa(cfg.MaxAgents)
	problems := foreign(p.unit, isUnit)
	var settingsSteps []step
	var replaced []string // settings whose earlier value of ours is still in the file
	for _, home := range record.AgentHomes {
		if _, err := os.Stat(home); err != nil && home != p.agentHome {
			continue
		}
		settings := settingsPath(home)
		o, mode, exists, err := readSettings(settings)
		if err != nil {
			problems = errors.Join(problems, err)
			continue
		}
		current, has := o.get(concurrencyKey)
		before, known := record.Settings[settings]
		// Keep the original value unless the user changed it since.
		if !known || !has || !before.ours(string(current)) {
			before = previous{Had: has, Value: current, Created: !exists}
			known = false
		}
		before.Set, before.Replaced = wanted, ""
		if known && string(current) != wanted {
			before.Replaced = string(current)
			replaced = append(replaced, settings)
		}
		record.Settings[settings] = before
		if !has || string(current) != wanted {
			o.set(concurrencyKey, json.RawMessage(wanted))
			settingsSteps = append(settingsSteps, step{fmt.Sprintf("poner %s = %s en %s", concurrencyKey, wanted, settings), func() error {
				if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
					return err
				}
				return writeAtomic(realPath(settings), o.encode(), mode)
			}})
		}
	}
	if problems != nil {
		return nil, nil, problems
	}
	keep = put(p.record, record.encode(), 0o600)
	// Once the settings hold the new value, the earlier one is no longer ours.
	var confirm []step
	if len(replaced) > 0 {
		for _, settings := range replaced {
			before := record.Settings[settings]
			before.Replaced = ""
			record.Settings[settings] = before
		}
		final := record.encode()
		confirm = []step{{"confirmar en " + p.record, func() error { return writeAtomic(p.record, final, 0o600) }}}
	}
	unit := strings.ReplaceAll(unitTemplate, "{{AFORO}}", strings.ReplaceAll(p.binary, "%", "%%"))
	service := []step{systemctl("daemon-reload"), systemctl("enable", "aforo.service"), systemctl("restart", "aforo.service")}
	return keep, [][]step{put(p.unit, []byte(unit), 0o644), settingsSteps, confirm, service}, nil
}

func activateEverything(cfg config, out, errOut io.Writer) int {
	p := locate()
	record, err := readRecord(p.record)
	var keep []step
	var change [][]step
	if err == nil && !ours(p.binary, isBinary) {
		err = fmt.Errorf("falta %s; primero: aforo instalar", p.binary)
	}
	if err == nil {
		keep, change, err = sharedSteps(p, cfg, record)
	}
	if err != nil {
		fmt.Fprintf(errOut, "aforo: no cambié nada.\n%v\n", err)
		return 1
	}
	// On as soon as anything may change, so that `apagar --todos` undoes it all.
	flag := []step{{"encender aforo en todo", func() error { return changeSwitches(func(on *switches) { on.Todos = true }) }}}
	code := runSteps(append([][]step{keep, flag}, change...), false, "aforo activar --todos (o aforo apagar --todos)", out, errOut)
	if code == 0 {
		fmt.Fprintln(out, "aforo encendido en todo, también el techo de memoria, el peso de CPU y max_concurrency. "+
			"Las sesiones de pi nuevas toman max_concurrency. Se quita con: aforo apagar --todos")
	}
	return code
}

func remove(path string) step {
	return step{"quitar " + path, func() error { return os.Remove(path) }}
}

// restore undoes our max_concurrency, unless the user has changed it since.
func restore(path string, before previous, out io.Writer) ([]step, error) {
	o, mode, exists, err := readSettings(path)
	if err != nil || !exists {
		return nil, err
	}
	current, has := o.get(concurrencyKey)
	if !has || !before.ours(string(current)) {
		if has == before.Had && string(current) == string(before.Value) {
			return nil, nil // already restored by an earlier run
		}
		fmt.Fprintf(out, "%s: cambiaste %s después; lo dejo como está\n", path, concurrencyKey)
		return nil, nil
	}
	text := "quitar " + concurrencyKey + " de " + path
	if before.Had {
		o.set(concurrencyKey, before.Value)
		text = fmt.Sprintf("devolver %s = %s en %s", concurrencyKey, before.Value, path)
	} else {
		o.remove(concurrencyKey)
	}
	if before.Created && len(o.fields) == 0 {
		return []step{remove(path)}, nil
	}
	return []step{{text, func() error { return writeAtomic(realPath(path), o.encode(), mode) }}}, nil
}

// sharedUndo gives back what sharedSteps changed. An error means that a
// settings file cannot be restored: then nothing else may be touched.
func sharedUndo(p places, record installRecord, out io.Writer) ([][]step, error) {
	// The settings go first: if one cannot be read or written, nothing else is
	// removed and the command can be run again once it is fixed.
	var settings, stop, release, unit []step
	var problems error
	for path, before := range record.Settings {
		restored, err := restore(path, before, out)
		problems = errors.Join(problems, err)
		settings = append(settings, restored...)
	}
	if ours(p.unit, isUnit) {
		// The unit file stays until the service is stopped and the ceiling lifted:
		// a retry looks for it.
		stop = []step{unlessGone(systemctl("disable", "--now", "aforo.service"), func() error {
			wants := filepath.Join(filepath.Dir(p.unit), "default.target.wants/aforo.service")
			if err := os.Remove(wants); !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})}
		// Without a manager there is no unit left that could hold a ceiling.
		release = []step{unlessGone(step{"soltar el techo de memoria de los agentes", releaseCeiling}, forgetLimits)}
		unit = []step{remove(p.unit), unlessGone(systemctl("daemon-reload"), func() error { return nil })}
	}
	return [][]step{settings, stop, release, unit}, problems
}

func deactivateEverything(cfg config, out, errOut io.Writer) int {
	p := locate()
	record, err := readRecord(p.record)
	var groups [][]step
	if err == nil {
		groups, err = sharedUndo(p, record, out)
	}
	if err != nil {
		fmt.Fprintf(errOut, "aforo: no cambié nada.\n%v\nDespués vuelve a correr: aforo apagar --todos\n", err)
		return 1
	}
	if len(record.Settings) > 0 {
		record.Settings = map[string]previous{}
		groups = append(groups, put(p.record, record.encode(), 0o600))
	}
	// Last: it stays on until everything was given back.
	groups = append(groups, []step{{"apagar aforo en todo", func() error {
		return changeSwitches(func(on *switches) { on.Todos = false })
	}}})
	if code := runSteps(groups, false, "aforo apagar --todos", out, errOut); code != 0 {
		return code
	}
	fmt.Fprintln(out, "aforo apagado en todo.")
	sayStillOn(out, 0, cfg)
	return 0
}

func uninstall(dryRun bool, out, errOut io.Writer) int {
	p := locate()
	record, err := readRecord(p.record)
	var groups [][]step
	if err == nil {
		groups, err = sharedUndo(p, record, out)
	}
	if err != nil {
		fmt.Fprintf(errOut, "aforo: no quité nada.\n%v\nDespués vuelve a correr: aforo desinstalar\n", err)
		return 1
	}
	var off, files, last []step
	// Turned off everywhere before the files go.
	if _, err := os.Stat(switchesPath()); err == nil {
		off = []step{remove(switchesPath())}
	}
	homes := record.AgentHomes
	if !slices.Contains(homes, p.agentHome) {
		homes = append(homes, p.agentHome)
	}
	for _, home := range homes {
		if path := extensionPath(home); ours(path, isExtension) {
			files = append(files, remove(path))
		}
	}
	if ours(p.binary, isBinary) {
		last = append(last, remove(p.binary))
	}
	if _, err := os.Stat(historyPath()); err == nil {
		last = append(last, remove(historyPath()))
	}
	if _, err := os.Stat(p.record); err == nil {
		last = append(last, step{"quitar " + p.record, func() error {
			err := os.Remove(p.record)
			_ = os.Remove(filepath.Dir(p.record)) // only if empty
			return err
		}})
	}
	// The switch and the extension go right after the settings, before the service
	// steps: if one of those fails, no new chat asks a tool that is half removed.
	// The program and its record stay while anything else is left to undo.
	groups = append(slices.Insert(groups, 1, off, files), last)
	if len(slices.Concat(groups...)) == 0 {
		fmt.Fprintln(out, "No había nada de aforo que quitar.")
	}
	return runSteps(groups, dryRun, "aforo desinstalar", out, errOut)
}
