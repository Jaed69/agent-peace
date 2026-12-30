package main

// Heavy commands take turns.

import (
	"path/filepath"
	"slices"
	"testing"
)

var heavyCommands = []string{
	"pytest",
	"pytest -q -x",
	"pytest -n 4 tests/unit",
	"pytest -nauto tests/test_a.py",
	"pytest --numprocesses=2 -k one",
	"pytest -m slow",
	"python3 -m pytest",
	".venv/bin/pytest -q",
	"cd api && uv run pytest -q 2>&1 | tail -20",
	"FOO=1 timeout 600 pytest > out.log",
	"pytest >out.log 2>&1",
	"docker compose run --rm pruebas",
	"docker compose -f a.yml -p x run -T --rm -e A=1 tests",
	"docker-compose run test pytest tests/x.py",
	"docker compose run --rm web pytest",
	"docker exec -it api pytest -n auto",
	"docker build -t x .",
	"docker buildx build .",
	"docker --context x compose build api",
	"docker compose up -d --build",
	"cargo build --release",
	"cargo +nightly test",
	"go test ./...",
	"go test -race ./...",
	"npm test",
	"npm run build",
	"pnpm build",
	"pnpm --filter web run test",
	"yarn workspace web build",
	"bun run build",
	"npm --prefix web run build",
	"npx playwright test",
	"pnpm exec playwright test e2e/a.spec.ts",
	"playwright test",
	"mvn -q clean package",
	"./mvnw verify",
	"gradle build",
	"./gradlew :app:assembleDebug",
	"echo start; cargo build",
	"bash -lc 'cd x && cargo test'",
	"echo $(pytest -q)",
	"x=`npm test`",
	"if true; then npm run build; fi",
	"cargo \\\n  build",
	"(cd x && go test ./...)",
	"cat <<EOF > notes\nhello\nEOF\nnpm test",
	"sudo -u ci nice -n 10 cargo build",
	"env -u X CI=1 xvfb-run -a npm test",
	"uvx pytest",
	"uvx --with pytest-xdist pytest -n 4",
	"cargo t",
	"cargo +nightly b --release",
	"npm run test:unit",
	"pnpm run test:e2e",
	"yarn test:unit",
	"npm test -- --help",
	"command pytest",
	"docker run --rm -v /src:/app -w /app python:3.12 pytest",
	"docker container run rust:1 cargo test",
	"docker run --rm img sh -c 'npm test'",
	"docker run --entrypoint pytest img -n 4",
	"case $1 in a) cargo build;; esac",
	"case x in\n  a|b) ls;;\n  *) npm test\nesac",
	"case x in (a) ls ;& b) go test ./... ;; esac && echo ok",
	`go test .`,
	`go test -p 2 -count=1 .`,
	`cd svc && go test -v`,
	`go test ./internal/... -count=1`,
	`go test -race ./internal/bot`,
	`go -C api test`,
	`npx vitest run`,
	`./node_modules/.bin/vitest run --reporter dot`,
	`pnpm exec jest`,
	`node node_modules/jest/bin/jest.js --ci`,
	`node --test`,
	`node --experimental-strip-types --test "tests/*.test.ts"`,
	`make`,
	`make -j 8`,
	`make -C api test`,
	`make CI=1 build`,
	`gmake check`,
	`node --test --test-concurrency 1`,
	`node --test --test-skip-pattern slow`,
	`ffmpeg -i a.mp4 -c:v libx264 -c:a copy b.mp4`,
	`systemd-inhibit --what=sleep:idle pytest -q`,
	`systemd-inhibit --what sleep npm test`,
	`npm run build:prod`,
	`npx vite build`,
	`npx next build`,
	`pnpm astro build`,
	`cargo check`,
	`cargo clippy --all-targets`,
	`cargo nextest run`,
	`ffmpeg -y -i a.mp4 -vf scale=1280:-2 b.mp4`,
	`whisper talk.mp3 --model small`,
	`uvx whisperx a.wav`,
	`agent-peace measure -- cargo build`,
	`agent-peace measure --runs 2 --name x --json -- go test ./...`,
	`~/.local/bin/agent-peace measure -- sh -c 'npm test'`,
	`agent-peace compare "ls" "cargo build"`,
	`agent-peace compare --runs 2 "cd x && npm test" "ls" --json`,
	`timeout 900 agent-peace compare "docker build ." "ls"`,
}

