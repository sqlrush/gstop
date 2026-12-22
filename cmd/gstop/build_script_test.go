package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestBuildScriptUsesRunnablePackageLayout(t *testing.T) {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test source path")
	}
	path := filepath.Join(filepath.Dir(filename), "..", "..", "scripts", "build.sh")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	for _, required := range []string{
		`VERSION="${1:-v1.6.6}"`,
		`"$out/bin"`,
		`"$out/scripts"`,
		`-o "$out/bin/gstop"`,
		`-o "$out/bin/gsbench"`,
		`"$out/scripts/"`,
		`SHA256SUMS`,
		`gstop %s`,
		`scripts/run.sh scripts/install.sh`,
		`COPYFILE_DISABLE=1`,
		`--no-xattrs`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("build.sh missing runnable-package fragment %q", required)
		}
	}
	for _, obsolete := range []string{
		`-o "$out/gstop"`,
		`-o "$out/gsbench"`,
		`"$out/run.sh"`,
	} {
		if strings.Contains(script, obsolete) {
			t.Errorf("build.sh still contains flat-layout fragment %q", obsolete)
		}
	}
}

func TestBuildScriptStagesOutsideGitWorktree(t *testing.T) {
	data, err := os.ReadFile(projectFile(t, "scripts", "build.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, `stage="$(mktemp -d)"`) {
		t.Fatal("build.sh must stage outside the Git worktree so embedded VCS metadata stays clean")
	}
	if strings.Contains(script, `mktemp -d "$ROOT/`) {
		t.Fatal("build.sh still creates an untracked staging directory inside the Git worktree")
	}
}
