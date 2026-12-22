package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The real manager runs against controlled /proc, ps and crontab fixtures.
// Signals become fixture markers; no test signal can reach an unrelated PID.
type managerFixture struct {
	t                                       *testing.T
	root, pkg, state, runtime, work, logdir string
	env                                     []string
}

func newManagerFixture(t *testing.T, absoluteLogs bool) *managerFixture {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	f := &managerFixture{t: t, root: root, pkg: filepath.Join(root, "package"), state: filepath.Join(root, "state"), runtime: filepath.Join(root, "runtime"), work: filepath.Join(root, "work")}
	f.logdir = filepath.Join(f.work, "data logs")
	configuredLogs := "data logs"
	if absoluteLogs {
		f.logdir = filepath.Join(root, "absolute logs")
		configuredLogs = f.logdir
	}
	for _, p := range []string{filepath.Join(f.pkg, "scripts"), filepath.Join(f.pkg, "bin"), filepath.Join(f.pkg, "configs"), filepath.Join(root, "path"), f.state, f.runtime, f.work} {
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, value string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(value), mode); err != nil {
			t.Fatal(err)
		}
	}
	manager, err := os.ReadFile(projectFile(t, "scripts", "gstop-manage.sh"))
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(f.pkg, "scripts", "gstop-manage.sh"), string(manager), 0o700)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(f.pkg, "bin", "gstop"), string(contents), 0o700)
	write(filepath.Join(f.pkg, "scripts", "run.sh"), `#!/bin/bash
cd "$GSTOP_WORK_DIR" || exit 1
exec "$GSTOP_FIXTURE_ROOT/package/bin/gstop" -test.run='^TestManagerDaemonHelper$' -- "$@"
`, 0o700)
	write(filepath.Join(f.pkg, "configs", "gstop.cfg"), "[main]\nlog_interval = 0\npersist_file_base_dir = \""+configuredLogs+"\"\n[alarm]\nalarm_file = \"logs/abcsys.log\"\n", 0o600)
	write(filepath.Join(root, "active"), "", 0o600)
	write(filepath.Join(root, "bash_env"), `kill() {
    printf '%s\n' "$*" >> "$GSTOP_FIXTURE_ROOT/signals"
    local target="${@: -1}"
    if [ -f "$GSTOP_FIXTURE_ROOT/child.pid" ] && [ "$target" = "$(/bin/cat "$GSTOP_FIXTURE_ROOT/child.pid")" ]; then
        if [ "${GSTOP_FIXTURE_RECYCLE_ON_TERM:-}" = 1 ] && [ "$1" = -TERM ]; then
            touch "$GSTOP_FIXTURE_ROOT/recycled"
            return 0
        fi
        case "$1" in
            -TERM) touch "$GSTOP_FIXTURE_ROOT/term" ;;
            -KILL) touch "$GSTOP_FIXTURE_ROOT/kill" ;;
            *) return 1 ;;
        esac
    else
        return 1
    fi
}
`, 0o600)
	write(filepath.Join(root, "path", "ps"), `#!/bin/bash
if [ "$1" = aux ]; then
    echo "fixture 444444444 0 0 0 0 ? S 00:00 0:00 node --working-dir /opt/gstop"
    exit 0
fi
exec /bin/ps "$@"
`, 0o700)
	write(filepath.Join(root, "path", "readlink"), `#!/bin/bash
case "$1" in
    /proc/*/exe)
        pid="${1#/proc/}"; pid="${pid%/exe}"
        [ -f "$GSTOP_FIXTURE_ROOT/child.pid" ] && [ "$pid" = "$(/bin/cat "$GSTOP_FIXTURE_ROOT/child.pid")" ] || exit 1
        /bin/ps -p "$pid" -o pid= >/dev/null || exit 1
        printf '%s\n' "$GSTOP_FIXTURE_ROOT/package/bin/gstop"
        ;;
    *) exec /usr/bin/readlink "$@" ;;
esac
`, 0o700)
	write(filepath.Join(root, "path", "cat"), `#!/bin/bash
case "$1" in
    /proc/*/stat|/proc/*/status|/proc/*/cmdline)
        pid="${1#/proc/}"; pid="${pid%%/*}"
        [ -f "$GSTOP_FIXTURE_ROOT/child.pid" ] && [ "$pid" = "$(/bin/cat "$GSTOP_FIXTURE_ROOT/child.pid")" ] || exit 1
        state=$(/bin/ps -p "$pid" -o stat=) || exit 1
        case "$1" in
            */stat)
                start=$(/bin/ps -p "$pid" -o lstart= | cksum | awk '{print $1}')
                [ ! -f "$GSTOP_FIXTURE_ROOT/recycled" ] || start=1
                printf '%s (gstop) %s' "$pid" "${state:0:1}"
                for ((i=4; i<=21; i++)); do printf ' 0'; done
                printf ' %s\n' "$start"
                ;;
            */status) printf 'Uid:\t%s\t%s\t%s\t%s\n' "$UID" "$UID" "$UID" "$UID" ;;
            */cmdline) exec /bin/cat "$GSTOP_FIXTURE_ROOT/child.args" ;;
        esac
        ;;
    *) exec /bin/cat "$@" ;;
esac
`, 0o700)
	write(filepath.Join(root, "path", "uname"), "#!/bin/bash\nprintf '%s\\n' \"${GSTOP_FIXTURE_OS:-Linux}\"\n", 0o700)
	write(filepath.Join(root, "path", "crontab"), `#!/bin/bash
printf '%s\n' "$*" >> "$GSTOP_FIXTURE_ROOT/cron.calls"
case "$*" in
    -l)
        if [ -n "${GSTOP_FIXTURE_CRON_ERROR:-}" ]; then echo "$GSTOP_FIXTURE_CRON_ERROR" >&2; exit 1; fi
        [ ! -f "$GSTOP_FIXTURE_ROOT/cron" ] || /bin/cat "$GSTOP_FIXTURE_ROOT/cron"
        ;;
    -) /bin/cat > "$GSTOP_FIXTURE_ROOT/cron" ;;
    *) exit 42 ;;
esac
`, 0o700)
	f.env = append(os.Environ(), "PATH="+filepath.Join(root, "path")+":"+os.Getenv("PATH"), "BASH_ENV="+filepath.Join(root, "bash_env"), "GSTOP_FIXTURE_ROOT="+root, "GSTOP_FIXTURE_LOGDIR="+f.logdir, "GSTOP_STATE_DIR="+f.state, "GSTOP_RUNTIME_DIR="+f.runtime, "GSTOP_WORK_DIR="+f.work, "GSTOP_START_TIMEOUT=5", "GSTOP_STOP_TIMEOUT=1", "GSTOP_ENV_FILE=")
	t.Cleanup(func() {
		// The child observes this lease file and exits itself. Never kill a PID
		// read from disk during test cleanup, because it may already have exited.
		_ = os.Remove(filepath.Join(root, "active"))
	})
	return f
}

