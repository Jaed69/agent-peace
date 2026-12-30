package app

// `agent-peace install` and `uninstall`, for the current user and without root.
// Installing only puts the program and the extension in place, turned off. What
// every chat shares (the service, its limits and max_concurrency) changes only
// with `agent-peace on --all`. The only agent settings file ever opened is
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
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/Jaed69/agent-peace/extension"
)

//go:embed agent-peace.service
var unitTemplate string

const concurrencyKey = "max_concurrency"

// product is one name this tool has been installed under. The marks tell its
// files from someone else's with the same name.
type product struct {
	name, serviceCommand                      string
	binaryMarker, unitMarker, extensionMarker string
}

var (
	current = product{"agent-peace", "service", "agent-peace:binary:9c41d7", "# agent-peace:", "// agent-peace:"}
	// former is the first name: installing gives back what that install changed.
	former = product{"aforo", "servicio", "aforo:binary:5f0c2a", "# aforo:", "// aforo:"}
)

type places struct {
	product
	binary, unit, record, switches, history, ceiling, agentHome string
	counted                                                     []string // the files of the count and of `measure`
}

func locate() places { return locateAs(current) }

func locateAs(tool product) places {
	home, _ := os.UserHomeDir()
	state := filepath.Join(xdgDir("XDG_STATE_HOME", ".local/state"), tool.name)
	p := places{
		product:  tool,
		binary:   filepath.Join(home, ".local/bin", tool.name),
		unit:     filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "systemd/user", tool.name+".service"),
		record:   filepath.Join(state, "install.json"),
		switches: filepath.Join(state, "on.json"),
		history:  filepath.Join(state, "history.jsonl"),
		counted: []string{filepath.Join(state, "counts.json"), filepath.Join(state, "failures.json"),
			filepath.Join(state, "measures.json")},
		ceiling: filepath.Join(stateDirOf(tool.name), "ceiling.json"),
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

func (p places) extension(agentHome string) string {
	return filepath.Join(agentHome, "extensions", p.name+".ts")
}

func settingsPath(agentHome string) string { return filepath.Join(agentHome, "subagents.json") }

// previous is what max_concurrency was before we set it.
type previous struct {
	Had   bool            `json:"had"`
	Value json.RawMessage `json:"value,omitempty"`
	Set   string          `json:"set"`
	// Replaced is our earlier value, still in the file until Set is written.
	Replaced string `json:"replaced,omitempty"`
	Created  bool   `json:"created"` // the file did not exist
}

// ours reports whether agent-peace wrote this value.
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
		err = errors.New("it is incomplete")
	}
	if err != nil {
		return empty, fmt.Errorf("%s is damaged (%w); fix it, or delete it and check %s yourself", path, err, concurrencyKey)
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
	return []step{{"write " + path, func() error {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return writeAtomic(path, data, mode)
	}}}
}

// foreign reports a file that exists and was not written by agent-peace.
func foreign(path string, ours func([]byte) bool) error {
	data, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return err
	case !ours(data):
		return fmt.Errorf("%s exists and agent-peace did not write it; move or delete it yourself", path)
	}
	return nil
}

func (p places) isBinary(data []byte) bool { return bytes.Contains(data, []byte(p.binaryMarker)) }
func (p places) isUnit(data []byte) bool   { return bytes.HasPrefix(data, []byte(p.unitMarker)) }
func (p places) isExtension(data []byte) bool {
	return bytes.HasPrefix(data, []byte(p.extensionMarker))
}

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
		return nil, 0, false, fmt.Errorf("%s %w; fix it first", path, err)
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

func serviceRunning(tool product) bool {
	r := newReader()
	for pid := range r.processes() {
		if argv := r.argv(pid); len(argv) > 1 && filepath.Base(argv[0]) == tool.name && argv[1] == tool.serviceCommand {
			return true
		}
	}
	return false
}

