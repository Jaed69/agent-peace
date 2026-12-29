package main

// `aforo instalar` and `desinstalar`, for the current user and without root.
// The only agent settings file ever opened is subagents.json.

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
	AgentHomes []string            `json:"agent_homes"`
	Settings   map[string]previous `json:"settings"`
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
	if err == nil && (len(record.AgentHomes) == 0 || len(record.Settings) == 0) {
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
	cfg := loadConfig(errOut)
	self, err := os.Executable()
	var program []byte
	if err == nil {
		program, err = os.ReadFile(self)
	}
	settings := settingsPath(p.agentHome)
	o, mode, exists, settingsErr := readSettings(settings)
	record, recordErr := readRecord(p.record)
	problems := errors.Join(err, settingsErr, recordErr,
		foreign(p.binary, isBinary), foreign(p.unit, isUnit), foreign(extensionPath(p.agentHome), isExtension))
	if problems != nil {
		fmt.Fprintf(errOut, "aforo: no instalé nada.\n%v\n", problems)
		return 1
	}

	if !slices.Contains(record.AgentHomes, p.agentHome) {
		record.AgentHomes = append(record.AgentHomes, p.agentHome)
	}
	wanted := strconv.Itoa(cfg.MaxAgents)
	current, has := o.get(concurrencyKey)
	before, known := record.Settings[settings]
	// Keep the original value unless the user changed it since the last install.
	if !known || !has || !before.ours(string(current)) {
		before = previous{Had: has, Value: current, Created: !exists}
		known = false
	}
	before.Set, before.Replaced = wanted, ""
	if known && string(current) != wanted {
		before.Replaced = string(current)
	}
	// encode cannot fail: the record holds only values read from valid JSON.
	encode := func() []byte {
		record.Settings[settings] = before
		data, _ := json.MarshalIndent(record, "", "  ")
		return data
	}
	recordData := encode()
	// Once the settings hold the new value, the earlier one is no longer ours.
	var confirm []step
	if before.Replaced != "" {
		before.Replaced = ""
		final := encode()
		confirm = []step{{"confirmar en " + p.record, func() error { return writeAtomic(p.record, final, 0o600) }}}
	}

	unit := strings.ReplaceAll(unitTemplate, "{{AFORO}}", strings.ReplaceAll(p.binary, "%", "%%"))
	files := put(p.binary, program, 0o755)
	files = append(files, put(p.unit, []byte(unit), 0o644)...)
	files = append(files, put(extensionPath(p.agentHome), extensionSource, 0o644)...)
	var change []step
	if !has || string(current) != wanted {
		o.set(concurrencyKey, json.RawMessage(wanted))
		change = append(change, step{fmt.Sprintf("poner %s = %s en %s", concurrencyKey, wanted, settings), func() error {
			if err := os.MkdirAll(filepath.Dir(settings), 0o755); err != nil {
				return err
			}
			return writeAtomic(realPath(settings), o.encode(), mode)
		}})
	}
	service := []step{systemctl("daemon-reload"), systemctl("enable", "aforo.service"), systemctl("restart", "aforo.service")}
	// The record goes first and alone: without it the original settings could not be
	// restored. The settings only change once the files that need them are there.
	for _, group := range [][]step{put(p.record, recordData, 0o600), files, change, confirm, service} {
		if code := carryOut(group, dryRun, out, errOut); code != 0 {
			fmt.Fprintln(errOut, "aforo: no terminé. Corrige lo de arriba y vuelve a correr: aforo instalar")
			return code
		}
	}
	if !dryRun {
		fmt.Fprintln(out, "Listo. Las sesiones nuevas de pi ya usan aforo; las abiertas, al reiniciarlas.")
	}
	return 0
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

func uninstall(dryRun bool, out, errOut io.Writer) int {
	p := locate()
	record, recordErr := readRecord(p.record)
	if recordErr != nil {
		fmt.Fprintf(errOut, "aforo: no quité nada.\n%v\nDespués vuelve a correr: aforo desinstalar\n", recordErr)
		return 1
	}
	ours := func(path string, is func([]byte) bool) bool {
		data, err := os.ReadFile(path)
		return err == nil && is(data)
	}
	// The settings go first: if one cannot be read or written, nothing else is
	// removed and `desinstalar` can be run again once it is fixed.
	var settings, steps, stop, release, unit, last []step
	var problems error
	for path, before := range record.Settings {
		restored, err := restore(path, before, out)
		problems = errors.Join(problems, err)
		settings = append(settings, restored...)
	}
	if problems != nil {
		fmt.Fprintf(errOut, "aforo: no quité nada.\n%v\nDespués vuelve a correr: aforo desinstalar\n", problems)
		return 1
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
	homes := record.AgentHomes
	if !slices.Contains(homes, p.agentHome) {
		homes = append(homes, p.agentHome)
	}
	for _, home := range homes {
		if path := extensionPath(home); ours(path, isExtension) {
			steps = append(steps, remove(path))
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
	if len(settings)+len(steps)+len(stop)+len(last) == 0 { // release and unit go with stop
		fmt.Fprintln(out, "No había nada de aforo que quitar.")
	}
	// The program and its record stay while anything else is left to undo.
	for _, group := range [][]step{settings, steps, stop, release, unit, last} {
		if code := carryOut(group, dryRun, out, errOut); code != 0 {
			fmt.Fprintln(errOut, "aforo: no terminé. Corrige lo de arriba y vuelve a correr: aforo desinstalar")
			return code
		}
	}
	return 0
}
