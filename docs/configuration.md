# Settings

Everything works without settings. To change something, create `~/.config/agent-peace/config.json` (or under
`XDG_CONFIG_HOME`). Every key is optional. An invalid value is reported on standard error and the default is
used.

```json
{
  "max_agents": 8,
  "extra_heavy_patterns": ["make e2e", "terraform apply"]
}
```

| Key | Default | Meaning |
|---|---|---|
| `max_agents` | 8 | Most subagents on the machine. `on --all` also writes it as `max_concurrency`: run it again after changing this. |
| `reserve_mb` | from the machine | Memory left for the system. |
| `heavy_slots` | from the machine | Fixed number of heavy commands at once, instead of judging by cost. |
| `extra_heavy_patterns` | none | More heavy commands, as Go regular expressions matched at the start of a command. |
| `agent_unit` | `gentle-shell-server.service` | The user unit your agents run in, for the memory ceiling. |
| `process_names` | `["pi"]` | Process names of the agent program. |

The extension looks only for the first literal word of an extra pattern before it asks the program. A pattern
that does not start with a word, or that contains `|`, makes it ask about every command.

## Environment variables

For the extension, in milliseconds:

| Variable | Default | Meaning |
|---|---|---|
| `AGENT_PEACE_WAIT_MS` | 20000 | How long a held call waits. 0 refuses at once. |
| `AGENT_PEACE_RETRY_MS` | 5000 | Pause between questions (at most 6000). |
| `AGENT_PEACE_TIMEOUT_MS` | 3000 | Time given to one question before the call goes through. |
| `AGENT_PEACE_BIN` | `~/.local/bin/agent-peace` | The program to ask. |

`install` writes the extension into `GENTLE_PI_AGENT_HOME`, else `PI_CODING_AGENT_DIR`, else
`~/.gentle-shell/agent` if it exists, else `~/.pi/agent`. State and configuration follow `XDG_STATE_HOME`,
`XDG_CONFIG_HOME` and `XDG_RUNTIME_DIR`.

For tests only: `AGENT_PEACE_ROOT` (read `/proc` and `/sys` from another folder), `AGENT_PEACE_INTERVAL` (the
service's slow tick) and `AGENT_PEACE_PREFIX` (where the Docker script writes).
