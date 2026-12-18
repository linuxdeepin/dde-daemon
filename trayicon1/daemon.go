// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package trayicon

import (
	"os"
	"strings"

	"github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/dde-daemon/common/dconfig"
	"github.com/linuxdeepin/dde-daemon/loader"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/log"
	x "github.com/linuxdeepin/go-x11-client"
)

type Daemon struct {
	*loader.ModuleBase
	manager *TrayManager
	snw     *StatusNotifierWatcher
	sigLoop *dbusutil.SignalLoop // session bus signal loop
}

const moduleName = "trayicon"

const (
	dconfigAppID                 = "org.deepin.dde.daemon"
	dconfigTrayIconID            = "org.deepin.dde.daemon.trayicon"
	dconfigKeyTraySelectionScope = "traySelectionManagerScope"

	scopeNever       = "never"
	scopeX11Only     = "x11-only"
	scopeWaylandOnly = "wayland-only"
	scopeAlways      = "always"
)

func NewDaemon(logger *log.Logger) *Daemon {
	daemon := new(Daemon)
	daemon.ModuleBase = loader.NewModuleBase(moduleName, daemon, logger)
	return daemon
}

func (d *Daemon) GetDependencies() []string {
	return []string{}
}

func (d *Daemon) Name() string {
	return moduleName
}

func shouldRegisterTraySelectionManager(scope string) bool {
	sessionType := os.Getenv("XDG_SESSION_TYPE")
	isWayland := sessionType == "wayland"

	switch scope {
	case scopeNever:
		return false
	case scopeX11Only:
		return !isWayland
	case scopeWaylandOnly:
		return isWayland
	case scopeAlways:
		return true
	default:
		return !isWayland
	}
}

// isDeepinSession reports whether the current session is a DDE session.
// dde-session-daemon can be D-Bus activated inside other desktops (for
// example by a Deepin application running under MATE or KDE), and there it
// must not take over the tray from that desktop's panel. An unset
// XDG_CURRENT_DESKTOP keeps the old behaviour.
func isDeepinSession() bool {
	desktops := os.Getenv("XDG_CURRENT_DESKTOP")
	if desktops == "" {
		return true
	}
	for _, desktop := range strings.Split(desktops, ":") {
		if strings.EqualFold(desktop, "DDE") || strings.EqualFold(desktop, "Deepin") {
			return true
		}
	}
	return false
}

func getTraySelectionManagerScope() string {
	trayIconDConfig, err := dconfig.NewDConfig(dconfigAppID, dconfigTrayIconID, "")
	if err != nil {
		logger.Warning("failed to create trayicon dconfig:", err)
		return scopeNever
	}

	scope, err := trayIconDConfig.GetValueString(dconfigKeyTraySelectionScope)
	if err != nil {
		logger.Warning("failed to get tray selection manager scope:", err)
		return scopeNever
	}

	return scope
}

func (d *Daemon) Start() error {
	if !isDeepinSession() {
		logger.Infof("not a DDE session (XDG_CURRENT_DESKTOP=%q), leaving the tray to the running desktop",
			os.Getenv("XDG_CURRENT_DESKTOP"))
		return nil
	}

	var err error
	service := loader.GetService()
	sessionBus, err := dbus.SessionBus()
	if err != nil {
		return err
	}

	d.sigLoop = dbusutil.NewSignalLoop(sessionBus, 10)
	d.sigLoop.Start()

	// Enable this on both x11 and wayland(for xwayland support)
	// #region init x conn
	scope := getTraySelectionManagerScope()
	if shouldRegisterTraySelectionManager(scope) {
		XConn, err = x.NewConn()
		if err != nil {
			return err
		}

		initX()

		d.manager = NewTrayManager(service)

		err = service.Export(dbusPath, d.manager)
		if err != nil {
			return err
		}

		err = d.manager.sendClientMsgMANAGER()
		if err != nil {
			return err
		}

		err = service.RequestName(dbusServiceName)
		if err != nil {
			return err
		}

		err = service.Emit(d.manager, "Inited")
		if err != nil {
			return err
		}
	}
	// #endregion

	if os.Getenv("DDE_DISABLE_STATUS_NOTIFIER_WATCHER") != "1" {
		d.snw = newStatusNotifierWatcher(service, d.sigLoop)
		d.snw.listenDBusNameOwnerChanged()
		err = service.Export(snwDBusPath, d.snw)
		if err != nil {
			return err
		}
		err = service.RequestName(snwDBusServiceName)
		if err != nil {
			logger.Warning("failed to request name:", err)
			return nil
		}
	} else {
		logger.Info("disable status notifier watcher")
	}
	return nil
}

func (d *Daemon) Stop() error {
	if XConn != nil {
		XConn.Close()
	}
	return nil
}
