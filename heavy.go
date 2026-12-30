package main

// Which commands are heavy (full test suites and builds). The command is split
// as a shell would, so that text which only mentions one does not count.

import (
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
)

type jobKind int

const (
	notHeavy jobKind = iota
	plainJob
	dockerJob // started through the docker client
)

// heavyCommand classifies a command line as typed in a shell.
func heavyCommand(text string, extra []*regexp.Regexp) jobKind {
	return classifyText(text, extra, 0)
}

func classifyText(text string, extra []*regexp.Regexp, depth int) jobKind {
	for _, words := range splitCommands(text) {
		if kind := classify(words, extra, true, depth); kind != notHeavy {
			return kind
		}
	}
	return notHeavy
}

// splitCommands returns the words of every simple command the shell would run:
// quoted text stays one word; comments, heredoc bodies, redirections and `case`
// labels vanish.
func splitCommands(text string) [][]string {
	p := shellParser{s: text}
	p.scan(false)
	return p.commands
}

type shellParser struct {
	s        string
	i        int
	commands [][]string
}

type heredoc struct {
	end       string
	stripTabs bool
}

// scan parses until the end or, inside $(...), until the closing parenthesis.
func (p *shellParser) scan(inSubstitution bool) {
	var (
		words    []string
		word     strings.Builder
		hasWord  bool
		skipNext bool // the next word is the target of a redirection
		pending  []heredoc
		depth    int
		cases    int  // open `case` statements
		pattern  bool // reading the labels of a branch, up to its ")"
	)
	add := func(text string) { word.WriteString(text); hasWord = true }
	endWord := func() {
		if hasWord && !skipNext {
			if text := word.String(); text == "esac" && len(words) == 0 && cases > 0 {
				cases, pattern = cases-1, false
			} else {
				words = append(words, text)
				if head := dropPrefixWords(words); text == "in" && len(head) > 2 && head[0] == "case" {
					words, cases, pattern = nil, cases+1, true
				}
			}
		}
		if hasWord {
			skipNext = false
		}
		word.Reset()
		hasWord = false
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			p.commands = append(p.commands, words)
			words = nil
		}
		skipNext = false
	}
	defer endCommand()

	for p.i < len(p.s) {
		c, rest := p.s[p.i], p.s[p.i:]
		switch {
		case pattern && (c == '(' || c == '|'):
			endWord()
			p.i++
		case pattern && c == ')':
			if endWord(); pattern { // not the ")" after an `esac`
				words, pattern = nil, false
				p.i++
			}
		case cases > 0 && (strings.HasPrefix(rest, ";;") || strings.HasPrefix(rest, ";&")):
			endCommand()
			p.i += 2
			if strings.HasPrefix(p.s[p.i:], "&") { // ;;&
				p.i++
			}
			pattern = true
		case c == '\\':
			if !strings.HasPrefix(rest, "\\\n") && len(rest) > 1 {
				add(rest[1:2])
			}
			p.i += 2
		case c == '\'':
			body, _, _ := strings.Cut(rest[1:], "'")
			add(body)
			p.i += len(body) + 2
		case c == '"':
			p.i++
			add(p.doubleQuoted())
		case strings.HasPrefix(rest, "$(("):
			end := strings.Index(rest, "))")
			if end < 0 {
				end = len(rest) - 2
			}
			add("0")
			p.i += end + 2
		case strings.HasPrefix(rest, "$("):
			p.substitution()
			add("$()")
		case c == '`':
			p.backticks()
			add("``")
		case c == '#' && !hasWord:
			end := strings.IndexByte(rest, '\n')
			if end < 0 {
				end = len(rest)
			}
			p.i += end
		case c == '\n':
			endCommand()
			p.i++
			p.skipHeredocs(pending)
			pending = nil
		case c == ' ' || c == '\t' || c == '\r':
			endWord()
			p.i++
		case strings.HasPrefix(rest, "<<") && !strings.HasPrefix(rest, "<<<"):
			endWord()
			pending = append(pending, p.heredocStart())
		case c == '<' || c == '>' || strings.HasPrefix(rest, "&>"):
			if isNumber(word.String()) { // the 2 of 2>&1
				word.Reset()
				hasWord = false
			}
			endWord()
			for p.i < len(p.s) && strings.IndexByte("<>&|", p.s[p.i]) >= 0 {
				p.i++
			}
			skipNext = true
		case c == ';' || c == '&' || c == '|':
			endCommand()
			p.i++
		case c == '(':
			endCommand()
			depth++
			p.i++
		case c == ')':
			if inSubstitution && depth == 0 {
				return
			}
			endCommand()
			depth--
			p.i++
		default:
			add(p.s[p.i : p.i+1])
			p.i++
		}
	}
}

