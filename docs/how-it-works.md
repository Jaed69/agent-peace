# How it works

The pi extension asks the program before a subagent starts (`subagent_run`, `subagent_continue`) and before a
heavy command runs (`bash`, `bash_background`). Every number is worked out from the machine at that moment:
nothing about RAM, cores or paths is fixed. Where agent-peace is off, the extension reads one small file and
does nothing else.

## Memory

- **Reserve for the system**: a quarter of the RAM, at least 2 GB and at most 8 GB. On machines under 8 GB, at
  most 30 % of the RAM.
- **Effective free memory**: `MemAvailable` plus what zram would give back. That is the smaller of the free
  zram space and half of `MemAvailable`, times (1 − 1/ratio). The compression ratio is measured once zram
  holds 256 MB (2.5 before that) and kept between 1.5 and 4.
- **Swap on disk never counts as capacity.** It is only a safety net.

## Subagents

A subagent is a `pi` process started by a `pi` process. The limit is for the whole machine:

    limit = running + (effective free memory − reserve) / cost of one

kept between 1 and the smaller of `max_agents` (8) and half the cores (at least 2). The cost of one is the mean
memory of the process trees of the running subagents, at least 600 MB, plus 400 MB. With none running it is
1200 MB.

With none running, one is always allowed unless less than 8 % of the RAM is available, so work never
deadlocks. While several chats want subagents, a chat that already has its share leaves the next free place to
a chat that is waiting.

## Brakes

Nothing more starts while any of these holds:

- memory pressure (PSI, `some avg10`) above 10, disk above 40 or CPU above 60;
- CPU temperature at 90 °C or more;
- battery discharging under 15 %;
- more than 10 MB/s being written to swap on disk (zram writes are taken off).

## Heavy commands

With nothing heavy running or approved, a heavy command always starts. One more starts when **all** of these
hold:

1. nobody waiting came first (first come, first served);
2. no approved command is still waiting to start;
3. every running job of unknown cost is at least 10 s old, so what it takes is known;
4. fewer jobs run than a quarter of the cores (at least 1, at most 4);
5. no brake is on;
6. the effective free memory above the reserve covers what a new job may take: 2 GB, or 1.2 times the largest
   running job if that is more;
7. the cores in use by the jobs, plus as much again (at least 2), fit in the machine.

When agent-peace knows what a command takes (below), that figure replaces the guesses in 6 and 7. With
`heavy_slots` set in the [settings](configuration.md), turns are that fixed number and the brakes are not
applied to heavy commands.

A job stops counting after 30 minutes, or after 5 if it does not end by itself (watch modes, test UIs,
`docker compose up` in the foreground).

### What counts as heavy

- `pytest` in parallel (`-n`) or over the whole suite (no path and no `-k`)
- `docker build`, `docker buildx build|bake`, `docker compose build`, `docker compose up --build`,
  `docker compose run` of a `test`, `tests` or `pruebas` service
- a heavy command inside `docker run` or `docker exec`
- `cargo build|test|check|clippy|bench|install|nextest`
- `go test` over several packages (`./...`, `./internal/...`), over the folder itself, or with `-race`; not with
  `-run`, unless it covers several packages
- `npm`, `pnpm`, `yarn`, `bun` `build`, `test`, `build:*` or `test:*`
- `vitest`, `jest` and `node --test` over the whole suite, `vite|next|nuxt|astro build`
- `make`, alone or with the target `all`, `build`, `test`, `tests`, `check` or `ci`
- `ffmpeg` when it encodes video, `whisper` and `whisperx`
- `playwright test`, Maven builds, Gradle `build`, `test`, `check`, `assemble*`, `bundle*`
- your own `extra_heavy_patterns`

The tools `bash`, `bash_background` and `monitor` are checked. Wrappers such as `env`, `timeout`, `sudo`, `npx` or `uv run` are seen through. Text that only mentions a
command (`echo`, `grep`, a commit message, a comment, a heredoc) does not count. Script files are not looked into,
and `make` is judged by the name of its target.

## Approvals and waiting

A "yes" keeps a place for 20 seconds, so that several questions at once cannot all get the last one. The place
goes to the process that starts, or back when a foreground command ends. A held call asks again every 5 seconds
for up to 20 seconds, then is refused with the reason. If the only thing in the way is a place kept by another
call of the same message, it is refused at once: they have to be launched one after another.

The extension gives each question 3 seconds. If the program is missing, fails or is slow, the call goes through.

## With `on --all`

**Memory ceiling.** The user service `agent-peace.service` sets `MemoryHigh` on the unit your agents run in
(`agent_unit`) to the RAM minus the reserve, what zram holds in RAM and what the system services and the Docker
slice use, kept between 40 % and 85 % of the RAM. The reserve grows when the desktop itself (your session without
that unit) takes more: it is at least that plus 1 GB, unless you set `reserve_mb`. It applies changes over 5 % only, sets `CPUWeight=60`, never
sets `MemoryMax`, and gives back what the unit had when it stops. It sleeps until the kernel reports memory
pressure, or 30 seconds (10 without pressure information). If the unit does not exist it does nothing.

**Learning.** The service measures the approved heavy jobs while they run (about 2, 4, 8 and 16 s after they
start, then every 30 s). When one ends it writes one line: the program and subcommand, a fingerprint of the
project folder, the duration, the highest memory and cores, and how many samples it had. The next estimate for
that command in that project is the highest of the last 5 runs plus 20 %, at least 512 MB and 1 core. Runs
with fewer than 3 samples may have missed the peak, so they can raise the figure for an unknown command but
never lower it. `agent-peace learned` lists what it knows.

## Containers (optional)

`sudo bash docker/install-docker.sh`, from a clone of the repository, puts Docker containers in
`agent_peace_docker.slice` with `MemoryHigh=35%` and `CPUWeight=60`. It keeps the other keys of
`/etc/docker/daemon.json`, backs the file up, validates it and asks before restarting Docker. `--remove` undoes
it.
