package tui

import (
	"os/exec"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/yeqown/go-qrcode/v2"
)

func displayWidth(s string) int {
	return ansi.StringWidth(s)
}

func centeredX(total, width int) int {
	if total <= width {
		return 0
	}
	return (total - width) / 2
}

// fitLine truncates or pads s with trailing spaces to exactly width display cells.
func fitLine(s string, width int) string {
	if width <= 0 {
		return ""
	}
	sw := ansi.StringWidth(s)
	if sw > width {
		s = ansi.Truncate(s, width, "")
		sw = ansi.StringWidth(s)
	}
	if sw < width {
		return s + strings.Repeat(" ", width-sw)
	}
	return s
}

func renderLine(style lipgloss.Style, text string, width int) string {
	if width <= 0 {
		return ""
	}
	return style.Render(fitLine(text, width))
}

// framePane renders a rounded-border pane of size w×h around innerLines without
// creating per-line lipgloss layers.
func framePane(title, rightBadge string, focused bool, w, h int, innerLines []string, styles renderStyles) string {
	if w < 2 || h < 2 {
		return ""
	}
	bs := styles.Border
	if focused {
		bs = styles.FocusedBorder
	}
	innerW := w - 2
	innerH := h - 2

	var b strings.Builder
	b.Grow(w * h * 2)

	// Top border: ╭─ Title ────[badge]─╮
	b.WriteString(bs.Render("╭"))
	used := 0
	if title != "" && innerW > 2 {
		b.WriteString(bs.Render("─"))
		used++
		maxTitle := innerW - used
		if rightBadge != "" {
			maxTitle -= displayWidth(rightBadge) + 2
		}
		if maxTitle > 0 {
			clipped := ansi.Truncate(title, maxTitle, "")
			b.WriteString(styles.Title.Render(clipped))
			used += displayWidth(clipped)
		}
	}
	badgeW := displayWidth(rightBadge)
	if rightBadge != "" && innerW-used >= badgeW+1 {
		fill := innerW - used - badgeW - 1
		if fill > 0 {
			b.WriteString(bs.Render(strings.Repeat("─", fill)))
		}
		b.WriteString(styles.Accent.Render(rightBadge))
		b.WriteString(bs.Render("─"))
	} else if innerW > used {
		b.WriteString(bs.Render(strings.Repeat("─", innerW-used)))
	}
	b.WriteString(bs.Render("╮"))

	// Body rows
	leftBar := bs.Render("│")
	rightBar := bs.Render("│")
	blankRow := strings.Repeat(" ", innerW)
	for i := 0; i < innerH; i++ {
		b.WriteByte('\n')
		b.WriteString(leftBar)
		if i < len(innerLines) {
			b.WriteString(fitLine(innerLines[i], innerW))
		} else {
			b.WriteString(blankRow)
		}
		b.WriteString(rightBar)
	}

	// Bottom border
	b.WriteByte('\n')
	b.WriteString(bs.Render("╰" + strings.Repeat("─", innerW) + "╯"))
	return b.String()
}

func wrapText(text string, width int) []string {
	if width <= 0 {
		return nil
	}
	if text == "" {
		return []string{""}
	}
	wrapped := ansi.Wrap(text, width, "")
	return strings.Split(wrapped, "\n")
}

func formatChatTimestamp(ms int64) string {
	if ms <= 0 {
		return ""
	}
	t := time.UnixMilli(ms).Local()
	now := time.Now().Local()
	if t.Year() == now.Year() && t.YearDay() == now.YearDay() {
		return t.Format("15:04")
	}
	return t.Format("Jan 2")
}

func connectionText(state int) string {
	switch state {
	case 1:
		return "Online"
	case 2:
		return "Reconnecting..."
	case 3:
		return "Offline"
	default:
		return "Connecting..."
	}
}

// qrMatrixWriter captures the boolean QR matrix from go-qrcode.
type qrMatrixWriter struct {
	bitmap [][]bool
}

func (w *qrMatrixWriter) Write(mat qrcode.Matrix) error {
	w.bitmap = mat.Bitmap()
	return nil
}

func (w *qrMatrixWriter) Close() error { return nil }

// renderQRHalfBlocks renders a QR code as compact Unicode half-blocks with a 2-module quiet zone.
func renderQRHalfBlocks(value string) ([]string, error) {
	code, err := qrcode.NewWith(value, qrcode.WithEncodingMode(qrcode.EncModeByte), qrcode.WithErrorCorrectionLevel(qrcode.ErrorCorrectionMedium))
	if err != nil {
		return nil, err
	}
	w := &qrMatrixWriter{}
	if err := code.Save(w); err != nil {
		return nil, err
	}
	n := len(w.bitmap)
	pad := 2
	cols := n + pad*2
	isDark := func(x, y int) bool {
		if x < pad || y < pad || x >= cols-pad || y >= cols-pad {
			return false
		}
		return w.bitmap[y-pad][x-pad]
	}
	cellStyle := lipgloss.NewStyle().Foreground(rgba(rgb{15, 15, 15})).Background(rgba(rgb{245, 245, 245}))
	var rows []string
	for y := 0; y < cols; y += 2 {
		var b strings.Builder
		for x := 0; x < cols; x++ {
			top := isDark(x, y)
			bot := y+1 < cols && isDark(x, y+1)
			switch {
			case top && bot:
				b.WriteRune('█')
			case top && !bot:
				b.WriteRune('▀')
			case !top && bot:
				b.WriteRune('▄')
			default:
				b.WriteRune(' ')
			}
		}
		rows = append(rows, cellStyle.Render(b.String()))
	}
	return rows, nil
}

func copyToClipboard(text string) bool {
	for _, cmd := range [][]string{
		{"wl-copy"},
		{"xclip", "-selection", "clipboard"},
		{"xsel", "--clipboard", "--input"},
	} {
		if path, err := exec.LookPath(cmd[0]); err == nil {
			c := exec.Command(path, cmd[1:]...)
			c.Stdin = strings.NewReader(text)
			if err := c.Run(); err == nil {
				return true
			}
		}
	}
	return false
}