func isNumber(s string) bool { return s != "" && strings.Trim(s, "0123456789") == "" }

// substitution parses the $(...) at the current position: it runs too.
func (p *shellParser) substitution() {
	p.i += 2
	p.scan(true)
	p.i++
}

func (p *shellParser) backticks() {
	body, _, _ := strings.Cut(p.s[p.i+1:], "`")
	p.commands = append(p.commands, splitCommands(body)...)
	p.i += len(body) + 2
}

func (p *shellParser) doubleQuoted() string {
	var text strings.Builder
	for p.i < len(p.s) {
		switch {
		case p.s[p.i] == '"':
			p.i++
			return text.String()
		case p.s[p.i] == '\\' && p.i+1 < len(p.s):
			text.WriteByte(p.s[p.i+1])
			p.i += 2
		case strings.HasPrefix(p.s[p.i:], "$("):
			p.substitution()
		case p.s[p.i] == '`':
			p.backticks()
		default:
			text.WriteByte(p.s[p.i])
			p.i++
		}
	}
	return text.String()
}

func (p *shellParser) heredocStart() heredoc {
	var doc heredoc
	p.i += 2
	if p.i < len(p.s) && p.s[p.i] == '-' {
		doc.stripTabs = true
		p.i++
	}
	for p.i < len(p.s) && (p.s[p.i] == ' ' || p.s[p.i] == '\t') {
		p.i++
	}
	for p.i < len(p.s) && !strings.ContainsRune(" \t\n;&|()<>", rune(p.s[p.i])) {
		if !strings.ContainsRune(`'"\`, rune(p.s[p.i])) {
			doc.end += p.s[p.i : p.i+1]
		}
		p.i++
	}
	return doc
}

func (p *shellParser) skipHeredocs(pending []heredoc) {
	for _, doc := range pending {
		for p.i < len(p.s) {
			line, _, _ := strings.Cut(p.s[p.i:], "\n")
			p.i += len(line) + 1
			if doc.stripTabs {
				line = strings.TrimLeft(line, "\t")
			}
			if line == doc.end {
				break
			}
		}
	}
}

// wrapper is a program that runs the command given after its own arguments.
type wrapper struct {
	subcommands string // only these subcommands wrap, e.g. `uv run`
	values      string // options that take a value
	positionals int    // arguments before the command, e.g. timeout's duration
}

var wrappers = map[string]wrapper{
	"env":             {values: "-u --unset -C --chdir"},
	"timeout":         {values: "-s --signal -k --kill-after", positionals: 1},
	"nice":            {values: "-n --adjustment"},
	"ionice":          {values: "-c -n -p --class --classdata"},
	"stdbuf":          {values: "-i -o -e"},
	"sudo":            {values: "-u -g -C -h -p -r -t -U --user --group"},
	"nohup":           {},
	"setsid":          {},
	"time":            {},
	"command":         {},
	"exec":            {},
	"xvfb-run":        {values: "-n -s -e -f -p --server-num --server-args --error-file --auth-file"},
	"chrt":            {positionals: 1},
	"taskset":         {positionals: 1},
	"flock":           {values: "-w --timeout -E", positionals: 1},
	"systemd-inhibit": {values: "--what --who --why --mode"},
	"systemd-run":     {values: "-p --property -u --unit --slice -E --setenv --description --working-directory"},
	"npx":             {values: "-p --package"},
	"bunx":            {},
	"uvx":             {values: "--with --with-editable --from --python -p --index --index-url"},
	"uv":              {subcommands: "run", values: "--with --python -p --project --directory --extra --group --env-file"},
	"poetry":          {subcommands: "run"},
	"pipenv":          {subcommands: "run"},
	"bundle":          {subcommands: "exec"},
	"npm":             {subcommands: "exec"},
	"pnpm":            {subcommands: "exec dlx", values: "-C --dir --filter -F"},
	"yarn":            {subcommands: "exec dlx", values: "--cwd"},
	"bun":             {subcommands: "x", values: "--cwd"},
}

var (
	assignment  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*\+?=`)
	pythonName  = regexp.MustCompile(`^python(\d+(\.\d+)?)?$`)
	shellNames  = []string{"bash", "sh", "zsh", "dash", "fish", "ksh"}
	keywords    = []string{"if", "then", "else", "elif", "do", "while", "until", "!", "{", "}"}
	testService = []string{"pruebas", "test", "tests"}
)

// nodeValues are the options of node that take a value.
const nodeValues = "-r --require --import --loader -C --conditions --test-name-pattern --test-skip-pattern --test-reporter " +
	"--test-reporter-destination --test-concurrency --test-timeout --test-shard"

func oneOf(word, list string) bool { return slices.Contains(strings.Fields(list), word) }

// skipOptions drops leading options, with the value of those that take one.
func skipOptions(args []string, values string) []string {
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		skip := 1
		if args[0] == "--" {
			return args[1:]
		}
		if oneOf(args[0], values) {
			skip = 2
		}
		args = args[min(skip, len(args)):]
	}
	return args
}

