package main

import (
	"embed"
	"log"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/linux"
)

//go:embed all:frontend/dist
var assets embed.FS

const (
	windowMinWidth  = 720
	windowMinHeight = 480
)

func main() {
	app := NewApp()

	err := wails.Run(&options.App{
		Title:            "双梭（SuoX）",
		Width:            1360,
		Height:           860,
		MinWidth:         windowMinWidth,
		MinHeight:        windowMinHeight,
		MaxWidth:         defaultWindowMaxWidth,
		MaxHeight:        defaultWindowMaxHeight,
		BackgroundColour: &options.RGBA{R: 13, G: 17, B: 23, A: 1},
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
			WindowIsTranslucent: false,
			ProgramName:         "suox",
		},
	})
	if err != nil {
		log.Fatalf("wails run failed: %v", err)
	}
}
