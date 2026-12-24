package tui

import "image"

type LayoutMode uint8

const (
	LayoutTooSmall LayoutMode = iota
	LayoutNarrow
	LayoutNormal
	LayoutWide
)

type Focus uint8

const (
	FocusChats Focus = iota
	FocusConversation
	FocusComposer
	FocusDetails
)

type ViewLayout struct {
	Mode         LayoutMode
	Status       image.Rectangle
	Chats        image.Rectangle
	Conversation image.Rectangle
	Details      image.Rectangle
}

func ComputeLayout(width, height int, details bool, focus Focus) ViewLayout {
	if width <= 0 || height <= 0 {
		return ViewLayout{Mode: LayoutTooSmall}
	}
	mode := layoutMode(width, height)
	layout := ViewLayout{
		Mode:   mode,
		Status: image.Rect(0, 0, width, 1),
	}
	body := image.Rect(0, 1, width, height)

	switch mode {
	case LayoutWide:
		layout.Chats = image.Rect(0, 1, 32, height)
		if details {
			layout.Conversation = image.Rect(32, 1, width-32, height)
			layout.Details = image.Rect(width-32, 1, width, height)
		} else {
			layout.Conversation = image.Rect(32, 1, width, height)
		}
	case LayoutNormal:
		if details {
			layout.Details = body
		} else {
			layout.Chats = image.Rect(0, 1, 30, height)
			layout.Conversation = image.Rect(30, 1, width, height)
		}
	case LayoutNarrow:
		if details {
			layout.Details = body
		} else if focus == FocusChats {
			layout.Chats = body
		} else {
			layout.Conversation = body
		}
	}

	return layout
}

func layoutMode(width, height int) LayoutMode {
	if width < minimumWidth || height < minimumHeight {
		return LayoutTooSmall
	}
	if width >= 120 && height >= 24 {
		return LayoutWide
	}
	if width >= 80 && height >= 20 {
		return LayoutNormal
	}
	return LayoutNarrow
}
