package main

// `agent-peace choose`: before building or installing something, the facts of
// this machine and the questions to answer. It decides nothing, asks nobody and
// writes nothing: whoever builds does the research.

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
)

// candidates are the tools whose version is worth knowing, by what they are for.
// Two tools of different lines do not replace each other.
var candidates = []struct {
	purpose string
	names   []string
}{
	{"Languages and runtimes", []string{"go", "rustc", "gcc", "python3", "node", "bun", "deno", "java"}},
	{"Package managers", []string{"npm", "pnpm", "yarn", "uv", "cargo"}},
	{"Containers", []string{"docker", "podman"}},
	{"Data", []string{"sqlite3", "psql"}},
}

var versionText = regexp.MustCompile(`\d+(\.\d+)+`)

// installedVersions asks each tool for its version, all at once. One that does
// not answer in time has an empty version; one that is not there is missing.
func installedVersions() map[string]string {
	versions := map[string]string{}
	var lock sync.Mutex
	var wait sync.WaitGroup
	for _, group := range candidates {
		for _, name := range group.names {
			program, err := exec.LookPath(name)
			if err != nil {
				continue
			}
			wait.Add(1)
			go func() {
				defer wait.Done()
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				argument := "--version"
				if name == "go" {
					argument = "version"
				}
				cmd := exec.CommandContext(ctx, program, argument)
				cmd.Dir = "/" // a project may ask for another version, or for a download
				cmd.WaitDelay = 100 * time.Millisecond
				said, _ := cmd.Output()
				lock.Lock()
				defer lock.Unlock()
				versions[name] = versionText.FindString(string(said))
			}()
		}
	}
	wait.Wait()
	return versions
}

// projectLanguages are told by the files of the folder.
var projectLanguages = []struct{ file, language string }{
	{"go.mod", "Go"}, {"Cargo.toml", "Rust"}, {"package.json", "JavaScript or TypeScript"},
	{"pyproject.toml", "Python"}, {"requirements.txt", "Python"}, {"pom.xml", "Java"}, {"build.gradle", "Java"},
}

// commonWords say nothing about what is needed, in English or Spanish.
const commonWords = "about after agent also build command create every from have into make need needs program script " +
	"service small some something that their then this tool tools user want when where which with " +
	"algo servidor aplicacion aplicación cada comando como crear cuando desde donde hacer herramienta herramientas necesito para " +
	"pequeña pequeño programa quiero servicio sobre todos todas usar"

func keyWords(text string) []string {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	words = slices.DeleteFunc(words, func(w string) bool { return len(w) < 4 || oneOf(w, commonWords) })
	for i, w := range words {
		// The start is enough: images and image, buscar and busca.
		start := []rune(strings.TrimSuffix(w, "s"))
		words[i] = string(start[:min(len(start), 5)])
	}
	slices.Sort(words)
	return slices.Compact(words)
}

// similar are the commands and skills already here whose name or description
// shares a word with what is needed, the closest first.
func similar(need string) (commands, skills []string) {
	words := keyWords(need)
	type match struct {
		name string
		hits int
	}
	closest := func(found []match, most int) (names []string) {
		slices.SortStableFunc(found, func(a, b match) int {
			return cmp.Or(b.hits-a.hits, strings.Compare(a.name, b.name))
		})
		for _, m := range found {
			if !slices.Contains(names, m.name) && len(names) < most {
				names = append(names, m.name)
			}
		}
		return names
	}
	hits := func(text string) (n int) {
		for _, word := range words {
			if strings.Contains(text, word) {
				n++
			}
		}
		return n
	}
	var found []match
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			if n := hits(strings.ToLower(entry.Name())); n > 0 && !entry.IsDir() {
				found = append(found, match{entry.Name(), n})
			}
		}
	}
	commands = closest(found, 8)
	found = nil
	home, _ := os.UserHomeDir()
	for _, dir := range []string{filepath.Join(home, ".agents"), filepath.Join(home, ".claude"), locate().agentHome} {
		files, _ := filepath.Glob(filepath.Join(dir, "skills/*/SKILL.md"))
		for _, file := range files {
			data, _ := os.ReadFile(file)
			head, _, _ := strings.Cut(strings.TrimPrefix(string(data), "---\n"), "\n---")
			if n := hits(strings.ToLower(head)); n > 0 {
				found = append(found, match{filepath.Base(filepath.Dir(file)), n})
			}
		}
	}
	return commands, closest(found, 6)
}

func decisionsPath() string { return filepath.Join(filepath.Dir(configPath()), "decisions") }

// otherNames are how people call some of the candidates.
var otherNames = map[string]string{"python": "python3", "rust": "rustc", "nodejs": "node", "golang": "go", "postgresql": "psql",
	"sqlite": "sqlite3"}

var versionPair = regexp.MustCompile(`([A-Za-z][A-Za-z0-9_-]*) v?(\d+(?:\.\d+)+)`)

