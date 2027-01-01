package app

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/yetone/alma/desktop-native/internal/herdr"
	"github.com/yetone/alma/desktop-native/internal/theme"
)

const testAgyResumeScreen = `────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
>
────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────
   CLI    Other   (tab to cycle)

  Conversations
  Type to search conversations...  (type title:<query> to filter by title)
> Modify Fork Bundle ID                                                                 alma     290 steps        2m ago
  Modern Expense Tracker App Development                                               xcost     468 steps        6h ago
  Project Security and Privacy Analysis                                                          114 steps        6h ago
  Local Compilation And Testing                                                         alma     200 steps       15h ago
  [1-10 of 72 items]

Keyboard: ↑/↓ Navigate  ←/→ Page  ctrl+f Grouped View  enter Select  f2 Rename  f4 Delete  tab Switch Tab
  esc Go back / Clear search

                                                                                              auto · Gemini Neon · xhigh
`

const testClaudeToggleScreen = `────────────────────────────────────────────────────────────────────────
 Teach auto mode about your environment?

 ❯ How you use Claude here                 ‹ Mixed ›
   Also scan shell history                 true

 ↑/↓ navigate · ←/→ change · Enter select · Esc cancel
`

func startMockHerdrPromptServer(t *testing.T, initialScreen string, onSend func(keys []string) string) (*httptest.Server, func() [][]string) {
	t.Helper()
	var mu sync.Mutex
	curScreen := initialScreen
	var sends [][]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Method string `json:"method"`
			Params struct {
				Keys []string `json:"keys"`
			} `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("content-type", "application/json")
		switch req.Method {
		case "pane.read":
			mu.Lock()
			s := curScreen
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"read": map[string]any{"text": s}}})
		case "pane.send_keys":
			keys := append([]string(nil), req.Params.Keys...)
			mu.Lock()
			sends = append(sends, keys)
			if onSend != nil {
				curScreen = onSend(keys)
			}
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"ok": true}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"ok": true}})
		}
	}))
	t.Cleanup(srv.Close)

	getSends := func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		out := make([][]string, len(sends))
		for i := range sends {
			out[i] = append([]string(nil), sends[i]...)
		}
		return out
	}
	return srv, getSends
}

func waitForSends(t *testing.T, getSends func() [][]string, wantCount int) [][]string {
	t.Helper()
	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if got := getSends(); len(got) >= wantCount {
			return got
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %d pane.send_keys calls (got %v)", wantCount, getSends())
	return nil
}

// TestHdcAgyResumeClickSelectsSessionNotNextPage verifies that agy /resume
// conversation rows render their right-hand metadata via PromptOption.Meta and
// clicking a row sends Enter (with optional ↑/↓ moves) instead of "right"
// (which jumps to the next page in agy /resume).
func TestHdcAgyResumeClickSelectsSessionNotNextPage(t *testing.T) {
	srv, getSends := startMockHerdrPromptServer(t, testAgyResumeScreen, func([]string) string {
		return "────────────────────────────────────────────────────────────\n>\n────────────────────────────────────────────────────────────\n? for shortcuts\n"
	})

	var uiMu sync.Mutex
	a := New()
	t.Cleanup(a.Close)
	a.post = func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}
	ps := &hdcPaneSt{
		sel: &hdcSel{
			HostID:  "local",
			Backend: herdr.NewChatBackend("local", srv.URL),
			Pane:    herdr.ChatPane{ID: "p2", Agent: "agy", AgentStatus: "idle"},
		},
		prompt:  hdcPromptSt{gen: 1, mounted: true},
		effects: map[string]*hdcEffect{},
	}
	t.Cleanup(ps.stopEffects)

	prompt := ps.readPrompt(testAgyResumeScreen)
	if prompt == nil {
		t.Fatal("readPrompt returned nil for agy /resume screen")
	}
	if prompt.Question == nil || *prompt.Question != "Conversations" {
		t.Fatalf("question = %v, want Conversations", prompt.Question)
	}
	if len(prompt.Options) != 4 {
		t.Fatalf("got %d options (%+v), want 4", len(prompt.Options), prompt.Options)
	}
	for i, o := range prompt.Options {
		if o.Value != "" {
			t.Fatalf("option %d has Value=%q; agy /resume rows must use Meta so clicks select instead of paging", i, o.Value)
		}
		if o.Meta == "" {
			t.Fatalf("option %d has empty Meta", i)
		}
	}

	ps.prompt.screen = testAgyResumeScreen
	ps.prompt.prompt = prompt
	p := theme.Light()

	tt := ui.NewTester(func(c *ui.Context) {
		uiMu.Lock()
		defer uiMu.Unlock()
		ui.Column(c.Key("root")).FillWidth().Padding(12).Children(func() {
			a.hdcPromptBanner(c, p, ps, func() {})
		})
	}, 680, 480)
	tt.Frame()

	// Verify both the session title and its right-hand metadata render visibly.
	texts := tt.Texts()
	for _, wantText := range []string{
		"Conversations",
		"Modify Fork Bundle ID",
		"alma · 290 steps · 2m ago",
		"114 steps · 6h ago",
	} {
		if !slices.Contains(texts, wantText) {
			t.Fatalf("rendered texts %q missing %q", texts, wantText)
		}
	}

	// Click the 3rd conversation ("Project Security and Privacy Analysis"):
	// cursor starts on row 0, so it must send down, down, enter — never "right".
	if err := tt.Click("Project Security and Privacy Analysis"); err != nil {
		t.Fatalf("third conversation button not clicked: %v", err)
	}
	tt.Frame()

	sends := waitForSends(t, getSends, 1)
	want := []string{"down", "down", "enter"}
	if !slices.Equal(sends[0], want) {
		t.Fatalf("clicking 3rd agy /resume row sent %v, want %v", sends[0], want)
	}
}

// TestHdcAgyResumeEnterSelectsSessionNotNextPage verifies that pressing ↓ then
// Enter on agy /resume (via ux1HerdrPromptKey -> hdcPromptKey) sends
// down+enter instead of "right".
func TestHdcAgyResumeEnterSelectsSessionNotNextPage(t *testing.T) {
	srv, getSends := startMockHerdrPromptServer(t, testAgyResumeScreen, func([]string) string {
		return "────────────────────────────────────────────────────────────\n>\n────────────────────────────────────────────────────────────\n? for shortcuts\n"
	})

	var uiMu sync.Mutex
	a := New()
	t.Cleanup(a.Close)
	a.post = func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}
	ps := &hdcPaneSt{
		sel: &hdcSel{
			HostID:  "local",
			Backend: herdr.NewChatBackend("local", srv.URL),
			Pane:    herdr.ChatPane{ID: "p2", Agent: "agy", AgentStatus: "idle"},
		},
		barShown: "prompt",
		prompt: hdcPromptSt{
			gen:     1,
			mounted: true,
			shownAt: ux1Now().Add(-ux1TypingGuard - time.Second),
		},
		effects: map[string]*hdcEffect{},
	}
	t.Cleanup(ps.stopEffects)

	ps.prompt.screen = testAgyResumeScreen
	ps.prompt.prompt = ps.readPrompt(testAgyResumeScreen)
	if ps.prompt.prompt == nil {
		t.Fatal("readPrompt returned nil for agy /resume screen")
	}

	uiMu.Lock()
	if !a.ux1HerdrPromptKey(ps, ui.KeyDown, 0, "") {
		uiMu.Unlock()
		t.Fatal("ux1HerdrPromptKey(KeyDown) returned false")
	}
	if !a.ux1HerdrPromptKey(ps, ui.KeyEnter, 0, "") {
		uiMu.Unlock()
		t.Fatal("ux1HerdrPromptKey(KeyEnter) returned false")
	}
	uiMu.Unlock()

	sends := waitForSends(t, getSends, 1)
	want := []string{"down", "enter"}
	if !slices.Equal(sends[0], want) {
		t.Fatalf("Down+Enter on agy /resume sent %v, want %v", sends[0], want)
	}
	if slices.Contains(sends[0], "right") {
		t.Fatalf("agy /resume must never send right on Enter: %v", sends[0])
	}
}

// TestHdcPromptToggleFieldStillCyclesRight ensures real toggle fields
// (Claude Code's "‹ Mixed ›" and "true"/"false" rows) still keep o.Value and
// cycle with "right" on click/Enter.
func TestHdcPromptToggleFieldStillCyclesRight(t *testing.T) {
	srv, getSends := startMockHerdrPromptServer(t, testClaudeToggleScreen, func([]string) string {
		return strings.Replace(testClaudeToggleScreen, "‹ Mixed ›", "‹ Work ›", 1)
	})

	var uiMu sync.Mutex
	a := New()
	t.Cleanup(a.Close)
	a.post = func(fn func()) {
		uiMu.Lock()
		defer uiMu.Unlock()
		fn()
	}
	ps := &hdcPaneSt{
		sel: &hdcSel{
			HostID:  "local",
			Backend: herdr.NewChatBackend("local", srv.URL),
			Pane:    herdr.ChatPane{ID: "p3", Agent: "claude", AgentStatus: "idle"},
		},
		prompt:  hdcPromptSt{gen: 1, mounted: true},
		effects: map[string]*hdcEffect{},
	}
	t.Cleanup(ps.stopEffects)

	prompt := ps.readPrompt(testClaudeToggleScreen)
	if prompt == nil || len(prompt.Options) != 2 {
		t.Fatalf("unexpected toggle prompt: %+v", prompt)
	}
	if prompt.Options[0].Value != "Mixed" || !prompt.Options[0].Cycles {
		t.Fatalf("option 0 = %+v, want Value=Mixed Cycles=true", prompt.Options[0])
	}
	if prompt.Options[1].Value != "true" {
		t.Fatalf("option 1 = %+v, want Value=true", prompt.Options[1])
	}

	ps.prompt.screen = testClaudeToggleScreen
	ps.prompt.prompt = prompt
	p := theme.Light()

	tt := ui.NewTester(func(c *ui.Context) {
		uiMu.Lock()
		defer uiMu.Unlock()
		ui.Column(c.Key("root")).FillWidth().Padding(12).Children(func() {
			a.hdcPromptBanner(c, p, ps, func() {})
		})
	}, 680, 480)
	tt.Frame()

	if err := tt.Click("How you use Claude here"); err != nil {
		t.Fatalf("toggle field button not clicked: %v", err)
	}
	tt.Frame()

	sends := waitForSends(t, getSends, 1)
	want := []string{"right"}
	if !slices.Equal(sends[0], want) {
		t.Fatalf("clicking toggle field sent %v, want %v", sends[0], want)
	}
}