func (f *managerFixture) command(action string) *exec.Cmd {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	f.t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, "bash", filepath.Join(f.pkg, "scripts", "gstop-manage.sh"), action)
	cmd.Env = f.env
	return cmd
}

func (f *managerFixture) run(action string) (string, error) {
	f.t.Helper()
	b, err := f.command(action).CombinedOutput()
	return string(b), err
}

func (f *managerFixture) signals() string {
	f.t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, "signals"))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(b)
}

func TestManagerIgnoresUnrelatedProcesses(t *testing.T) {
	f := newManagerFixture(t, false)
	_, _ = f.run("stop")
	if got := f.signals(); got != "" {
		t.Fatalf("signaled a process without managed identity: %s", got)
	}
}

func TestManagerStartLogsAndStopsGracefully(t *testing.T) {
	for _, absolute := range []bool{false, true} {
		t.Run(fmt.Sprint("absolute=", absolute), func(t *testing.T) {
			f := newManagerFixture(t, absolute)
			if out, err := f.run("start"); err != nil {
				t.Fatalf("start: %v\n%s", err, out)
			}
			args, err := os.ReadFile(filepath.Join(f.root, "child.args"))
			if err != nil {
				t.Fatalf("daemon was not launched: %v", err)
			}
			if !strings.Contains(string(args), "\x00-d\x00-l\x003\x00") {
				t.Fatalf("daemon persistence was not enabled: %q", args)
			}
			info, err := os.Stat(filepath.Join(f.runtime, "gstop.pid"))
			if err != nil {
				t.Fatalf("missing managed PID identity: %v", err)
			}
			if info.Mode().Perm()&0o077 != 0 {
				t.Fatalf("PID identity is not private: %v", info.Mode())
			}
			if out, err := f.run("status"); err != nil {
				t.Fatalf("status: %v\n%s", err, out)
			}
			if out, err := f.run("stop"); err != nil {
				t.Fatalf("stop: %v\n%s", err, out)
			}
			if got := f.signals(); !strings.Contains(got, "-TERM ") || strings.Contains(got, "-KILL ") || strings.Contains(got, "-9 ") {
				t.Fatalf("expected graceful TERM only: %q", got)
			}
		})
	}
}

