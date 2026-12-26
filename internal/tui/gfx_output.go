package tui

import (
	"fmt"
	"io"
	"strings"
	"sync"
)

// GraphicsOutput wraps the terminal stdout writer so Kitty/iTerm2 inline
// graphics are emitted immediately after each Bubble Tea frame write. This
// prevents Bubble Tea's renderer from overwriting image cells with spaces.
type GraphicsOutput struct {
	mu          sync.Mutex
	writer      io.Writer
	desired     []inlinePlacement
	activeIDs   []uint32
	transmitted map[uint32]string
	placed      map[uint32]inlinePlacement
}

// NewGraphicsOutput creates a GraphicsOutput wrapping writer.
func NewGraphicsOutput(writer io.Writer) *GraphicsOutput {
	if writer == nil {
		writer = io.Discard
	}
	return &GraphicsOutput{
		writer:      writer,
		transmitted: make(map[uint32]string),
		placed:      make(map[uint32]inlinePlacement),
	}
}

// Read delegates to the underlying writer when it implements io.Reader.
func (o *GraphicsOutput) Read(p []byte) (int, error) {
	if o == nil {
		return 0, io.EOF
	}
	if r, ok := o.writer.(io.Reader); ok {
		return r.Read(p)
	}
	return 0, io.EOF
}

// Close is a no-op so Bubble Tea shutdown does not close stdout.
func (o *GraphicsOutput) Close() error { return nil }

// Fd preserves the terminal file descriptor for TTY size and capability checks.
func (o *GraphicsOutput) Fd() uintptr {
	if o == nil {
		return ^uintptr(0)
	}
	if f, ok := o.writer.(interface{ Fd() uintptr }); ok {
		return f.Fd()
	}
	return ^uintptr(0)
}

// SetDesired records the inline placements for the current View() frame.
func (o *GraphicsOutput) SetDesired(placements []inlinePlacement) {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.desired = append(o.desired[:0], placements...)
}

// Write writes Bubble Tea's rendered bytes and immediately reconciles Kitty/iTerm2
// graphics placements on top of the flushed frame.
func (o *GraphicsOutput) Write(p []byte) (int, error) {
	if o == nil {
		return len(p), nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()

	n, err := o.writer.Write(p)
	if err != nil {
		return n, err
	}
	if len(o.desired) == 0 && len(o.activeIDs) == 0 {
		return n, nil
	}
	seq := o.reconcileLocked()
	if seq != "" {
		if _, gerr := io.WriteString(o.writer, seq); gerr != nil {
			return n, gerr
		}
	}
	return n, nil
}

// Clear deletes all active Kitty images and resets tracked placements.
func (o *GraphicsOutput) Clear() {
	if o == nil {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.desired = nil
	if len(o.activeIDs) > 0 {
		if seq := o.reconcileLocked(); seq != "" {
			_, _ = io.WriteString(o.writer, seq)
		}
	}
	clear(o.transmitted)
	clear(o.placed)
}

func (o *GraphicsOutput) reconcileLocked() string {
	active := make(map[uint32]struct{}, len(o.desired))
	nextIDs := make([]uint32, 0, len(o.desired))
	for _, pl := range o.desired {
		if pl.Protocol == ProtoKitty && pl.ImageID != 0 {
			active[pl.ImageID] = struct{}{}
			nextIDs = append(nextIDs, pl.ImageID)
		}
	}

	var b strings.Builder
	for _, id := range o.activeIDs {
		if _, keep := active[id]; !keep {
			fmt.Fprintf(&b, "\x1b_Ga=d,d=i,i=%d,q=2\x1b\\", id)
			delete(o.transmitted, id)
			delete(o.placed, id)
		}
	}
	for _, pl := range o.desired {
		if pl.Protocol == ProtoKitty && pl.ImageID != 0 {
			oldPl, hasOld := o.placed[pl.ImageID]
			moved := hasOld && (oldPl.X != pl.X || oldPl.Y != pl.Y || oldPl.Width != pl.Width || oldPl.Height != pl.Height)
			if prev, ok := o.transmitted[pl.ImageID]; ok && prev == pl.Text {
				if moved {
					fmt.Fprintf(&b, "\x1b_Ga=d,d=p,i=%d,p=1,q=2\x1b\\", pl.ImageID)
				}
				fmt.Fprintf(&b, "\x1b7\x1b[%d;%dH\x1b_Ga=p,i=%d,p=1,c=%d,r=%d,q=2\x1b\\\x1b8",
					pl.Y+1, pl.X+1, pl.ImageID, pl.Width, pl.Height)
			} else {
				if hasOld {
					fmt.Fprintf(&b, "\x1b_Ga=d,d=p,i=%d,p=1,q=2\x1b\\", pl.ImageID)
				}
				fmt.Fprintf(&b, "\x1b7\x1b[%d;%dH%s\x1b8", pl.Y+1, pl.X+1, pl.Text)
				o.transmitted[pl.ImageID] = pl.Text
			}
			o.placed[pl.ImageID] = pl
			continue
		}
		fmt.Fprintf(&b, "\x1b7\x1b[%d;%dH%s\x1b8", pl.Y+1, pl.X+1, pl.Text)
	}
	o.activeIDs = nextIDs
	return b.String()
}