var lightCommands = []string{
	"ls -la",
	"pytest tests/test_a.py",
	"pytest -q tests/unit/test_x.py::test_y",
	"pytest -k login",
	"pytest -xk login",
	"pytest --tb short tests/a.py",
	"pytest --version",
	"pip install pytest",
	"echo pytest -n 4",
	"echo 'cargo build'",
	`echo "run; npm test"`,
	"grep -rn 'docker build' .",
	"rg 'go test ./...' src",
	"git commit -m 'cargo build fixed; npm run build'",
	"git commit -m \"$(cat <<'EOF'\nfix\n\ncargo build\nnpm test\nEOF\n)\"",
	"cat <<'EOF' > run.sh\npytest -n 8\ndocker build .\nEOF",
	"cat <<-EOF\n\tcargo build\n\tEOF\ntrue",
	"true # then cargo build",
	"# npm test\nls",
	"docker compose run --rm web python manage.py shell",
	"docker compose up -d",
	"docker ps",
	"docker compose logs tests",
	"cargo fmt",
	"go test ./pkg/auth",
	"npm install",
	"npm run lint",
	"npm run build-docs",
	"playwright codegen",
	"mvn --version",
	"gradle tasks",
	"cat build/test",
	"ssh host 'cargo build'",
	"bash scripts/test.sh",
	"man pytest",
	"uvx ruff check",
	"cargo tree",
	"cargo test -h",
	"npm run testing",
	"docker run --name pytest postgres:17",
	"docker run -v /data:/pytest img ls",
	"docker run --rm img grep pytest setup.cfg",
	"command -v cargo && cargo --version",
	"type pytest; which npm",
	"case $x in cargo) echo build;; esac",
	"case $x in\n  *build*|go\\ test) echo $x ;;\nesac",
	`go test -run TestLogin .`,
	`go test -run=TestLogin ./auth`,
	`go test -race -run TestLogin ./auth`,
	`go test -list . .`,
	`go version`,
	`go vet ./...`,
	`npx vitest run src/a.test.ts`,
	`npx vitest -t login`,
	`npx vitest list`,
	`npx jest src/a.test.js`,
	`npx jest --listTests`,
	`node --test a.test.js`,
	`node --test --test-name-pattern=login`,
	`node server.js --test`,
	`make lint`,
	`make -n test`,
	`make --version`,
	`make clean`,
	`systemd-inhibit --list`,
	`npx vite`,
	`npx next dev`,
	`cargo run`,
	`ffmpeg -version`,
	`ffmpeg -i a.mp4`,
	`ffmpeg -i a.mp4 -c copy b.mkv`,
	`ffmpeg -i a.mp4 -frames:v 1 a.png`,
	`ffmpeg -i a.mp4 -vn -c:a pcm_s16le a.dat`,
	`ffmpeg -i a.png -vf scale=100:-1 b.png`,
	`ffmpeg -i a.mp3 b.wav`,
	`ffmpeg -i a.mp4 -c:v copy -c:a aac b.mp4`,
	`ffmpeg -i a.mp4 -vcodec copy b.mp4`,
	`npx jest --testPathPattern=login`,
	`npx jest -o`,
	`npx jest --onlyChanged`,
	`cargo install --list`,
	`whisper --help`,
	`grep -rn "make test" .`,
	`echo ffmpeg -i a b`,
	`agent-peace measure -- ls`,
	`agent-peace measure --name "cargo build" -- true`,
	`agent-peace measure -- cargo build --help`,
	`agent-peace compare "ls" "echo cargo build"`,
	`agent-peace compare --help`,
	`agent-peace learned npm test`,
	`echo agent-peace measure -- cargo build`,
	"",
}

func TestHeavyPositives(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	for _, command := range heavyCommands {
		if !s.heavy(command).Heavy {
			t.Errorf("not heavy: %q", command)
		}
	}
}

func TestLightCommandsAreAllowedAndLeaveNoApproval(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	for _, command := range lightCommands {
		if a := s.heavy(command); a.Heavy || !a.Allowed {
			t.Errorf("%q: %+v", command, a)
		}
	}
	if matches, _ := filepath.Glob(filepath.Join(s.run, "*")); len(matches) != 0 {
		t.Errorf("state written: %v", matches)
	}
}

