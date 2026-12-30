# Status

Version 0.5.0, 2026-12-29.

## Checked on a real laptop

With Gentle Shell sessions on one Linux laptop (16 cores, 15 GB of RAM), with builds made before the tool was
renamed and its messages moved to English:

- installing leaves `subagents.json` unchanged, starts no service and sets no ceiling;
- on for one chat: that chat was refused while another one, off, ran at once; the chat was forgotten when it
  closed;
- on for a project: a chat in a subfolder was held, one in a folder whose name only starts alike was not;
- a free turn runs; a taken one is refused after the wait, with its reason;
- turns by cost: with a light test run going, a second one started at once;
- the subagent limit counts the subagents of other chats;
- the memory ceiling and CPU weight were set and, after the service was killed, restored;
- uninstalling left `subagents.json` byte for byte as before.

The last five were checked when the tool was still on for everything once installed, before `on` and `off`
existed.

With version 0.1.0 itself, installed from GitHub on the same laptop:

- installing removed the tool under its first name, left `subagents.json` unchanged, and started no service;
- off, a new chat asked nothing; on for its project, it asked for a turn for `npm test` and gave it back.

With version 0.2.0, installed the same way: off, nothing was counted; on for a project, one heavy command was
counted and `report` showed it. Waits, refusals and failures in the report are checked only in tests.

`on --all` with 0.2.0: it set the memory ceiling, the CPU weight and `max_concurrency`, never `MemoryMax`; a new chat's
25-second `npm test` was measured and learned. The service stayed under 10.5 MB. Not checked yet: `off --all` with 0.2.0,
and days of use.

With version 0.3.0, installed over 0.2.0 with everything on, which stayed on: in a new chat `go test .` was counted
and held a turn, from `bash` and from `monitor`. The service took 6.4 MB just after starting.

With the commands that evaluate tools (0.4.0): the numbers of [how to choose](choosing.md) were
taken with `compare`; `checkup --all` took 1.4 s and 37 MB, and `checkup --time --all` 0.6 s and 27 MB over 67 sessions;
`choose` took 0.4 s.

## Checked only in tests

- the disk-swap brake;
- the Docker script.

## Measured costs

- Service at rest, 2026-12-29, the laptop above: 8 MB of resident memory, 0 bytes written to disk.
- The tests fail if the service at rest uses more than one CPU tick in 3 seconds or more than 10 MB, or if a
  decision takes more than 50 ms (median) with 600 processes to look at.
- Where it is off, the extension reads one small file for each call it could hold and starts no process.

## Known limits

- Linux only. The turns need systemd, cgroup v2 and pi or Gentle Shell; the rest does not.
- Only the [listed commands](how-it-works.md#what-counts-as-heavy) are heavy. Script files are not looked
  into.
- The project scope follows the folder the call comes from: `cd elsewhere && cargo build` still counts for the
  chat's folder, and a subagent working outside the folder (a worktree elsewhere) is not held.
- Memory ceiling, CPU weight and learning exist only with `on --all`. Without the service, the disk-swap brake
  needs an earlier question to compare with.
- Commands shorter than about 8 seconds never get enough samples to be "known".
- A command line with several heavy steps is recorded as one run, under the name of its first one.
- With `heavy_slots` set, heavy commands ignore the pressure, temperature and battery brakes.

- `measure` and `compare` count any container that starts meanwhile, also someone else's, and miss a process that
  leaves the command's own tree.
- The wake-ups of `checkup` come from one second: look twice before believing one.
- `checkup --time` reads the logs of pi and Gentle Shell only, and of a background command it sees only the launch.

## Planned

Not built yet:

- turns for the subagents and heavy commands of other agent programs (`checkup` already recognises them).