// decisions lists the records of earlier choices. A "Versions:" line tells what
// has changed since.
func decisions(versions map[string]string) (lines []string) {
	files, _ := filepath.Glob(filepath.Join(decisionsPath(), "*.md"))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		title, rest, _ := strings.Cut(string(data), "\n")
		_, used, _ := strings.Cut(rest, "Versions:")
		used, _, _ = strings.Cut(used, "\n")
		var changed []string
		for _, pair := range versionPair.FindAllStringSubmatch(used, -1) {
			name := strings.ToLower(pair[1])
			if known := otherNames[name]; known != "" {
				name = known
			}
			if now := versions[name]; now != "" && now != pair[2] {
				changed = append(changed, fmt.Sprintf("%s %s → %s", pair[1], pair[2], now))
			}
		}
		line := fmt.Sprintf("%s (%s)", strings.TrimSpace(strings.TrimLeft(title, "# ")), filepath.Base(file))
		if len(changed) > 0 {
			line += "; look again, changed since: " + strings.Join(changed, ", ")
		}
		lines = append(lines, line)
	}
	return lines
}

const questions = `Answer these before building or installing, with facts and not by habit:
  1. What must be kept? What the user would miss, in one line.
  2. Where do time and memory really go today? Measure it: agent-peace measure -- COMMAND
  3. What are the alternatives? Always include using nothing new and what is already here.
     A setting of the system comes first (systemd, cgroups), then a program that exists, then a new one.
  4. How often will it run? A slow start matters in a command called hundreds of times a day.
     A program that stays on pays at rest: agent-peace measure --seconds 20 -- COMMAND
  5. Try the same small task with each one, here: agent-peace compare "COMMAND A" "COMMAND B"
  6. What is lost and what can break? Maintenance, licence, what production uses, going back.
A container earns its cost when it isolates or matches production, not to run one program.
Starting points, not answers: https://github.com/Jaed69/agent-peace/blob/main/docs/choosing.md
`

func runChoose(args []string, out, errOut io.Writer) int {
	need := strings.TrimSpace(strings.Join(args, " "))
	if need == "" || strings.HasPrefix(need, "-") {
		fmt.Fprintf(errOut, "agent-peace: wrong usage: say what is needed: agent-peace choose \"resize images\". See: agent-peace help\n")
		return 2
	}
	line := func(format string, values ...any) { fmt.Fprintf(out, format+"\n", values...) }
	cfg := loadConfig(errOut)
	s := measure(newReader(), cfg)
	versions := installedVersions()

	line("What is needed: %s", need)
	line("")
	line("This machine: %s of RAM, %d cores; %s free now", gigabytes(s.totalMB), s.cores, gigabytes(s.effectiveMB))
	if dir, err := os.Getwd(); err == nil {
		for _, known := range projectLanguages {
			if _, err := os.Stat(filepath.Join(dir, known.file)); err == nil {
				line("This folder already uses %s: keep to it unless something measured says otherwise.", known.language)
				break
			}
		}
	}
	for _, group := range candidates {
		var here, missing []string
		for _, name := range group.names {
			switch version, ok := versions[name]; {
			case !ok:
				missing = append(missing, name)
			case version == "":
				here = append(here, name+" (did not say its version)")
			default:
				here = append(here, name+" "+version)
			}
		}
		text := group.purpose + ": " + strings.Join(here, ", ")
		if len(missing) > 0 {
			text += "; " + strings.Join(missing, ", ") + ": not installed"
			if len(here) == 0 {
				text = group.purpose + ": " + strings.Join(missing, ", ") + ": not installed"
			}
		}
		line("%s", text)
	}
	line("")
	commands, skills := similar(need)
	if len(commands)+len(skills) == 0 {
		line("Already here: nothing whose name or description shares a word. Try other words, also in English.")
	} else {
		line("Already here, sharing a word with it (look before building):")
		if len(commands) > 0 {
			line("  commands: %s", strings.Join(commands, ", "))
		}
		if len(skills) > 0 {
			line("  skills: %s", strings.Join(skills, ", "))
		}
	}
	line("")
	if list := readMeasures(); len(list) == 0 {
		line("Nothing measured here yet.")
	} else {
		line("Measured on this machine, latest first:")
		slices.Reverse(list)
		for _, m := range list[:min(len(list), 8)] {
			rest := ""
			if m.Rest != nil {
				rest = "; at rest " + m.Rest.text()
			}
			line("  %s  %s: %s, %s%s", m.Date, m.Name,
				duration(m.Seconds), m.memoryText(), rest)
		}
	}
	if list := decisions(versions); len(list) > 0 {
		line("Decided before, in %s:", decisionsPath())
		for _, text := range list {
			line("  %s", text)
		}
	}
	line("")
	fmt.Fprint(out, questions)
	line("Then tell the user the choice and why in two or three lines, and keep it as a short file in")
	line("%s: a title, the date, what was compared with its numbers,", decisionsPath())
	line("what is lost, and a line such as \"Versions: go 1.27.5, node 26.15.1\", so it is looked at again when they change.")
	return 0
}
