package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
)

type config struct {
	MaxAgents    int
	ReserveMB    int // 0: derived from the machine
	HeavySlots   int // 0: derived from the machine
	ExtraHeavy   []*regexp.Regexp
	AgentUnit    string
	ProcessNames []string
}

var unitName = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9:_.@\\-]*\.(service|scope|slice)$`)

func defaultConfig() config {
	return config{MaxAgents: 8, AgentUnit: "gentle-shell-server.service", ProcessNames: []string{"pi"}}
}

// xdgDir is $variable, or the given folder under HOME.
func xdgDir(variable, fallback string) string {
	if dir := os.Getenv(variable); dir != "" {
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, fallback)
}

func configPath() string {
	return filepath.Join(xdgDir("XDG_CONFIG_HOME", ".config"), "agent-peace", "config.json")
}

func loadConfig(warn io.Writer) config {
	data, err := os.ReadFile(configPath())
	if err != nil {
		return defaultConfig()
	}
	return parseConfig(data, warn)
}

// parseConfig keeps the default of every key that is missing or invalid.
func parseConfig(data []byte, warn io.Writer) config {
	cfg := defaultConfig()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		fmt.Fprintf(warn, "agent-peace: %s is not valid JSON; using the defaults\n", configPath())
		return cfg
	}
	keys := make([]string, 0, len(raw))
	for key := range raw {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		value := raw[key]
		valid := false
		switch key {
		case "max_agents":
			valid = positive(value, &cfg.MaxAgents)
		case "reserve_mb":
			valid = positive(value, &cfg.ReserveMB)
		case "heavy_slots":
			valid = positive(value, &cfg.HeavySlots)
		case "extra_heavy_patterns":
			var patterns []string
			var compiled []*regexp.Regexp
			valid = json.Unmarshal(value, &patterns) == nil
			for _, pattern := range patterns {
				expression, err := regexp.Compile("^(?:" + pattern + ")")
				valid = valid && err == nil && pattern != ""
				compiled = append(compiled, expression)
			}
			if valid {
				cfg.ExtraHeavy = compiled
			}
		case "agent_unit":
			var unit string
			if valid = json.Unmarshal(value, &unit) == nil && unitName.MatchString(unit); valid {
				cfg.AgentUnit = unit
			}
		case "process_names":
			var names []string
			valid = json.Unmarshal(value, &names) == nil && len(names) > 0 && !slices.Contains(names, "")
			if valid {
				cfg.ProcessNames = names
			}
		default:
			fmt.Fprintf(warn, "agent-peace: %s: unknown key %q\n", configPath(), key)
			continue
		}
		if !valid {
			fmt.Fprintf(warn, "agent-peace: %s: invalid value for %q; using the default\n", configPath(), key)
		}
	}
	return cfg
}

func positive(raw json.RawMessage, into *int) bool {
	var number int
	if json.Unmarshal(raw, &number) != nil || number <= 0 {
		return false
	}
	*into = number
	return true
}
