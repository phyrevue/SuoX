package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"

	"github.com/wailsapp/wails/v2/pkg/runtime"

	"tuu-sftp/internal/core/update"
)

//go:embed wails.json
var wailsConfig []byte

var appVersion = func() string {
	var config struct {
		Info struct {
			ProductVersion string `json:"productVersion"`
		} `json:"info"`
	}
	if err := json.Unmarshal(wailsConfig, &config); err != nil || config.Info.ProductVersion == "" {
		panic("missing valid SuoX version in wails.json")
	}
	return config.Info.ProductVersion
}()

func (a *App) CheckForUpdate() (update.Info, error) {
	return a.updater.Check(context.Background())
}

func (a *App) InstallUpdate(tag string) error {
	return a.updater.Install(context.Background(), tag)
}

func (a *App) OpenUpdateReleases() error {
	if a.ctx == nil {
		return errors.New("application not initialized")
	}
	runtime.BrowserOpenURL(a.ctx, update.LatestReleaseURL)
	return nil
}

func (a *App) SetWindowTitle(title string) {
	if a.ctx != nil && title != "" {
		runtime.WindowSetTitle(a.ctx, title)
	}
}
