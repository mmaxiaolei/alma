package herdrtranscript

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestAgyResumeFromOpenLogDarwin covers the bug where a fresh agy pane runs
// /resume on a conversation already open in another agy instance: flock fails
// so agy holds no presence/<id>.lock fd, yet its own open log/cli-*.log
// immediately logs "Streaming conversation <id>".
func TestAgyResumeFromOpenLogDarwin(t *testing.T) {
	agyResetForTest()
	t.Cleanup(agyResetForTest)

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "custom-agy")
	logDir := filepath.Join(data, "log")
	if err := os.MkdirAll(logDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ownLog := filepath.Join(logDir, "cli-20270101_170256.log")
	otherLog := filepath.Join(logDir, "cli-20270101_170300.log")
	convA := "1c0cc43a-556d-4663-963c-8cf698520904"
	convB := "39251ad3-ecb1-4bbe-96cd-3b917d8edae9"
	convOther := "aaaaaaaa-1111-4222-8333-444455556666"

	write := func(p, s string) {
		t.Helper()
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	appendFile := func(p, s string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	// Brand-new agy (pid 9794) before /resume; also holds another PID's log fd (must be ignored).
	write(ownLog, "I0101 17:02:56.477010 50 server.go:3993] Starting language server process with pid 9794\n")
	write(otherLog, "I0101 17:03:00.100000 50 server.go:3993] Starting language server process with pid 51247\n"+
		"I0101 17:03:00.200000 50 conversation_manager.go:1973] Streaming conversation "+convOther+"\n")

	lsofOut := "p9794\nf3\nn" + ownLog + "\nf4\nn" + otherLog + "\n"
	scan := func() AgyLook {
		s := AgyScan{
			GOOS: "darwin",
			Run: func(name string, args ...string) string {
				switch name {
				case "pgrep":
					return "9794\n"
				case "lsof":
					return lsofOut
				case "ps":
					return "  9794 /opt/homebrew/bin/antigravity HC_TERMINAL_ID=t8t\n"
				}
				return ""
			},
			Now:    func() float64 { return 10_000 },
			Home:   filepath.Join(dir, "home"),
			Getenv: func(string) string { return "" },
		}
		return AgyConversations(s, nil)
	}

	// 1. Before /resume: pane recognized, no conversation (and other PID's log ignored).
	l := scan()
	if !l.HasPane("hc:t8t") {
		t.Fatalf("expected hc:t8t in panes: %+v", l)
	}
	if id, ok := l.Conversation("hc:t8t"); ok || id != "" {
		t.Fatalf("expected no conversation before /resume, got %q", id)
	}

	// 2. After /resume selects convA (no presence lock): immediately resolves convA and records custom data dir.
	appendFile(ownLog, "I0101 17:03:19.159610 1379 conversation_manager.go:1973] Streaming conversation "+convA+"\n")
	l = scan()
	if id, ok := l.Conversation("hc:t8t"); !ok || id != convA {
		t.Fatalf("after /resume convA: got (%q, %v), want (%q, true)", id, ok, convA)
	}
	if dirs := AgyDataDirs(filepath.Join(dir, "home"), func(string) string { return "" }); !slices.Contains(dirs, data) {
		t.Fatalf("expected custom data dir %s recorded in AgyDataDirs: %v", data, dirs)
	}

	// 3. Switching via /resume to convB (Stopping + Streaming in same chunk): switches to convB.
	appendFile(ownLog, "I0101 17:04:01.000000 1778 conversation_manager.go:1865] Stopping conversation stream\n"+
		"I0101 17:04:01.001000 1778 conversation_manager.go:1973] Streaming conversation "+convB+"\n")
	l = scan()
	if id, ok := l.Conversation("hc:t8t"); !ok || id != convB {
		t.Fatalf("after /resume convB: got (%q, %v), want (%q, true)", id, ok, convB)
	}

	// 4. Leaving via /new (Stopping conversation stream with no new Streaming): clears live conversation.
	appendFile(ownLog, "I0101 17:05:00.000000 1778 conversation_manager.go:1865] Stopping conversation stream\n")
	l = scan()
	if id, ok := l.Conversation("hc:t8t"); ok || id != "" {
		t.Fatalf("after /new stop: expected no conversation, got (%q, %v)", id, ok)
	}

	// 5. If presence lock exists for stale convA while own log streams convB, own log wins.
	staleLock := filepath.Join(data, "presence", convA+".lock")
	if err := os.MkdirAll(filepath.Dir(staleLock), 0o755); err != nil {
		t.Fatal(err)
	}
	write(staleLock, "")
	appendFile(ownLog, "I0101 17:06:00.000000 1778 conversation_manager.go:1973] Streaming conversation "+convB+"\n")
	lsofOut = "p9794\nf3\nn" + ownLog + "\nf5\nn" + staleLock + "\n"
	l = scan()
	if id, ok := l.Conversation("hc:t8t"); !ok || id != convB {
		t.Fatalf("live log should override stale presence lock: got (%q, %v), want (%q, true)", id, ok, convB)
	}
}

func TestAgyResumeFromOpenLogLinux(t *testing.T) {
	agyResetForTest()
	t.Cleanup(agyResetForTest)

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data := filepath.Join(dir, "agy-data")
	logFile := filepath.Join(data, "log", "cli-20270101_170256.log")
	if err := os.MkdirAll(filepath.Dir(logFile), 0o755); err != nil {
		t.Fatal(err)
	}
	conv := "1c0cc43a-556d-4663-963c-8cf698520904"
	content := "I0101 17:02:56.477010 50 server.go:3993] Starting language server process with pid 201\n" +
		"I0101 17:03:19.159610 1379 conversation_manager.go:1973] Streaming conversation " + strings.ToUpper(conv) + "\n"
	if err := os.WriteFile(logFile, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	proc := filepath.Join(dir, "proc")
	pdir := filepath.Join(proc, "201")
	if err := os.MkdirAll(filepath.Join(pdir, "fd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pdir, "environ"), []byte("HC_TERMINAL_ID=t9\x00"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(logFile, filepath.Join(pdir, "fd", "7")); err != nil {
		t.Fatal(err)
	}

	l := AgyConversations(AgyScan{
		GOOS:   "linux",
		Run:    func(name string, args ...string) string { return "201\n" },
		Proc:   proc,
		Home:   filepath.Join(dir, "home"),
		Getenv: func(string) string { return "" },
	}, nil)
	if id, ok := l.Conversation("hc:t9"); !ok || id != conv {
		t.Fatalf("linux /proc log fallback: got (%q, %v), want (%q, true)", id, ok, conv)
	}
}

func TestAgySessionsUpdatesAfterResume(t *testing.T) {
	agyResetForTest()
	t.Cleanup(agyResetForTest)

	conv := "1c0cc43a-556d-4663-963c-8cf698520904"
	var cur AgyLook
	cur.addPane("hc:t8t")
	changes := 0
	var tick func()
	s := NewAgySessions(func() { changes++ }, AgySessionsOpts{
		Look:   func() AgyLook { return cur },
		Recent: func() []AgyRecent { return nil },
		Now:    func() float64 { return 1_000 },
		Spawn:  func(f func()) { f() },
		After: func(_ time.Duration, f func()) func() {
			tick = f
			return func() { tick = nil }
		},
	})
	s.Panes([]AgyPane{{ID: "hc:t8t", Cwd: "/proj/xcost"}})
	if _, ok := s.Get("hc:t8t"); ok {
		t.Fatalf("expected no session before /resume")
	}

	// Simulate /resume detected on next tick.
	cur.setConversation("hc:t8t", conv)
	if tick == nil {
		t.Fatal("expected scheduled next tick")
	}
	tick()
	f, ok := s.Get("hc:t8t")
	if !ok || !f.Sure || f.ID != conv || changes != 1 {
		t.Fatalf("after /resume tick: got (%+v, %v), changes=%d", f, ok, changes)
	}
}
