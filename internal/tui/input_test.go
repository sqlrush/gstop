package tui

import (
	"testing"
	"time"

	"github.com/gdamore/tcell/v2"
)

func promptScreen(t *testing.T, events ...*tcell.EventKey) *Screen {
	t.Helper()
	raw := tcell.NewSimulationScreen("UTF-8")
	if err := raw.Init(); err != nil {
		t.Fatal(err)
	}
	raw.SetSize(140, 10)
	t.Cleanup(raw.Fini)
	screen := &Screen{scr: raw, events: make(chan tcell.Event, 16), done: make(chan struct{})}
	for _, event := range events {
		screen.events <- event
	}
	return screen
}

func TestNumberPromptPropagatesQuit(t *testing.T) {
	screen := promptScreen(t, tcell.NewEventKey(tcell.KeyRune, '1', 0), tcell.NewEventKey(tcell.KeyRune, 'q', 0))
	quit := false
	done := make(chan int, 1)
	go func() { done <- GetInputNumber(screen, 0, 0, func() { quit = true }) }()
	select {
	case number := <-done:
		if number != 0 || !quit {
			t.Fatalf("number=%d quit=%t", number, quit)
		}
	case <-time.After(time.Second):
		t.Fatal("q was consumed inside number prompt")
	}
}

func TestConfirmationQuitNeverConfirmsEarlierYes(t *testing.T) {
	screen := promptScreen(t, tcell.NewEventKey(tcell.KeyRune, 'y', 0), tcell.NewEventKey(tcell.KeyRune, 'q', 0))
	quit := false
	done := make(chan bool, 1)
	go func() {
		done <- TerminateConfirmTarget(screen, 0, 0, "PID=7 USER=alice DB=sales", func() { quit = true })
	}()
	select {
	case confirmed := <-done:
		if confirmed || !quit {
			t.Fatalf("confirmed=%t quit=%t", confirmed, quit)
		}
	case <-time.After(time.Second):
		t.Fatal("q was consumed inside confirmation")
	}
}

func TestConfirmationShowsTargetAndAcceptsExplicitYesEnter(t *testing.T) {
	screen := promptScreen(t, tcell.NewEventKey(tcell.KeyRune, 'y', 0), tcell.NewEventKey(tcell.KeyEnter, 0, 0))
	if !TerminateConfirmTarget(screen, 0, 0, "PID=7 USER=alice DB=sales") {
		t.Fatal("explicit y + Enter did not confirm")
	}
	if got, _, _, _ := screen.Raw().GetContent(0, 0); got != 'P' {
		t.Fatal("target identity missing")
	}
}

func TestConfirmationTargetKeepsPromptOnLastScreenRows(t *testing.T) {
	screen := promptScreen(t, tcell.NewEventKey(tcell.KeyEscape, 0, 0))
	screen.Raw().(tcell.SimulationScreen).SetSize(140, 2)
	if TerminateConfirmTarget(screen, 0, 9, "PID=7 USER=alice DB=sales") {
		t.Fatal("Escape confirmed termination")
	}
	if got, _, _, _ := screen.Raw().GetContent(0, 0); got != 'P' {
		t.Fatal("target was off-screen")
	}
	if got, _, _, _ := screen.Raw().GetContent(0, 1); got != 'C' {
		t.Fatal("confirmation was off-screen")
	}
}

func TestQuitSurvivesFlushAndNestedInput(t *testing.T) {
	screen := promptScreen(t, tcell.NewEventKey(tcell.KeyRune, 'x', 0), tcell.NewEventKey(tcell.KeyRune, 'q', 0))
	calls := 0
	screen.SetQuitHandler(func() { calls++ })
	screen.FlushInput()
	for i := 0; i < 3; i++ {
		key, ok := screen.GetKey(0)
		if !ok || !key.IsRune('q') {
			t.Fatalf("nested read lost quit: key=%+v ok=%t", key, ok)
		}
	}
	screen.notifyQuit(Key{Kind: KeyRune, Rune: 'q'})
	if calls != 1 {
		t.Fatalf("global quit called %d times", calls)
	}
}
