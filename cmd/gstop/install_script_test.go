package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func projectFile(t *testing.T, parts ...string) string {
	t.Helper()
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot resolve test source path")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(filename), "..", ".."))
	return filepath.Join(append([]string{root}, parts...)...)
}

func TestInstallScriptValidatesV166SingleArchitecturePackage(t *testing.T) {
	data, err := os.ReadFile(projectFile(t, "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	for _, required := range []string{
		`$PACKAGE_ROOT/bin/gstop`,
		`$PACKAGE_ROOT/scripts/run.sh`,
		`$PACKAGE_ROOT/configs/gstop.cfg`,
		`$PACKAGE_ROOT/VERSION`,
		`$PACKAGE_ROOT/SHA256SUMS`,
		`gstop v1.6.6`,
		`安装包版本/目录结构不匹配`,
		`sha256sum -c SHA256SUMS`,
		`shasum -a 256 -c SHA256SUMS`,
	} {
		if !strings.Contains(script, required) {
			t.Errorf("install.sh missing package-validation fragment %q", required)
		}
	}
	for _, obsolete := range []string{
		"binary not found next to this script",
		`linux-arm64/gstop`,
		`linux-x86_64/gstop`,
	} {
		if strings.Contains(script, obsolete) {
			t.Errorf("install.sh still contains obsolete layout fragment %q", obsolete)
		}
	}
}

func TestRunScriptUsesOnlyPackagedBinDirectory(t *testing.T) {
	data, err := os.ReadFile(projectFile(t, "scripts", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	script := string(data)
	if !strings.Contains(script, `$PACKAGE_ROOT/bin/gstop`) {
		t.Fatal("run.sh does not resolve bin/gstop")
	}
	if !strings.Contains(script, "v1.6.6 package") {
		t.Fatal("run.sh does not identify the v1.6.6 package")
	}
	for _, obsolete := range []string{`linux-arm64/gstop`, `linux-x86_64/gstop`} {
		if strings.Contains(script, obsolete) {
			t.Errorf("run.sh still contains unified-tree fallback %q", obsolete)
		}
	}
}

func TestRunScriptResolvesCLIConfigBeforeChangingDirectory(t *testing.T) {
	root := t.TempDir()
	for _, dir := range []string{"scripts", "bin", "caller"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script, err := os.ReadFile(projectFile(t, "scripts", "run.sh"))
	if err != nil {
		t.Fatal(err)
	}
	runner := filepath.Join(root, "scripts", "run.sh")
	if err := os.WriteFile(runner, script, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin", "gstop"), []byte("#!/bin/sh\nprintf '%s\\n' \"$PWD\" \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(root, "caller", "custom config.cfg")
	if err := os.WriteFile(configPath, []byte("[main]\nport=5433\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	configPath, err = filepath.EvalSymlinks(configPath)
	if err != nil {
		t.Fatal(err)
	}
	workDir := filepath.Join(root, "state")
	for _, args := range [][]string{
		{"-c", "custom config.cfg", "-i", "1"},
		{"-c=custom config.cfg", "-i", "1"},
		{"-c", "missing.cfg", "-c=custom config.cfg", "-i", "1"},
	} {
		cmd := exec.Command("bash", append([]string{runner}, args...)...)
		cmd.Dir = filepath.Join(root, "caller")
		cmd.Env = append(os.Environ(), "GSTOP_WORK_DIR="+workDir, "GSTOP_CONFIG_FILE="+filepath.Join(root, "missing-default.cfg"))
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("run %v: %v\n%s", args, err, output)
		}
		want := workDir + "\n-c\n" + configPath + "\n-i\n1\n"
		if string(output) != want {
			t.Fatalf("run %v output = %q, want %q", args, output, want)
		}
	}
}

func TestInstallScriptRejectsIncompletePackageWithActionableError(t *testing.T) {
	root := t.TempDir()
	scripts := filepath.Join(root, "scripts")
	if err := os.MkdirAll(scripts, 0o755); err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile(projectFile(t, "scripts", "install.sh"))
	if err != nil {
		t.Fatal(err)
	}
	installer := filepath.Join(scripts, "install.sh")
	if err := os.WriteFile(installer, source, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", installer)
	cmd.Env = append(os.Environ(), "HOME="+filepath.Join(root, "home"))
	output, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatal("incomplete package unexpectedly installed")
	}
	text := string(output)
	if !strings.Contains(text, "安装包版本/目录结构不匹配") ||
		!strings.Contains(text, filepath.Join(root, "bin", "gstop")) {
		t.Fatalf("non-actionable output:\n%s", text)
	}
}
