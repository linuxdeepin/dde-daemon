// SPDX-FileCopyrightText: 2018-2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package trayicon

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestDaemon_GetDependencies(t *testing.T) {
	d := Daemon{}
	assert.ElementsMatch(t, []string{}, d.GetDependencies())
}

func TestDaemon_Name(t *testing.T) {
	d := Daemon{}
	assert.Equal(t, moduleName, d.Name())
}

func TestDaemon_Stop(t *testing.T) {
	d := Daemon{}
	assert.Nil(t, d.Stop())
}

func TestIsDeepinSession(t *testing.T) {
	for _, tc := range []struct {
		desktop string
		want    bool
	}{
		{"", true},
		{"DDE", true},
		{"Deepin", true},
		{"deepin:GNOME", true},
		{"MATE", false},
		{"KDE", false},
		{"X-Cinnamon", false},
		{"ubuntu:GNOME", false},
	} {
		t.Setenv("XDG_CURRENT_DESKTOP", tc.desktop)
		assert.Equal(t, tc.want, isDeepinSession(), tc.desktop)
	}
}

func TestIsDeepinSessionUnset(t *testing.T) {
	t.Setenv("XDG_CURRENT_DESKTOP", "")
	os.Unsetenv("XDG_CURRENT_DESKTOP")
	assert.True(t, isDeepinSession())
}
