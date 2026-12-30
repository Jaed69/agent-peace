package main

// Containers, for `checkup --all`. Only read-only docker calls, each with a time
// limit. Environment and health check commands are never asked for.

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var dockerLimit = 10 * time.Second // tests shorten it

const (
	defaultInterval = 30 * time.Second // what docker uses when none is set
	unusedCores     = 0.0005
	engineMB        = 50
)

// Of the health check only its kind (NONE, CMD...) and its interval.
const inspectFormat = `{{.ID}}|{{.Name}}|{{.HostConfig.Memory}}|{{.State.StartedAt}}|` +
	`{{if .Config.Healthcheck}}{{range $i, $part := .Config.Healthcheck.Test}}{{if eq $i 0}}{{$part}}{{end}}{{end}}|` +
	`{{.Config.Healthcheck.Interval}}{{end}}`

func docker(args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), dockerLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.WaitDelay = 100 * time.Millisecond // a child of a killed client may keep the pipe
	out, err := cmd.Output()
	return string(out), err
}

type containerInfo struct {
	Name      string  `json:"name"`
	LimitMB   int     `json:"memory_limit_mb"`   // 0: none
	IntervalS float64 `json:"health_interval_s"` // 0: no health check
	UpHours   float64 `json:"up_hours"`

	id string
}

type dockerDisk struct {
	Type        string `json:"type"`
	Count       string `json:"count"`
	Size        string `json:"size"`
	Reclaimable string `json:"reclaimable,omitempty"`
}

type dockerReport struct {
	Note       string          `json:"note,omitempty"` // why something is missing
	EngineMB   int             `json:"engine_mb"`
	Containers []containerInfo `json:"containers"`
	Disk       []dockerDisk    `json:"disk"`
}

type dockerFacts struct {
	containers []containerInfo
	note       string
}

// askDocker lists the running containers, before the two looks.
func askDocker() *dockerFacts {
	facts := &dockerFacts{}
	if _, err := exec.LookPath("docker"); err != nil {
		facts.note = "No docker command: containers were not looked at."
		return facts
	}
	ids, err := docker("ps", "-q", "--no-trunc")
	if err != nil {
		facts.note = "docker did not answer: containers were not looked at."
		return facts
	}
	if len(strings.Fields(ids)) == 0 {
		return facts
	}
	out, err := docker(append([]string{"inspect", "--format", inspectFormat}, strings.Fields(ids)...)...)
	if err != nil {
		facts.note = "docker did not describe the containers."
	}
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Split(line, "|")
		if len(fields) < 4 || len(fields[0]) < 12 {
			continue
		}
		c := containerInfo{id: fields[0][:12]}
		c.Name = validName(strings.TrimPrefix(fields[1], "/"))
		if c.Name == "" {
			c.Name = c.id
		}
		limit, _ := strconv.ParseInt(fields[2], 10, 64)
		c.LimitMB = int(limit >> 20)
		if started, err := time.Parse(time.RFC3339Nano, fields[3]); err == nil {
			c.UpHours = max(0, time.Since(started).Hours())
		}
		if len(fields) >= 6 && fields[4] != "" && fields[4] != "NONE" {
			c.IntervalS = cmp.Or(intervalOf(fields[5]), defaultInterval).Seconds()
		}
		facts.containers = append(facts.containers, c)
	}
	return facts
}

// intervalOf reads what docker prints: "30s", or nanoseconds when it formats the
// raw description. 0 when not set.
func intervalOf(text string) time.Duration {
	if nanoseconds, err := strconv.ParseInt(text, 10, 64); err == nil {
		return time.Duration(nanoseconds)
	}
	interval, _ := time.ParseDuration(text)
	return interval
}

var diskSize = regexp.MustCompile(`^[0-9.]+ ?[kKMGTP]?i?B( \([0-9]+%\))?$`)

// diskUse is what images, build cache and volumes take.
func diskUse() (list []dockerDisk, note string) {
	out, err := docker("system", "df", "--format", "json")
	if err != nil {
		return nil, "docker did not say what its disk holds."
	}
	safe := func(size string) string {
		if diskSize.MatchString(size) {
			return size
		}
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		var row struct{ Type, TotalCount, Size, Reclaimable string }
		if json.Unmarshal([]byte(line), &row) != nil ||
			!slices.Contains([]string{"Images", "Containers", "Local Volumes", "Build Cache"}, row.Type) {
			continue
		}
		count, _ := strconv.Atoi(row.TotalCount)
		d := dockerDisk{row.Type, strconv.Itoa(count), safe(row.Size), safe(row.Reclaimable)}
		if d.Type == "Local Volumes" {
			d.Reclaimable = "" // volumes are data: never suggested
		}
		list = append(list, d)
	}
	return list, ""
}