// programName is the command a path stands for: npm-cli.js is npm.
func programName(file string) string {
	name := path.Base(file)
	switch name {
	case "cli.js", "cli.cjs", "cli.mjs", "index.js":
		if strings.Contains(file, "@playwright/test") {
			return "playwright"
		}
		name = path.Base(path.Dir(file))
	case "gradlew":
		return "gradle"
	case "mvnw":
		return "mvn"
	case "gmake":
		return "make"
	}
	for _, suffix := range []string{".js", ".cjs", ".mjs", ".py"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return strings.TrimSuffix(name, "-cli")
}

func dropPrefixWords(words []string) []string {
	for len(words) > 0 && (assignment.MatchString(words[0]) || slices.Contains(keywords, words[0])) {
		words = words[1:]
	}
	return words
}

// normalise strips wrappers and interpreters: words[0] ends up being the program.
func normalise(words []string) []string {
	for {
		words = dropPrefixWords(words)
		if len(words) == 0 {
			return nil
		}
		name, args := programName(words[0]), words[1:]
		if w, ok := wrappers[name]; ok {
			inner := skipOptions(args, w.values)
			// `command -v x` only says where x is.
			if name == "command" && slices.ContainsFunc(args[:len(args)-len(inner)], func(a string) bool {
				return strings.ContainsAny(a, "vV")
			}) {
				return nil
			}
			if w.subcommands != "" {
				if len(inner) == 0 || !oneOf(inner[0], w.subcommands) {
					return append([]string{name}, args...)
				}
				inner = skipOptions(inner[1:], w.values)
			}
			words = inner[min(w.positionals, len(inner)):]
			continue
		}
		switch {
		case pythonName.MatchString(name):
			words = pythonTarget(args)
		case name == "node" || name == "nodejs":
			words = skipOptions(args, nodeValues)
			options := args[:len(args)-len(words)]
			if slices.ContainsFunc(options, func(a string) bool { return oneOf(a, "-e -p --eval --print") }) {
				return nil
			}
			if slices.Contains(options, "--test") {
				return append([]string{"node"}, args...)
			}
		case name == "java":
			words = javaTarget(args)
		default:
			return append([]string{name}, args...)
		}
	}
}

func pythonTarget(args []string) []string {
	for len(args) > 0 {
		switch {
		case args[0] == "-m":
			return args[1:]
		case strings.HasPrefix(args[0], "-m"):
			return append([]string{args[0][2:]}, args[1:]...)
		case args[0] == "-c":
			return nil // code given as text
		case args[0] == "-W" || args[0] == "-X":
			args = args[min(2, len(args)):]
		case strings.HasPrefix(args[0], "-"):
			args = args[1:]
		default:
			return args
		}
	}
	return nil
}

func javaTarget(args []string) []string {
	for i, arg := range args {
		switch arg {
		case "org.gradle.wrapper.GradleWrapperMain":
			return append([]string{"gradle"}, args[i+1:]...)
		case "org.codehaus.plexus.classworlds.launcher.Launcher":
			return append([]string{"mvn"}, args[i+1:]...)
		}
	}
	return nil
}

// classify judges one simple command, typed or running. Running shells are never
// jobs (their children are); typed ones are looked into with followShells.
func classify(words []string, extra []*regexp.Regexp, followShells bool, depth int) jobKind {
	typed := dropPrefixWords(words)
	words = normalise(words)
	if len(words) == 0 || depth > 5 {
		return notHeavy
	}
	name, args := words[0], words[1:]
	// A typed `measure` or `compare` is as heavy as what it runs. A running one is
	// not: its children are the jobs.
	if name == "agent-peace" {
		if followShells {
			for _, inner := range evaluated(words) {
				if kind := classify(inner, extra, true, depth+1); kind != notHeavy {
					return kind
				}
			}
		}
		return notHeavy
	}
	if asksForHelp(name, args) {
		return notHeavy
	}
	if slices.Contains(shellNames, name) || name == "eval" {
		if script, ok := shellScript(words); ok && followShells {
			return classifyText(script, extra, depth+1)
		}
		return notHeavy
	}
	switch name {
	case "docker":
		return dockerCommand(args, extra, followShells, depth)
	case "docker-compose":
		if len(args) > 0 && args[0] == "compose" {
			args = args[1:]
		}
		return composeCommand(args, extra, followShells, depth)
	case "docker-buildx":
		if len(args) > 0 && args[0] == "buildx" {
			args = args[1:]
		}
		if args = skipOptions(args, "--builder"); len(args) > 0 && oneOf(args[0], "build bake") {
			return dockerJob
		}
	}
	if isHeavyProgram(name, args, extra, followShells, depth) {
		return plainJob
	}
	for _, line := range []string{strings.Join(words, " "), strings.Join(append([]string{path.Base(typed[0])}, typed[1:]...), " ")} {
		if slices.ContainsFunc(extra, func(e *regexp.Regexp) bool { return e.MatchString(line) }) {
			return plainJob
		}
	}
	return notHeavy
}

// shellScript is the text a shell command runs: `eval` or `-c "text"`. A script
// file is not read.
func shellScript(words []string) (string, bool) {
	if len(words) == 0 {
		return "", false
	}
	name, args := words[0], words[1:]
	if name == "eval" {
		return strings.Join(args, " "), true
	}
	if !slices.Contains(shellNames, name) {
		return "", false
	}
	for i, arg := range args {
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") && strings.Contains(arg, "c") {
			if script := skipOptions(args[i+1:], ""); len(script) > 0 {
				return script[0], true
			}
		}
	}
	return "", false
}

