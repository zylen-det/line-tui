package tui

import (
	"image/color"

	"charm.land/lipgloss/v2"
)

const (
	minimumWidth  = 60
	minimumHeight = 18
)

type rgb struct {
	r, g, b uint8
}

// Palette matching telegram-tui's exact visual theme.
var (
	panelColor         = rgb{21, 24, 28}
	selectedColor      = rgb{38, 48, 55}
	borderColor        = rgb{92, 103, 111}
	focusedBorderColor = rgb{73, 176, 196}
	textColor          = rgb{225, 230, 232}
	mutedTextColor     = rgb{145, 155, 160}
	accentColor        = rgb{111, 202, 162}
	warningColor       = rgb{231, 181, 85}
	errorColor         = rgb{230, 106, 111}
	offlineColor       = errorColor
)

// Sender accent palette (IDs 0..6, matching Telegram Android-style palette).
var senderPalette = [7]rgb{
	{225, 112, 118}, // 0: coral red
	{237, 155, 86},  // 1: orange
	{166, 149, 231}, // 2: violet
	{123, 200, 98},  // 3: green
	{101, 191, 209}, // 4: cyan
	{106, 168, 229}, // 5: blue
	{229, 121, 173}, // 6: pink
}

type renderStyles struct {
	Base, Panel, Muted, Emphasis, Accent lipgloss.Style
	Border, FocusedBorder, Title         lipgloss.Style
	Warning, Error, Selected             lipgloss.Style
	SelectedEmphasis, SelectedMuted      lipgloss.Style
	SelectedAccent                       lipgloss.Style
	Sender                               [7]lipgloss.Style
	Dim                                  bool
}

var (
	cachedNormalStyles = newRenderStyles(false)
	cachedDimStyles    = newRenderStyles(true)
)

func stylesFor(dim bool) renderStyles {
	if dim {
		return cachedDimStyles
	}
	return cachedNormalStyles
}

func newRenderStyles(dim bool) renderStyles {
	selBg := rgba(selectedColor)
	s := renderStyles{
		Base:             lipgloss.NewStyle().Foreground(rgba(textColor)),
		Panel:            lipgloss.NewStyle().Foreground(rgba(textColor)),
		Muted:            lipgloss.NewStyle().Foreground(rgba(mutedTextColor)),
		Emphasis:         lipgloss.NewStyle().Foreground(rgba(textColor)).Bold(true),
		Accent:           lipgloss.NewStyle().Foreground(rgba(accentColor)).Bold(true),
		Border:           lipgloss.NewStyle().Foreground(rgba(borderColor)),
		FocusedBorder:    lipgloss.NewStyle().Foreground(rgba(focusedBorderColor)),
		Title:            lipgloss.NewStyle().Foreground(rgba(textColor)).Bold(true),
		Warning:          lipgloss.NewStyle().Foreground(rgba(warningColor)),
		Error:            lipgloss.NewStyle().Foreground(rgba(errorColor)),
		Selected:         lipgloss.NewStyle().Foreground(rgba(textColor)).Background(selBg),
		SelectedEmphasis: lipgloss.NewStyle().Foreground(rgba(textColor)).Background(selBg).Bold(true),
		SelectedMuted:    lipgloss.NewStyle().Foreground(rgba(mutedTextColor)).Background(selBg),
		SelectedAccent:   lipgloss.NewStyle().Foreground(rgba(accentColor)).Background(selBg).Bold(true),
		Dim:              dim,
	}
	for i, c := range senderPalette {
		s.Sender[i] = lipgloss.NewStyle().Foreground(rgba(c)).Bold(true)
	}
	if dim {
		s.Base = s.Base.Faint(true)
		s.Panel = s.Panel.Faint(true)
		s.Muted = s.Muted.Faint(true)
		s.Emphasis = s.Emphasis.Faint(true)
		s.Accent = s.Accent.Faint(true)
		s.Border = s.Border.Faint(true)
		s.FocusedBorder = s.FocusedBorder.Faint(true)
		s.Title = s.Title.Faint(true)
		s.Warning = s.Warning.Faint(true)
		s.Error = s.Error.Faint(true)
		s.Selected = s.Selected.Faint(true)
		s.SelectedEmphasis = s.SelectedEmphasis.Faint(true)
		s.SelectedMuted = s.SelectedMuted.Faint(true)
		s.SelectedAccent = s.SelectedAccent.Faint(true)
		for i := range s.Sender {
			s.Sender[i] = s.Sender[i].Faint(true)
		}
	}
	return s
}

func rgba(v rgb) color.RGBA {
	return color.RGBA{R: v.r, G: v.g, B: v.b, A: 255}
}

func (s renderStyles) senderStyle(accentID int32) lipgloss.Style {
	idx := int(accentID)
	if idx < 0 || idx >= len(s.Sender) {
		idx = 0
	}
	return s.Sender[idx]
}