func TestExtraPatterns(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	s.config(`{"extra_heavy_patterns": ["make( -j\\d+)? release", "python manage.py test"]}`)
	for _, command := range []string{"make release", "cd x && make -j8 release", "python manage.py test", "cargo build"} {
		if !s.heavy(command).Heavy {
			t.Errorf("not heavy: %q", command)
		}
	}
	for _, command := range []string{"make docs", "echo make release"} {
		if s.heavy(command).Heavy {
			t.Errorf("heavy: %q", command)
		}
	}
}

func TestSlots(t *testing.T) {
	s := newSandbox(t)
	for _, c := range []struct{ totalKB, cores, want int }{
		{8 * gb, 4, 1}, {8 * gb, 8, 2}, {16 * gb, 16, 4}, {laptopKB, 16, 4}, {32 * gb, 16, 4}, {64 * gb, 32, 4}, {256 * gb, 128, 4},
	} {
		s.idle(c.totalKB, c.cores)
		if got := s.status().Heavy.Slots; got != c.want {
			t.Errorf("%+v: %d slots", c, got)
		}
	}
	s.config(`{"heavy_slots": 3}`)
	s.idle(8*gb, 4)
	if got := s.status().Heavy.Slots; got != 3 {
		t.Errorf("configured: %d", got)
	}
}

func TestOneJobPerTree(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.process(proc{pid: 10, argv: []string{"/usr/bin/python3", "/v/bin/pytest", "-n", "4"}})
	worker := []string{"/usr/bin/python3", "-u", "-c", "import sys;exec(eval(sys.stdin.readline()))"}
	for pid := 11; pid < 15; pid++ {
		m.process(proc{pid: pid, ppid: 10, argv: worker})
	}
	m.process(proc{pid: 15, ppid: 11, argv: []string{"pytest", "-n", "2"}})
	if got := s.status().Heavy.Running; got != 1 {
		t.Errorf("%d jobs", got)
	}
}

func TestShellsTextAndItsOwnCallsDoNotCount(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	for pid, argv := range [][]string{
		{"/bin/bash", "-c", "pytest -n 4"},
		{"sh", "-c", "cargo build"},
		{"grep", "cargo build"},
		{"/h/.local/bin/agent-peace", "heavy"},
		{"agent-peace", "measure", "--", "cargo", "build"},
		{"agent-peace", "compare", "cargo build", "npm test"},
		{"vim", "pytest"},
	} {
		m.process(proc{pid: pid + 10, argv: argv})
	}
	if got := s.status().Heavy.Running; got != 0 {
		t.Errorf("%d jobs", got)
	}
}

func TestHowRealProcessesLook(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	m.process(proc{pid: 10, comm: "npm run build", argv: []string{"npm run build"}})
	m.process(proc{pid: 11, argv: []string{"node", "/usr/lib/node_modules/npm/bin/npm-cli.js", "test"}})
	m.process(proc{pid: 12, argv: []string{"/home/x/.cargo/bin/cargo", "build"}})
	m.process(proc{pid: 13, argv: []string{"node", "/p/node_modules/@playwright/test/cli.js", "test"}})
	m.process(proc{pid: 14, argv: []string{"java", "-classpath", "g.jar", "org.gradle.wrapper.GradleWrapperMain", "build"}})
	if got := s.status().Heavy.Running; got != 5 {
		t.Errorf("%d jobs", got)
	}
}

func TestContainersAreSeenAndNotCountedTwice(t *testing.T) {
	s := newSandbox(t)
	shim := proc{pid: 20, comm: "containerd-shim", argv: []string{"/usr/bin/containerd-shim-runc-v2"}}
	m := s.idle(32*gb, 16)
	m.process(shim)
	m.process(proc{pid: 21, ppid: 20, argv: []string{"cargo", "test"}})
	if got := s.status().Heavy.Running; got != 1 {
		t.Errorf("job inside a container: %d", got)
	}
	m.process(proc{pid: 10, argv: []string{"docker", "compose", "run", "pruebas"}})
	m.process(proc{pid: 11, ppid: 10, argv: []string{"/usr/libexec/docker/cli-plugins/docker-compose", "compose", "run", "pruebas"}})
	if got := s.status().Heavy.Running; got != 1 {
		t.Errorf("docker client and its container are one job: %d", got)
	}
}