// asksForHelp: the program only prints how to use it.
func asksForHelp(name string, args []string) bool {
	for _, arg := range args {
		switch {
		case arg == "--":
			return false
		case arg == "--help":
			return true
		// Elsewhere -h means something else, e.g. the host name of `docker run`.
		case arg == "-h" && oneOf(name, "cargo npm pnpm yarn bun playwright mvn gradle"):
			return true
		}
	}
	return false
}

func isHeavyProgram(name string, args []string, extra []*regexp.Regexp, followShells bool, depth int) bool {
	first := func(values string) string {
		if rest := skipOptions(args, values); len(rest) > 0 {
			return rest[0]
		}
		return ""
	}
	switch name {
	case "pytest", "py.test":
		return heavyPytest(args)
	case "cargo":
		if len(args) > 0 && strings.HasPrefix(args[0], "+") {
			args = args[1:]
		}
		return !slices.Contains(args, "--list") && oneOf(first("--config -Z --color --manifest-path"), "build test b t check c clippy bench install nextest")
	case "go":
		rest := skipOptions(args, "-C")
		return len(rest) > 0 && rest[0] == "test" && heavyGoTest(rest[1:])
	case "vitest", "jest":
		return heavyScriptTests(args)
	case "node": // only `node --test` gets here
		files := skipOptions(args, nodeValues)
		return !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--test-name-pattern") }) &&
			(len(files) != 1 || strings.Contains(files[0], "*"))
	case "next", "vite", "nuxt", "astro":
		return first("") == "build"
	case "make":
		return heavyMake(args)
	case "ffmpeg":
		return heavyFfmpeg(args)
	case "whisper", "whisperx":
		return len(args) > 0
	case "playwright":
		return first("") == "test"
	case "npm", "pnpm", "yarn", "bun":
		values := map[string]string{"npm": "--prefix -C --workspace -w", "pnpm": "-C --dir --filter -F",
			"yarn": "--cwd", "bun": "--cwd"}[name]
		rest := skipOptions(args, values)
		if name == "yarn" && len(rest) > 1 && rest[0] == "workspace" {
			rest = skipOptions(rest[2:], values)
		}
		if len(rest) > 0 && oneOf(rest[0], "run run-script") {
			rest = skipOptions(rest[1:], values)
		}
		if len(rest) > 0 && oneOf(rest[0], "playwright vitest jest next vite nuxt astro") {
			return classify(rest, extra, followShells, depth+1) != notHeavy
		}
		return len(rest) > 0 && (oneOf(rest[0], "build test") ||
			strings.HasPrefix(rest[0], "test:") || strings.HasPrefix(rest[0], "build:"))
	case "mvn":
		return slices.ContainsFunc(positionals(args, "-f --file -pl --projects -P -s --settings -T --threads"),
			func(goal string) bool {
				return oneOf(goal, "compile test-compile test package integration-test verify install deploy")
			})
	case "gradle":
		return slices.ContainsFunc(positionals(args, "-p --project-dir -x --exclude-task -b -c -g -I --init-script"),
			func(task string) bool {
				task = task[strings.LastIndex(task, ":")+1:]
				return oneOf(task, "build test check") || strings.HasPrefix(task, "assemble") || strings.HasPrefix(task, "bundle")
			})
	}
	return false
}

