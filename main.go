package main

import (
	"context"
	"embed"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"

	"suox/internal/mcp"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed build/appicon.png
var appIcon []byte

const (
	windowMinWidth  = 720
	windowMinHeight = 480
)

func runMCPCommand(args []string) int {
	fs := flag.NewFlagSet("suox mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	configDir := fs.String("config-dir", "", "Override SuoX configuration directory (default: ~/.config/suox or $SUOX_CONFIG_DIR)")
	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Usage: suox mcp [--config-dir PATH]\n\n")
		fmt.Fprintf(os.Stderr, "Runs the SuoX MCP stdio server and attaches to the live SuoX GUI Control Owner.\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}

	appDir := strings.TrimSpace(*configDir)
	if appDir == "" {
		appDir = resolveAppDirReadOnly()
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := mcp.NewServer(appVersion, mcp.DefaultOwnerInvoker(appDir))
	if err := srv.Serve(ctx, os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
		fmt.Fprintf(os.Stderr, "suox mcp error: %v\n", err)
		return 1
	}
	return 0
}

func main() {
	// Dispatch CLI subcommands before touching Wails / GTK / WebKit so `suox mcp`
	// runs cleanly in headless environments with no DISPLAY or WAYLAND_DISPLAY.
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case "mcp":
			os.Exit(runMCPCommand(os.Args[2:]))
		case "--version", "-v", "version":
			fmt.Println(appVersion)
			return
		}
	}

	app := NewApp()

	err := wails.Run(&options.App{
		Title:            "双梭",
		Width:            1360,
		Height:           860,
		MinWidth:         windowMinWidth,
		MinHeight:        windowMinHeight,
		MaxWidth:         defaultWindowMaxWidth,
		MaxHeight:        defaultWindowMaxHeight,
		BackgroundColour: &options.RGBA{R: 29, G: 29, B: 28, A: 1},
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		OnStartup:  app.startup,
		OnDomReady: app.domReady,
		OnShutdown: app.shutdown,
		Bind: []interface{}{
			app,
		},
		Linux: &linux.Options{
			Icon:                appIcon,
			WindowIsTranslucent: false,
			ProgramName:         "suox",
		},
	})
	if err != nil {
		log.Fatalf("wails run failed: %v", err)
	}
}