// unlessGone lets uninstall go on when there is no service manager and no
// service: there is nothing to stop. gone then does by hand what is left.
func unlessGone(tool product, s step, gone func() error) step {
	apply := s.apply
	s.apply = func() error {
		err := apply()
		if errors.Is(err, errNoManager) && !serviceRunning(tool) {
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
			fmt.Fprintln(out, "would:", s.text)
			continue
		}
		if err := s.apply(); err != nil {
			fmt.Fprintln(errOut, "agent-peace:", err)
			code = 1
		} else {
			fmt.Fprintln(out, "done:", s.text)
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
		foreign(p.binary, p.isBinary), foreign(p.extension(p.agentHome), p.isExtension))
	if problems != nil {
		fmt.Fprintf(errOut, "agent-peace: nothing was installed.\n%v\n", problems)
		return 1
	}
	if code := removeFormer(dryRun, out, errOut); code != 0 {
		return code
	}
	if !slices.Contains(record.AgentHomes, p.agentHome) {
		record.AgentHomes = append(record.AgentHomes, p.agentHome)
	}
	var keep []step
	var change [][]step
	if on.All { // the new program and settings take over
		keep, change, problems = sharedSteps(p, loadConfig(errOut), record)
	} else {
		// An older version turned everything on without the switch: it is given back.
		keep = put(p.record, record.encode(), 0o600)
		change, problems = sharedUndo(p, record, out)
		if len(record.Settings) > 0 {
			record.Settings = map[string]previous{}
			change = append(change, put(p.record, record.encode(), 0o600))
		}
	}
	if problems != nil {
		fmt.Fprintf(errOut, "agent-peace: nothing was installed.\n%v\n", problems)
		return 1
	}
	files := put(p.binary, program, 0o755)
	withPi := p.hasPi()
	if withPi {
		files = append(files, put(p.extension(p.agentHome), extension.Source, 0o644)...)
	}
	guide := skillSteps(out)
	// The record goes first and alone: without it nothing could be restored. The
	// settings only change once the files that need them are there.
	code := runSteps(append([][]step{keep, files}, change...), dryRun, "agent-peace install", out, errOut)
	if code == 0 {
		writeSkill(guide, dryRun, out, errOut)
	}
	if code == 0 && !dryRun {
		sayInstalled(out, p, withPi, on)
	}
	return code
}

// hasPi: there is a pi or Gentle Shell whose calls can be held.
func (p places) hasPi() bool {
	if info, err := os.Stat(p.agentHome); err == nil && info.IsDir() {
		return true
	}
	_, err := exec.LookPath("pi")
	return err == nil || os.Getenv("GENTLE_PI_AGENT_HOME") != "" || os.Getenv("PI_CODING_AGENT_DIR") != ""
}

// sayInstalled tells what works now and what to try first.
func sayInstalled(out io.Writer, p places, withPi bool, on switches) {
	fmt.Fprintln(out, "Done. Agents you open from now on know agent-peace. Try:")
	fmt.Fprintln(out, "  agent-peace checkup --all          what this computer wastes now")
	fmt.Fprintln(out, "  agent-peace choose \"what I need\"   before building or installing something")
	switch {
	case !withPi:
		fmt.Fprintln(out, "pi or Gentle Shell was not found: subagents and heavy commands cannot be held. Everything else works.")
	case !on.All && len(on.Chats) == 0 && len(on.Projects) == 0:
		fmt.Fprintln(out, "It is off and holds nothing: turn it on with agent-peace on (this chat), --project or --all.")
	}
	if dir := filepath.Dir(p.binary); !slices.Contains(filepath.SplitList(os.Getenv("PATH")), dir) {
		fmt.Fprintf(out, "%s is not in your PATH. Add it, or type %s\n", dir, p.binary)
	}
}

// removeFormer uninstalls what is left under the first name, giving back what it
// changed, with the guarantees of uninstall.
func removeFormer(dryRun bool, out, errOut io.Writer) int {
	p := locateAs(former)
	record, err := readRecord(p.record)
	var groups [][]step
	if err == nil {
		groups, err = removal(p, record, out)
	}
	if err != nil {
		fmt.Fprintf(errOut, "agent-peace: nothing was installed: the previous install, named %s, cannot be removed.\n%v\n", p.name, err)
		return 1
	}
	if len(slices.Concat(groups...)) == 0 {
		return 0
	}
	fmt.Fprintf(out, "Removing the previous install, named %s, first.\n", p.name)
	if code := runSteps(groups, dryRun, "agent-peace install", out, errOut); code != 0 {
		return code
	}
	config := filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), p.name, "config.json")
	if _, err := os.Stat(config); err == nil {
		fmt.Fprintf(out, "Your settings in %s are not read any more: move them to %s\n", config, configPath())
	}
	return 0
}