func positionals(args []string, values string) []string {
	var found []string
	for args = skipOptions(args, values); len(args) > 0; args = skipOptions(args[1:], values) {
		found = append(found, args[0])
	}
	return found
}

// heavyGoTest: several packages (a pattern with ...), or all the tests of one, if it is the
// folder itself (often the whole project) or they run with the race detector.
func heavyGoTest(args []string) bool {
	race, selected := false, false
	var packages []string
	for i := 0; i < len(args) && args[i] != "-args" && args[i] != "--args"; i++ {
		if !strings.HasPrefix(args[i], "-") {
			packages = append(packages, args[i])
			continue
		}
		name, _, attached := strings.Cut(strings.TrimLeft(args[i], "-"), "=")
		race = race || name == "race"
		selected = selected || oneOf(name, "run list bench fuzz")
		if !attached && oneOf(name, "run list bench fuzz skip count timeout p cpu parallel tags o exec vet mod modfile benchtime "+
			"fuzztime shuffle coverprofile covermode coverpkg cpuprofile memprofile outputdir ldflags gcflags asmflags overlay") {
			i++
		}
	}
	if slices.ContainsFunc(packages, func(p string) bool { return strings.HasSuffix(p, "...") }) {
		return true
	}
	return !selected && (race || len(packages) == 0 || slices.Contains(packages, "."))
}

// heavyScriptTests: the whole suite of vitest or jest, not some files or names.
func heavyScriptTests(args []string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(arg, "=")
		if oneOf(name, "-t --testNamePattern --listTests --findRelatedTests --testPathPattern --testPathPatterns --onlyChanged -o --changed --version -v -h --showConfig --init") {
			return false
		}
	}
	files := positionals(args, "-c --config -r --root --rootDir --dir --project --projects --selectProjects --reporter --reporters "+
		"--outputFile --environment --env --pool --maxWorkers -w --minWorkers --mode --shard --testTimeout --exclude")
	if len(files) > 0 && oneOf(files[0], "run watch dev bench") {
		files = files[1:]
	}
	return len(files) == 0
}

// heavyMake: the default target, or one that by its name builds or tests everything.
func heavyMake(args []string) bool {
	var targets []string
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case oneOf(arg, "-n --just-print --dry-run --recon -q --question -t --touch -p --print-data-base -v --version -h"):
			return false
		case oneOf(arg, "-C --directory -f --file --makefile -I --include-dir -o --old-file -W --what-if"):
			i++
		case strings.HasPrefix(arg, "-"), assignment.MatchString(arg), isNumber(arg): // the 8 of -j 8
		default:
			targets = append(targets, arg)
		}
	}
	return len(targets) == 0 || slices.ContainsFunc(targets, func(target string) bool {
		return oneOf(target, "all build test tests check ci")
	})
}