func TestTurns(t *testing.T) {
	s := newSandbox(t)
	m := s.idle(32*gb, 16)
	if a := s.heavy("cargo build"); !a.Allowed {
		t.Fatalf("%+v", a)
	}
	m.process(proc{pid: 10, argv: []string{"cargo", "build"}, start: 1001})
	m.uptime(1011) // old enough to know what it takes
	if a := s.heavy("npm test"); !a.Allowed || a.Running != 1 || a.Limit != 4 {
		t.Errorf("%+v", a)
	}
	if a := s.heavy("npm test"); a.Allowed || a.Running != 2 || a.Reason == "" {
		t.Errorf("%+v", a)
	}
}

func TestWithNothingRunningItIsAlwaysAllowed(t *testing.T) {
	s := newSandbox(t)
	s.machine(4*gb, 2, 100*mb).pressure("memory", 99)
	if first, second := s.heavy("cargo build"), s.heavy("cargo build"); !first.Allowed || second.Allowed {
		t.Errorf("%+v %+v", first, second)
	}
}

// What `measure` and `compare` run is learned under its own name.
func TestHeavyInsideAnEvaluationIsNamed(t *testing.T) {
	for text, want := range map[string][]string{
		"agent-peace measure --runs 2 -- cargo build":            {"cargo build"},
		"agent-peace measure -- sh -c 'cd x && npm test'":        {"npm test"},
		`agent-peace compare "ls" "cargo build" "go test ./..."`: {"cargo build", "go test"},
		"agent-peace measure -- ls && make":                      {"make"},
	} {
		if got := heavyLabels(text, nil, 0); !slices.Equal(got, want) {
			t.Errorf("%q: %q", text, got)
		}
	}
}

// Naming a program is not running it.
func TestNamingAProgramIsNotHeavy(t *testing.T) {
	s := newSandbox(t)
	s.idle(16*gb, 16)
	for _, command := range []string{
		"command -v pytest", "command -V pytest && echo ok",
		"case \"$1\" in\n  pytest) echo x;;\nesac",
		"cargo build --help", "docker build --help", "npm test --help",
	} {
		if s.heavy(command).Heavy {
			t.Errorf("heavy: %q", command)
		}
	}
}

// A job that stays on must not keep the only turn for hours.
func TestLongLivedJobDoesNotHoldTheTurn(t *testing.T) {
	s := newSandbox(t)
	for _, argv := range [][]string{
		{"docker", "compose", "up", "--build"}, {"npm run build --watch"}, {"npm test"},
	} {
		s.forget()
		m := s.idle(laptopKB, 16)
		m.process(proc{pid: 10, argv: argv, start: 5})
		m.uptime(40000)
		if a := s.heavy("pytest -n 4"); !a.Allowed {
			t.Errorf("%q: %+v", argv, a)
		}
	}
}

func TestOldJobsStopCounting(t *testing.T) { // 30 min, or 5 min if it stays on by nature
	s := newSandbox(t)
	running := func(ageSeconds int, argv ...string) int {
		m := s.idle(laptopKB, 16)
		m.uptime(40000)
		m.process(proc{pid: 10, argv: argv, start: 40000 - ageSeconds})
		return s.status().Heavy.Running
	}
	if running(29*60, "cargo", "build") != 1 || running(31*60, "cargo", "build") != 0 {
		t.Error("a job counts for 30 minutes")
	}
	for _, argv := range [][]string{
		{"docker", "compose", "up", "--build"},
		{"npm", "run", "build", "--watch"},
		{"pnpm", "run", "test:watch"},
		{"gradle", "build", "--continuous"},
		{"pytest", "-n", "2", "--looponfail"},
		{"npx", "playwright", "test", "--ui"},
	} {
		if running(4*60, argv...) != 1 || running(6*60, argv...) != 0 {
			t.Errorf("%q stays on: it counts for 5 minutes", argv)
		}
	}
	for _, argv := range [][]string{
		{"docker", "compose", "up", "-d", "--build"},
		{"npm", "test", "--watch=false"},
	} {
		if running(6*60, argv...) != 1 {
			t.Errorf("%q ends by itself: it counts for 30 minutes", argv)
		}
	}
}