// ours reports a file that is there and was written by agent-peace.
func ours(path string, is func([]byte) bool) bool {
	data, err := os.ReadFile(path)
	return err == nil && is(data)
}

// runSteps applies groups in order and stops after the first that fails.
func runSteps(groups [][]step, dryRun bool, again string, out, errOut io.Writer) int {
	for _, group := range groups {
		if code := carryOut(group, dryRun, out, errOut); code != 0 {
			fmt.Fprintln(errOut, "agent-peace: not finished. Fix the above and run again:", again)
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
	problems := foreign(p.unit, p.isUnit)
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
			settingsSteps = append(settingsSteps, step{fmt.Sprintf("set %s = %s in %s", concurrencyKey, wanted, settings), func() error {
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
		confirm = []step{{"confirm in " + p.record, func() error { return writeAtomic(p.record, final, 0o600) }}}
	}
	unit := strings.ReplaceAll(unitTemplate, "{{PROGRAM}}", strings.ReplaceAll(p.binary, "%", "%%"))
	service := []step{systemctl("daemon-reload"), systemctl("enable", "agent-peace.service"), systemctl("restart", "agent-peace.service")}
	return keep, [][]step{put(p.unit, []byte(unit), 0o644), settingsSteps, confirm, service}, nil
}

func activateEverything(cfg config, out, errOut io.Writer) int {
	p := locate()
	record, err := readRecord(p.record)
	var keep []step
	var change [][]step
	if err == nil && !ours(p.binary, p.isBinary) {
		err = fmt.Errorf("%s is missing; first: agent-peace install", p.binary)
	}
	if err == nil {
		keep, change, err = sharedSteps(p, cfg, record)
	}
	if err != nil {
		fmt.Fprintf(errOut, "agent-peace: nothing was changed.\n%v\n", err)
		return 1
	}
	// On as soon as anything may change, so that `off --all` undoes it all.
	flag := []step{{"turn agent-peace on for everything", func() error { return changeSwitches(func(on *switches) { on.All = true }) }}}
	code := runSteps(append([][]step{keep, flag}, change...), false, "agent-peace on --all (or agent-peace off --all)", out, errOut)
	if code == 0 {
		fmt.Fprintln(out, "agent-peace is on for everything, with the memory ceiling, the CPU weight and max_concurrency. "+
			"New pi sessions pick up max_concurrency. Undo with: agent-peace off --all")
	}
	return code
}

func remove(path string) step {
	return step{"remove " + path, func() error { return os.Remove(path) }}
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
		fmt.Fprintf(out, "%s: you changed %s afterwards; leaving it as it is\n", path, concurrencyKey)
		return nil, nil
	}
	text := "remove " + concurrencyKey + " from " + path
	if before.Had {
		o.set(concurrencyKey, before.Value)
		text = fmt.Sprintf("restore %s = %s in %s", concurrencyKey, before.Value, path)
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
	if ours(p.unit, p.isUnit) {
		// The unit file stays until the service is stopped and the ceiling lifted:
		// a retry looks for it.
		stop = []step{unlessGone(p.product, systemctl("disable", "--now", p.name+".service"), func() error {
			wants := filepath.Join(filepath.Dir(p.unit), "default.target.wants", p.name+".service")
			if err := os.Remove(wants); !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})}
		// Without a manager there is no unit left that could hold a ceiling.
		release = []step{unlessGone(p.product, step{"lift the memory ceiling of the agents", func() error { return releaseCeiling(p.ceiling) }},
			func() error { return forgetLimits(p.ceiling) })}
		unit = []step{remove(p.unit), unlessGone(p.product, systemctl("daemon-reload"), func() error { return nil })}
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
		fmt.Fprintf(errOut, "agent-peace: nothing was changed.\n%v\nThen run again: agent-peace off --all\n", err)
		return 1
	}
	if len(record.Settings) > 0 {
		record.Settings = map[string]previous{}
		groups = append(groups, put(p.record, record.encode(), 0o600))
	}
	// Last: it stays on until everything was given back.
	groups = append(groups, []step{{"turn agent-peace off for everything", func() error {
		return changeSwitches(func(on *switches) { on.All = false })
	}}})
	if code := runSteps(groups, false, "agent-peace off --all", out, errOut); code != 0 {
		return code
	}
	fmt.Fprintln(out, "agent-peace is off for everything.")
	sayStillOn(out, 0, cfg)
	return 0
}

// removal are the steps that take an install away: what it changed is given
// back first, and the program and its record go last.
func removal(p places, record installRecord, out io.Writer) ([][]step, error) {
	groups, err := sharedUndo(p, record, out)
	if err != nil {
		return nil, err
	}
	var off, files, last []step
	// Turned off everywhere before the files go.
	if _, err := os.Stat(p.switches); err == nil {
		off = []step{remove(p.switches)}
	}
	homes := record.AgentHomes
	if !slices.Contains(homes, p.agentHome) {
		homes = append(homes, p.agentHome)
	}
	for _, home := range homes {
		if path := p.extension(home); ours(path, p.isExtension) {
			files = append(files, remove(path))
		}
	}
	if p.product == current {
		files = append(files, skillRemoval()...)
	}
	if ours(p.binary, p.isBinary) {
		last = append(last, remove(p.binary))
	}
	leftovers := append([]string{p.history}, p.counted...)
	for _, pattern := range []string{".agent-peace-*", "failures.json.*"} { // of writes cut short
		found, _ := filepath.Glob(filepath.Join(filepath.Dir(p.record), pattern))
		leftovers = append(leftovers, found...)
	}
	for _, path := range leftovers {
		if _, err := os.Lstat(path); err == nil {
			last = append(last, remove(path))
		}
	}
	if _, err := os.Stat(p.record); err == nil {
		last = append(last, step{"remove " + p.record, func() error {
			err := os.Remove(p.record)
			_ = os.Remove(filepath.Dir(p.record)) // only if empty
			return err
		}})
	}
	// The switch and the extension go right after the settings, before the service
	// steps: if one of those fails, no new chat asks a tool that is half removed.
	// The program and its record stay while anything else is left to undo.
	return append(slices.Insert(groups, 1, off, files), last), nil
}

func uninstall(dryRun bool, out, errOut io.Writer) int {
	p := locate()
	record, err := readRecord(p.record)
	var groups [][]step
	if err == nil {
		groups, err = removal(p, record, out)
	}
	if err != nil {
		fmt.Fprintf(errOut, "agent-peace: nothing was removed.\n%v\nThen run again: agent-peace uninstall\n", err)
		return 1
	}
	if len(slices.Concat(groups...)) == 0 {
		fmt.Fprintln(out, "There was nothing of agent-peace to remove.")
	}
	return runSteps(groups, dryRun, "agent-peace uninstall", out, errOut)
}
