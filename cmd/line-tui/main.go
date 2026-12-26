package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"syscall"

	tea "charm.land/bubbletea/v2"
	"github.com/zylen-det/line-tui/internal/backend"
	"github.com/zylen-det/line-tui/internal/session"
	"github.com/zylen-det/line-tui/internal/tui"
	"github.com/zylen-det/line-tui/pkg/line"
)

var version = "dev"

func main() {
	os.Exit(run())
}

func selectStore(mode string) (session.Store, error) {
	switch mode {
	case "file":
		return session.FileStore{}, nil
	case "keychain":
		return session.KeychainStore{}, nil
	default:
		return nil, fmt.Errorf("unknown storage %q (expected file or keychain)", mode)
	}
}

func run() int {
	showVersion := flag.Bool("version", false, "print version and exit")
	storageMode := flag.String("storage", "file", "session storage backend: file or keychain")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "line-tui — LINE terminal UI (LEGY-only, pure Go)\n\nUsage:\n  line-tui [flags]\n\nFlags:\n")
		flag.PrintDefaults()
		fmt.Fprintf(os.Stderr, "\nEnvironment:\n  LINE_TUI_IMAGE_PROTOCOL  Image protocol: auto (default), kitty, iterm2, halfblocks\n  LINE_TUI_IMAGE_QUALITY   Image quality: efficient, balanced (default), high, original\n")
	}
	flag.Parse()
	if *showVersion {
		fmt.Printf("line-tui %s\n", version)
		return 0
	}

	store, err := selectStore(*storageMode)
	if err != nil {
		fmt.Fprintf(os.Stderr, "line-tui: %v\n", err)
		return 2
	}

	// Keep upstream protocol/login diagnostics out of the terminal UI.
	log.SetOutput(io.Discard)

	unlockWatch, err := session.WatchLock()
	if err != nil {
		fmt.Fprintf(os.Stderr, "line-tui: %v\n", err)
		return 1
	}
	defer unlockWatch()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	mgr := session.NewManager(store)
	mgr.LoginTransport = line.TransportLEGY
	svc := backend.NewLineService(mgr, session.Lock)
	if histDir, err := backend.DefaultHistoryDir(); err == nil {
		svc.SetHistoryStore(backend.NewHistoryStore(histDir))
	}

	gfxOut := tui.NewGraphicsOutput(os.Stdout)
	defer gfxOut.Clear()
	model := tui.NewAppModel(ctx, svc)
	model.SetGraphicsOutput(gfxOut)
	p := tea.NewProgram(model, tea.WithContext(ctx), tea.WithOutput(gfxOut))
	if _, err := p.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "line-tui: %v\n", err)
		return 1
	}
	return 0
}
