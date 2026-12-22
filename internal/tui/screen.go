package tui

import (
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gdamore/tcell/v2"

	"gstop/internal/model"
)

// BlockForever is passed to GetKey to wait indefinitely for a key, the analogue
// of curses timeout(-1).
const BlockForever time.Duration = -1

// Screen wraps a tcell screen as the app's single drawing/input surface, the
// analogue of the curses stdscr. Panels blit their pads onto it, and it delivers
// keypresses with a curses-style timeout.
type Screen struct {
	scr    tcell.Screen
	events chan tcell.Event
	done   chan struct{}

	quitMu        sync.RWMutex
	onGlobalQuit  func()
	quitRequested atomic.Bool
}

// NewScreen initialises the terminal: raw input, hidden cursor, and a background
// event pump. The caller must Close it to restore the terminal.
func NewScreen() (*Screen, error) {
	scr, err := tcell.NewScreen()
	if err != nil {
		return nil, fmt.Errorf("create screen: %w", err)
	}
	if err := scr.Init(); err != nil {
		return nil, fmt.Errorf("init screen: %w", err)
	}
	scr.SetStyle(baseStyle(model.PairNormal))
	scr.HideCursor()
	scr.Clear()

	s := &Screen{
		scr:    scr,
		events: make(chan tcell.Event, 16),
		done:   make(chan struct{}),
	}
	go s.pump()
	return s, nil
}

// pump forwards tcell events to the channel until the screen is finalised.
func (s *Screen) pump() {
	for {
		ev := s.scr.PollEvent()
		if ev == nil {
			return
		}
		if key, ok := ev.(*tcell.EventKey); ok {
			s.notifyQuit(mapKey(key))
		}
		select {
		case s.events <- ev:
		case <-s.done:
			return
		}
	}
}

// SetQuitHandler registers a process-wide q callback. The event-pump goroutine
// invokes it before forwarding the key to the current view, so q can cancel a
// synchronous database call even while the UI goroutine is inside that call.
func (s *Screen) SetQuitHandler(fn func()) {
	s.quitMu.Lock()
	s.onGlobalQuit = fn
	s.quitMu.Unlock()
}

func (s *Screen) notifyQuit(key Key) {
	if !key.IsRune('q') || !s.quitRequested.CompareAndSwap(false, true) {
		return
	}
	s.quitMu.RLock()
	fn := s.onGlobalQuit
	s.quitMu.RUnlock()
	if fn != nil {
		fn()
	}
}

// Close restores the terminal.
func (s *Screen) Close() {
	close(s.done)
	s.scr.Fini()
}

// Size returns the terminal width and height in cells.
func (s *Screen) Size() (width, height int) { return s.scr.Size() }

// Raw exposes the underlying tcell screen so a Pad can blit onto it.
func (s *Screen) Raw() tcell.Screen { return s.scr }

// Clear blanks the screen buffer.
func (s *Screen) Clear() { s.scr.Clear() }

// Show flushes the buffer to the terminal.
func (s *Screen) Show() { s.scr.Show() }

// Sync invalidates tcell's physical-screen cache and repaints the complete
// frame. The main dashboard uses it so a transient terminal write failure
// cannot leave cells marked clean while they are absent from the terminal.
func (s *Screen) Sync() { s.scr.Sync() }

// SetContent writes a single styled rune, used by the inline prompt helpers.
func (s *Screen) SetContent(x, y int, r rune, style model.Style) {
	s.scr.SetContent(x, y, r, nil, toTcell(style))
}

// SetString writes styled text starting at (x, y).
func (s *Screen) SetString(x, y int, text string, style model.Style) {
	col := x
	for _, r := range text {
		s.scr.SetContent(col, y, r, nil, toTcell(style))
		col++
	}
}

// GetKey waits up to timeout for a keypress, returning ok=false on timeout. A
// negative timeout (BlockForever) waits indefinitely. Resize events are absorbed
// and redraw the screen, continuing to wait, matching curses' getch behaviour of
// only returning on real input.
func (s *Screen) GetKey(timeout time.Duration) (Key, bool) {
	var deadline <-chan time.Time
	if timeout >= 0 {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		deadline = timer.C
	}
	for {
		if s.quitRequested.Load() {
			return Key{Kind: KeyRune, Rune: 'q'}, true
		}
		select {
		case ev := <-s.events:
			switch e := ev.(type) {
			case *tcell.EventKey:
				key := mapKey(e)
				s.notifyQuit(key)
				return key, true
			case *tcell.EventResize:
				s.scr.Sync()
				// keep waiting for an actual key
			}
		case <-deadline:
			return Key{}, false
		}
	}
}

// FlushInput drains any buffered input events, matching curses.flushinp used to
// discard type-ahead after handling a command.
func (s *Screen) FlushInput() {
	for {
		select {
		case event := <-s.events:
			if key, ok := event.(*tcell.EventKey); ok {
				s.notifyQuit(mapKey(key))
			}
		default:
			return
		}
	}
}
