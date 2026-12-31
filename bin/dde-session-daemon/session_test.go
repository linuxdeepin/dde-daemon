// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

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
