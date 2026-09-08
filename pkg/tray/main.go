package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"

	"github.com/getlantern/golog"
	"github.com/getlantern/systray"
	"github.com/marcsauter/single"
	"github.com/skratchdot/open-golang/open"
	"github.com/xbapps/xbvr/pkg/common"
	"github.com/xbapps/xbvr/pkg/config"
	"github.com/xbapps/xbvr/pkg/server"
	"github.com/xbapps/xbvr/ui"
)

var version = "CURRENT"
var commit = "HEAD"
var branch = "master"
var date = "moment ago"

func main() {
	// systray logs through getlantern/golog, which writes to stderr on its
	// own — bridge both of its outputs into slog like everything else.
	golog.SetOutputs(
		common.StdLogBridge{Source: "systray", Level: slog.LevelError}.Writer(),
		common.StdLogBridge{Source: "systray", Level: slog.LevelDebug}.Writer(),
	)

	s := single.New("xbvr")
	s.Lock()
	defer s.Unlock()

	systray.Run(onReady, onExit)
}

func onExit() {
	systray.Quit()
	os.Exit(0)
}

func onReady() {
	go func() {
		server.StartServer(context.Background(), version, commit, branch, date)
	}()

	if runtime.GOOS == "windows" {
		iconData, _ := ui.Assets.ReadFile("dist/icons/xbvr-win.ico")
		systray.SetIcon(iconData)
	} else {
		iconData, _ := ui.Assets.ReadFile("dist/icons/xbvr-128.png")
		systray.SetIcon(iconData)
	}
	systray.SetTooltip("XBVR")

	systray.AddSeparator()

	mOpenUI := systray.AddMenuItem("Open UI", "Open UI")
	mOpenConfig := systray.AddMenuItem("Open config folder", "Open config folder")
	mOpenLog := systray.AddMenuItem("Open log file", "Open log file")

	systray.AddSeparator()

	mQuit := systray.AddMenuItem("Quit", "Quit XBVR")

	for {
		select {
		case <-mOpenUI.ClickedCh:
			go open.Run(fmt.Sprintf("http://localhost:%v", config.Config.Server.Port))
		case <-mOpenConfig.ClickedCh:
			go open.Run(common.AppDir)
		case <-mOpenLog.ClickedCh:
			go open.Run(common.AppDir + "/xbvr.log")
		case <-mQuit.ClickedCh:
			systray.Quit()
			return
		}
	}
}