// judge names the containers that were seen and says what stands out.
func (facts *dockerFacts) judge(r *reader, members []*member, groups []*checkupGroup) (*dockerReport, []finding) {
	report := &dockerReport{Note: facts.note, Containers: append([]containerInfo{}, facts.containers...), Disk: []dockerDisk{}}
	var found []finding
	for _, g := range groups {
		if g.Kind == "engine" {
			report.EngineMB += g.RAMMB + g.SwapMB
		}
	}
	cgroups := map[string]string{} // by the short id
	for _, m := range members {
		if m.of.cgroup != "" {
			cgroups[m.of.name] = m.of.cgroup
		}
	}
	var unlimited []string
	idle := 0
	for _, c := range report.Containers {
		var mb int
		for _, g := range groups {
			if g.Kind == "container" && g.Name == c.id {
				g.Name, mb = c.Name, g.RAMMB+g.SwapMB
			}
		}
		if c.LimitMB == 0 {
			unlimited = append(unlimited, c.Name)
		}
		if c.IntervalS > 0 && c.IntervalS < 10 {
			saved := int(86400/c.IntervalS - 86400/defaultInterval.Seconds())
			found = append(found, finding{Kind: "health check often", Name: c.Name,
				Found: fmt.Sprintf("container %s checks its health every %g s", c.Name, c.IntervalS),
				Do:    "use a long interval (30s) with a short start_interval (2s) in its health check",
				Saves: fmt.Sprintf("about %d runs a day", saved)})
		}
		cgroup := cgroups[c.id]
		usage, ok := r.keyed(cgroup + "/cpu.stat")["usage_usec"]
		if cgroup == "" || !ok || c.UpHours < 24 {
			continue
		}
		if average := float64(usage) / 1e6 / (c.UpHours * 3600); average < unusedCores {
			idle++
			found = append(found, finding{"unused container", c.Name,
				fmt.Sprintf("container %s has been up %s using %.3f %% of a core on average: it looks unused", c.Name, ageOf(c.UpHours*3600), average*100),
				"if nobody needs it, stop it yourself: docker stop " + c.Name, "about " + sizeOf(mb), mb})
		}
	}
	if len(unlimited) > 0 {
		names := strings.Join(unlimited[:min(6, len(unlimited))], ", ")
		if len(unlimited) > 6 {
			names += fmt.Sprintf(" and %d more", len(unlimited)-6)
		}
		found = append(found, finding{Kind: "no memory limit",
			Found: fmt.Sprintf("%d container(s) have no memory limit: %s", len(unlimited), names),
			Do:    "give each one a limit (mem_limit in compose, --memory with docker run)",
			Saves: "nothing now; it caps what a runaway one can take"})
	}
	// Only when it answered: nothing listed would not mean nothing runs.
	if facts.note == "" && report.EngineMB >= engineMB && idle == len(report.Containers) {
		found = append(found, finding{"engine cost", "docker",
			fmt.Sprintf("the container engine takes %s with no container in use", sizeOf(report.EngineMB)),
			"when you do not need it: sudo systemctl stop docker (docker.socket starts it again)",
			"about " + sizeOf(report.EngineMB), report.EngineMB})
	}
	if facts.note != "" {
		return report, found
	}
	report.Disk, report.Note = diskUse()
	for _, d := range report.Disk {
		command := map[string]string{"Images": "docker image prune -a (every image no container uses)", "Build Cache": "docker builder prune"}[d.Type]
		if command == "" || d.Reclaimable == "" || strings.HasPrefix(d.Reclaimable, "0B") {
			continue
		}
		found = append(found, finding{Kind: "docker disk", Name: strings.ToLower(d.Type),
			Found: fmt.Sprintf("%s: %s on disk, %s reclaimable", strings.ToLower(d.Type), d.Size, d.Reclaimable),
			Do:    "by hand, after reading what it will remove: " + command,
			Saves: "up to " + d.Reclaimable + " of disk"})
	}
	return report, found
}

func (report *dockerReport) print(out io.Writer, containers []string) {
	fmt.Fprintln(out)
	if len(containers) > 0 {
		fmt.Fprintln(out, "Containers (memory, CPU now):")
		for i := 0; i < len(containers) && i < 9; i += 3 {
			fmt.Fprintln(out, "  "+strings.Join(containers[i:min(i+3, len(containers))], " · "))
		}
		if len(containers) > 9 {
			fmt.Fprintf(out, "  and %d more (--json lists them)\n", len(containers)-9)
		}
	}
	var disk []string
	for _, d := range report.Disk {
		line := fmt.Sprintf("%s %s", strings.ToLower(d.Type), d.Size)
		if d.Type == "Local Volumes" {
			line = fmt.Sprintf("%s volumes %s (your data: only listed)", d.Count, d.Size)
		}
		disk = append(disk, line)
	}
	if len(disk) > 0 {
		fmt.Fprintln(out, "Docker on disk: "+strings.Join(disk, " · "))
	}
	if report.Note != "" {
		fmt.Fprintln(out, report.Note)
	}
}
