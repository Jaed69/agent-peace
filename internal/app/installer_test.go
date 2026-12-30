package app

// install.sh: the one-line install, from a folder instead of GitHub.

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func (it *installTest) installer(from string, args ...string) result {
	it.t.Helper()
	cmd := exec.Command("sh", append([]string{"../../install.sh"}, args...)...)
	cmd.Env = append(it.environ(), "AGENT_PEACE_FROM=file://"+from)
	return it.exec(cmd)
}

func TestInstaller(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("no curl")
	}
	it := newInstallTest(t)
	self, _ := os.Executable()
	program := it.read(self)
	name := "agent-peace-linux-" + runtime.GOARCH
	release := filepath.Join(it.tmp, "release")
	it.writeFile(filepath.Join(release, name), program, 0o644)
	sums := filepath.Join(release, "checksums.txt")
	good := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(program)), name)
	installed := func() bool { return it.exists(".local/bin/agent-peace") }

	for what, content := range map[string]string{
		"another checksum": strings.Repeat("0", 64) + "  " + name + "\n",
		"no line for it":   strings.Replace(good, name, "other", 1),
	} {
		it.writeFile(sums, content, 0o644)
		if r := it.installer(release); r.code == 0 || !strings.Contains(r.errOut, "nothing was installed") || installed() {
			t.Errorf("%s: %+v", what, r)
		}
	}
	if r := it.installer(filepath.Join(it.tmp, "nowhere")); r.code == 0 || installed() {
		t.Errorf("no download: %+v", r)
	}

	it.writeFile(sums, good, 0o644)
	if r := it.installer(release, "--dry-run"); r.code != 0 || !strings.Contains(r.out, "would: write") || installed() {
		t.Errorf("--dry-run: %+v", r)
	}
	if r := it.installer(release); r.code != 0 || !installed() || !it.exists(skillFile) {
		t.Errorf("%+v", r)
	}
	if left, _ := filepath.Glob(filepath.Join(it.tmp, "tmp.*")); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
}