// heavyFfmpeg: it encodes video. Copying streams, audio alone, pictures or only looking is light.
func heavyFfmpeg(args []string) bool {
	input := slices.Index(args, "-i")
	if input < 0 || input+2 >= len(args) { // nothing after the input: it only describes it
		return false
	}
	if output := path.Ext(args[len(args)-1]); output != "" && oneOf(output, ".png .jpg .jpeg .webp .wav .mp3 .m4a .flac .ogg .opus") {
		return false
	}
	for i, arg := range args[:len(args)-1] {
		if arg == "-vn" || arg == "-c" && args[i+1] == "copy" || oneOf(arg, "-codec -c:v -codec:v -vcodec") && args[i+1] == "copy" ||
			oneOf(arg, "-frames:v -vframes") && args[i+1] == "1" {
			return false
		}
	}
	return true
}

// heavyPytest: in parallel, or the whole suite (no path and no -k).
func heavyPytest(args []string) bool {
	parallel, selected := false, false
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case strings.HasPrefix(arg, "--"):
			name, _, attached := strings.Cut(arg, "=")
			if oneOf(name, "--version --help --collect-only --co --fixtures --markers") {
				return false
			}
			parallel = parallel || name == "--numprocesses"
			if !attached && oneOf(name, "--numprocesses --maxfail --tb --rootdir --confcutdir --junitxml --junit-xml "+
				"--cov --cov-report --cov-config --ignore --ignore-glob --deselect --log-level --log-cli-level "+
				"--log-file --durations --timeout --dist --color --basetemp --capture --import-mode --override-ini --maxprocesses") {
				i++
			}
		case strings.HasPrefix(arg, "-") && len(arg) > 1:
			// A cluster such as -xvk: the letters before the first one with a value are flags.
			for j := 1; j < len(arg); j++ {
				if arg[j] == 'h' {
					return false
				}
				if strings.IndexByte("kmncpoWr", arg[j]) >= 0 {
					parallel = parallel || arg[j] == 'n'
					selected = selected || arg[j] == 'k'
					if j == len(arg)-1 {
						i++
					}
					break
				}
			}
		default:
			selected = true
		}
	}
	return parallel || !selected
}

func dockerCommand(args []string, extra []*regexp.Regexp, followShells bool, depth int) jobKind {
	args = skipOptions(args, "-H --host -c --context --config -l --log-level")
	if len(args) == 0 {
		return notHeavy
	}
	switch sub, rest := args[0], args[1:]; sub {
	case "compose":
		return composeCommand(rest, extra, followShells, depth)
	case "build":
		return dockerJob
	case "buildx", "builder", "image":
		if rest = skipOptions(rest, "--builder"); len(rest) > 0 && oneOf(rest[0], "build bake") {
			return dockerJob
		}
	case "container":
		if len(rest) > 0 && oneOf(rest[0], "run exec") {
			return dockerCommand(rest, extra, followShells, depth+1)
		}
	case "run":
		if classify(imageCommand(rest), extra, followShells, depth+1) != notHeavy {
			return dockerJob
		}
	case "exec":
		rest = skipOptions(rest, "-e --env -u --user -w --workdir --detach-keys --env-file")
		if len(rest) > 1 && classify(rest[1:], extra, followShells, depth+1) != notHeavy {
			return dockerJob
		}
	}
	return notHeavy
}

const runOptionsWithValue = "-e --env --env-file -v --volume --mount -p --publish --expose -u --user -w --workdir " +
	"--name --network --net --ip --dns --add-host --link --entrypoint -m --memory --memory-swap --cpus -c --cpu-shares " +
	"--cpuset-cpus -l --label -h --hostname --platform --pull --restart --device --gpus --shm-size --tmpfs --ulimit " +
	"--cap-add --cap-drop --security-opt --group-add --pid --ipc --userns --runtime --isolation --sysctl --log-driver " +
	"--log-opt --stop-signal --stop-timeout --health-cmd --volumes-from --cidfile --cgroup-parent -a --attach"

// imageCommand is what `docker run` will execute: the words after the image.
func imageCommand(args []string) []string {
	entrypoint := ""
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		option, value, attached := strings.Cut(args[0], "=")
		args = args[1:]
		if !attached && oneOf(option, runOptionsWithValue) && len(args) > 0 {
			value, args = args[0], args[1:]
		}
		if option == "--entrypoint" {
			entrypoint = value
		}
	}
	if len(args) == 0 {
		return nil
	}
	if entrypoint != "" {
		return append([]string{entrypoint}, args[1:]...)
	}
	return args[1:]
}