func TestManagerRejectsFailedOrUnloggedStartup(t *testing.T) {
	for _, mode := range []string{"exit", "no-log"} {
		t.Run(mode, func(t *testing.T) {
			f := newManagerFixture(t, false)
			f.env = append(f.env, "GSTOP_FIXTURE_MODE="+mode, "GSTOP_START_TIMEOUT=2")
			out, err := f.run("start")
			if err == nil {
				t.Fatalf("unhealthy startup reported success:\n%s", out)
			}
			if !strings.Contains(out, "log") {
				t.Fatalf("startup failure has no diagnostic log location:\n%s", out)
			}
			if _, err := os.Stat(filepath.Join(f.runtime, "gstop.pid")); !os.IsNotExist(err) {
				t.Fatalf("failed startup left managed pidfile: %v", err)
			}
		})
	}
}

func TestManagerRejectsStaleOrUnsafePIDIdentity(t *testing.T) {
	for _, corrupt := range []string{"start-time", "owner", "daemon-argument", "symlink"} {
		t.Run(corrupt, func(t *testing.T) {
			f := newManagerFixture(t, false)
			if out, err := f.run("start"); err != nil {
				t.Fatalf("start: %v\n%s", err, out)
			}
			pidfile := filepath.Join(f.runtime, "gstop.pid")
			data, err := os.ReadFile(pidfile)
			if err != nil {
				t.Fatal(err)
			}
			switch corrupt {
			case "start-time":
				lines := strings.Split(string(data), "\n")
				lines[2] = "1"
				err = os.WriteFile(pidfile, []byte(strings.Join(lines, "\n")), 0o600)
			case "owner":
				lines := strings.Split(string(data), "\n")
				lines[1] = "999999"
				err = os.WriteFile(pidfile, []byte(strings.Join(lines, "\n")), 0o600)
			case "daemon-argument":
				err = os.WriteFile(filepath.Join(f.root, "child.args"), []byte(filepath.Join(f.pkg, "bin", "gstop")+"\x00--working-dir\x00/opt/gstop\x00"), 0o600)
			case "symlink":
				target := filepath.Join(f.root, "foreign.pid")
				err = os.Rename(pidfile, target)
				if err == nil {
					err = os.Symlink(target, pidfile)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.run("stop")
			if got := f.signals(); got != "" {
				t.Fatalf("unsafe identity caused a signal: %q", got)
			}
		})
	}
}

func TestManagerRegisterUsesCurrentUser(t *testing.T) {
	f := newManagerFixture(t, false)
	prior := "17 * * * * printf safe\n"
	if err := os.WriteFile(filepath.Join(f.root, "cron"), []byte(prior), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run("register"); err != nil {
		t.Fatalf("register: %v\n%s", err, out)
	}
	cron, err := os.ReadFile(filepath.Join(f.root, "cron"))
	if err != nil {
		t.Fatalf("no current-user cron installed: %v", err)
	}
	if !strings.Contains(string(cron), "check") || !strings.Contains(string(cron), f.runtime) {
		t.Fatalf("cron lost manager state: %s", cron)
	}
	if out, err := f.run("register"); err != nil {
		t.Fatalf("second register: %v\n%s", err, out)
	}
	cron, err = os.ReadFile(filepath.Join(f.root, "cron"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(cron), "gstop-managed:") != 1 {
		t.Fatalf("duplicate monitor: %s", cron)
	}
	if out, err := f.run("unregister"); err != nil {
		t.Fatalf("unregister: %v\n%s", err, out)
	}
	cron, err = os.ReadFile(filepath.Join(f.root, "cron"))
	if err != nil {
		t.Fatal(err)
	}
	if string(cron) != prior {
		t.Fatalf("unrelated cron entry changed: %q", cron)
	}
}

func TestManagerDoesNotOverwriteUnreadableCrontab(t *testing.T) {
	f := newManagerFixture(t, false)
	f.env = append(f.env, "GSTOP_FIXTURE_CRON_ERROR=permission denied")
	if out, err := f.run("register"); err == nil || !strings.Contains(out, "permission denied") {
		t.Fatalf("unreadable crontab did not produce an actionable failure: %v\n%s", err, out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "cron")); !os.IsNotExist(err) {
		t.Fatalf("overwrote crontab despite failed read: %v", err)
	}
}

func TestManagerCronKeepsDaemonIdentityAfterLogout(t *testing.T) {
	f := newManagerFixture(t, false)
	sessionRoot := filepath.Join(f.root, "login-session")
	sessionRuntime := filepath.Join(sessionRoot, "user-runtime")
	if err := os.MkdirAll(sessionRuntime, 0o700); err != nil {
		t.Fatal(err)
	}
	// Exercise the manager's default with a login-session runtime directory.
	f.env = append(f.env, "GSTOP_RUNTIME_DIR=", "XDG_RUNTIME_DIR="+sessionRuntime)
	if out, err := f.run("start"); err != nil {
		t.Fatalf("start in login session: %v\n%s", err, out)
	}
	before, err := os.ReadFile(filepath.Join(f.root, "child.pid"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.run("register"); err != nil {
		t.Fatalf("register in login session: %v\n%s", err, out)
	}
	cron, err := os.ReadFile(filepath.Join(f.root, "cron"))
	if err != nil {
		t.Fatal(err)
	}
	cronCommand := strings.TrimPrefix(strings.TrimSpace(string(cron)), "*/10 * * * * ")
	if cronCommand == strings.TrimSpace(string(cron)) {
		t.Fatalf("missing scheduled manager command: %q", cron)
	}
	// Logout removes the session runtime; its parent is no longer available to
	// this user's cron. A file blocks recreation even when tests run as root.
	if err := os.RemoveAll(sessionRoot); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sessionRoot, []byte("session is gone\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.env = append(f.env, "XDG_RUNTIME_DIR=")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", cronCommand)
	cmd.Env = f.env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("registered cron failed after logout: %v\n%s", err, out)
	}
	if out, err := f.run("status"); err != nil {
		t.Fatalf("foreground status lost cron's daemon identity: %v\n%s", err, out)
	}
	after, err := os.ReadFile(filepath.Join(f.state, "run", "gstop.pid"))
	if err != nil {
		t.Fatalf("persistent daemon identity is missing: %v", err)
	}
	if strings.SplitN(string(after), "\n", 2)[0] != string(before) {
		t.Fatalf("daemon identity changed after logout: previous PID %s, metadata %q", before, after)
	}
	started, err := os.ReadFile(filepath.Join(f.root, "starts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(started), "\n") != 1 {
		t.Fatalf("cron launched a second daemon after logout: %q", started)
	}
}

func TestManagerRejectsStartWithoutLinuxIdentity(t *testing.T) {
	f := newManagerFixture(t, false)
	f.env = append(f.env, "GSTOP_FIXTURE_OS=Darwin")
	if out, err := f.run("start"); err == nil {
		t.Fatalf("unsupported platform started unmanaged daemon:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(f.root, "child.pid")); !os.IsNotExist(err) {
		t.Fatalf("daemon was launched without supported identity validation: %v", err)
	}
}

func TestManagerSerializesConcurrentStarts(t *testing.T) {
	f := newManagerFixture(t, false)
	f.env = append(f.env, "GSTOP_FIXTURE_MODE=delayed-log", "GSTOP_START_TIMEOUT=5")
	first := f.command("start")
	firstResult := make(chan error, 1)
	go func() { _, err := first.CombinedOutput(); firstResult <- err }()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(f.runtime, "manage.lock")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("first start did not acquire lock")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if out, err := f.run("start"); err == nil || !strings.Contains(out, "in progress") {
		t.Fatalf("concurrent start was not serialized: %v\n%s", err, out)
	}
	if err := <-firstResult; err != nil {
		t.Fatalf("first startup failed: %v", err)
	}
	started, err := os.ReadFile(filepath.Join(f.root, "starts"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(started), "\n") != 1 {
		t.Fatalf("duplicate daemon launch: %q", started)
	}
}

func TestManagerCheckRestartsMissingOrStaleDataLogs(t *testing.T) {
	for _, missing := range []bool{true, false} {
		t.Run(fmt.Sprint("missing=", missing), func(t *testing.T) {
			f := newManagerFixture(t, true)
			if out, err := f.run("start"); err != nil {
				t.Fatalf("start: %v\n%s", err, out)
			}
			previous, err := os.ReadFile(filepath.Join(f.root, "child.pid"))
			if err != nil {
				t.Fatal(err)
			}
			if missing {
				err = os.RemoveAll(f.logdir)
			} else {
				old := time.Now().Add(-3 * time.Minute)
				err = os.Chtimes(filepath.Join(f.logdir, "gstoplog_fixture.log"), old, old)
			}
			if err != nil {
				t.Fatal(err)
			}
			if out, err := f.run("check"); err != nil {
				t.Fatalf("check: %v\n%s", err, out)
			}
			current, err := os.ReadFile(filepath.Join(f.root, "child.pid"))
			if err != nil {
				t.Fatal(err)
			}
			if string(current) == string(previous) {
				t.Fatal("unhealthy data log was treated as healthy")
			}
		})
	}
}

func TestManagerEscalatesOnlyUnchangedIdentity(t *testing.T) {
	for _, recycled := range []bool{false, true} {
		t.Run(fmt.Sprint("recycled=", recycled), func(t *testing.T) {
			f := newManagerFixture(t, false)
			f.env = append(f.env, "GSTOP_FIXTURE_MODE=ignore-term")
			if out, err := f.run("start"); err != nil {
				t.Fatalf("start: %v\n%s", err, out)
			}
			if recycled {
				f.env = append(f.env, "GSTOP_FIXTURE_RECYCLE_ON_TERM=1")
			}
			if out, err := f.run("stop"); err != nil {
				t.Fatalf("stop: %v\n%s", err, out)
			}
			signals := f.signals()
			if !strings.Contains(signals, "-TERM ") {
				t.Fatalf("no graceful stop attempted: %q", signals)
			}
			if strings.Contains(signals, "-KILL ") == recycled {
				t.Fatalf("wrong escalation for recycled=%v: %q", recycled, signals)
			}
		})
	}
}

// Executed only in a copied test binary launched by the fixture's run.sh.
func TestManagerDaemonHelper(t *testing.T) {
	root := os.Getenv("GSTOP_FIXTURE_ROOT")
	if root == "" {
		return
	}
	_ = os.Remove(filepath.Join(root, "term"))
	_ = os.Remove(filepath.Join(root, "kill"))
	if err := os.WriteFile(filepath.Join(root, "child.pid"), []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	started, err := os.OpenFile(filepath.Join(root, "starts"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fmt.Fprintln(started, os.Getpid())
	if closeErr := started.Close(); err != nil || closeErr != nil {
		t.Fatalf("record startup: %v %v", err, closeErr)
	}
	args := []string{os.Args[0]}
	for i, arg := range os.Args {
		if arg == "--" {
			args = append(args, os.Args[i+1:]...)
			break
		}
	}
	if err := os.WriteFile(filepath.Join(root, "child.args"), []byte(strings.Join(args, "\x00")+"\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("GSTOP_FIXTURE_MODE") == "exit" {
		fmt.Fprintln(os.Stderr, "fixture startup failure")
		os.Exit(7)
	}
	if os.Getenv("GSTOP_FIXTURE_MODE") == "delayed-log" {
		time.Sleep(time.Second)
	}
	if os.Getenv("GSTOP_FIXTURE_MODE") != "no-log" {
		logdir := os.Getenv("GSTOP_FIXTURE_LOGDIR")
		if err := os.MkdirAll(logdir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(logdir, "gstoplog_fixture.log"), []byte("fresh data\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(root, "active")); err != nil {
			return
		}
		if _, err := os.Stat(filepath.Join(root, "kill")); err == nil {
			return
		}
		if _, err := os.Stat(filepath.Join(root, "term")); err == nil && os.Getenv("GSTOP_FIXTURE_MODE") != "ignore-term" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}
