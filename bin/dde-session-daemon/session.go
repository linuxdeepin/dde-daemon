// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"os"
	"strings"
)

// isDeepinSession reports whether the current session is a DDE session.
// dde-session-daemon can be D-Bus activated inside other desktops, for example
// by a Deepin application running under MATE or KDE. An unset
// XDG_CURRENT_DESKTOP counts as DDE.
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