func composeCommand(args []string, extra []*regexp.Regexp, followShells bool, depth int) jobKind {
	args = skipOptions(args, "-f --file -p --project-name --project-directory --profile --env-file --ansi --progress --parallel")
	if len(args) == 0 {
		return notHeavy
	}
	switch sub, rest := args[0], args[1:]; sub {
	case "build":
		return dockerJob
	case "up":
		if slices.Contains(rest, "--build") {
			return dockerJob
		}
	case "run", "exec":
		rest = skipOptions(rest, "-e --env -v --volume -p --publish -u --user -w --workdir --name --entrypoint "+
			"-l --label --env-from-file --cap-add --cap-drop --pull --scale --index")
		if len(rest) == 0 {
			return notHeavy
		}
		if sub == "run" && slices.Contains(testService, rest[0]) {
			return dockerJob
		}
		if classify(rest[1:], extra, followShells, depth+1) != notHeavy {
			return dockerJob
		}
	}
	return notHeavy
}

// A job that has run longer than this no longer keeps others waiting.
const (
	jobSeconds     = 30 * 60
	stayingSeconds = 5 * 60 // for those that do not end by themselves
)

// staysOn reports a command that does not end by itself: a watch mode, a test
// UI or `compose up` in the foreground.
func staysOn(argv []string) bool {
	for _, arg := range argv {
		option, value, _ := strings.Cut(arg, "=")
		if oneOf(option, "--watch --watchAll --continuous --looponfail --ui") && value != "false" && value != "0" ||
			strings.HasSuffix(arg, ":watch") {
			return true
		}
	}
	words := normalise(argv)
	if len(words) == 0 {
		return false
	}
	switch name, args := words[0], words[1:]; name {
	case "pytest":
		return slices.Contains(args, "-f")
	case "gradle":
		return slices.Contains(args, "-t")
	case "docker", "docker-compose":
		up := slices.Index(args, "up")
		return up >= 0 && !slices.ContainsFunc(args[up+1:], func(a string) bool { return oneOf(a, "-d --detach --wait") })
	}
	return false
}

// argvOf is the command line of a running process, word by word.
func (r *reader) argvOf(pid int) []string {
	argv := r.argv(pid)
	// Programs that rewrite their title (npm) leave one string with spaces.
	if len(argv) == 1 && strings.Contains(argv[0], " ") {
		return strings.Fields(argv[0])
	}
	return argv
}

// inEngine reports a process of the container engine: its children are in a container.
func inEngine(p *process) bool {
	return strings.HasPrefix(p.comm, "containerd-shim") || p.comm == "dockerd" || p.comm == "buildkitd"
}

// heavyGroups are the running heavy jobs: on the host, docker clients, and the
// work seen inside containers. Each list is in the order they started.
type heavyGroups struct{ host, clients, contained []*process }

// jobs returns one process for each job. `docker compose run` shows up twice,
// the client and the work inside the container; they cannot be paired, so the
// larger group counts.
func (g heavyGroups) jobs() []*process {
	if len(g.contained) > len(g.clients) {
		return append(slices.Clone(g.host), g.contained...)
	}
	return append(slices.Clone(g.host), g.clients...)
}

func (r *reader) heavyGroups(table processTable, cfg config) (groups heavyGroups) {
	kinds := map[int]jobKind{}
	now := r.now()
	for pid, p := range table {
		if pid == os.Getpid() {
			continue
		}
		argv := r.argvOf(pid)
		kind := classify(argv, cfg.ExtraHeavy, false, 0)
		if kind == notHeavy {
			continue
		}
		limit := jobSeconds
		if staysOn(argv) {
			limit = stayingSeconds
		}
		if now-float64(p.start)/ticksPerSecond <= float64(limit) {
			kinds[pid] = kind
		}
	}
	isJob := func(p *process) bool { return kinds[p.pid] != notHeavy }
	for pid := range kinds {
		p := table[pid]
		switch {
		case table.hasAncestor(p, isJob): // one job per process tree
		case table.hasAncestor(p, inEngine):
			groups.contained = append(groups.contained, p)
		case kinds[pid] == dockerJob:
			groups.clients = append(groups.clients, p)
		default:
			groups.host = append(groups.host, p)
		}
	}
	for _, list := range [][]*process{groups.host, groups.clients, groups.contained} {
		slices.SortFunc(list, byStart)
	}
	return groups
}

// heavyJobs returns one process for each heavy job running on the machine,
// containers included.
func (r *reader) heavyJobs(table processTable, cfg config) []*process {
	return r.heavyGroups(table, cfg).jobs()
}
