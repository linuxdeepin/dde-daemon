// SPDX-FileCopyrightText: 2018-2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package audio

import (
	"testing"

	"github.com/stretchr/testify/assert"

	dbus "github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/go-lib/pulse"
)

func Test_objectPathSliceEqual(t *testing.T) {
	var str = []dbus.ObjectPath{"/org/deepin/dde/Bluetooth1", "/org/deepin/dde/Audio1"}
	var str1 = []dbus.ObjectPath{"/org/deepin/dde/Bluetooth1", "/org/deepin/dde/Audio1"}
	var str2 = []dbus.ObjectPath{"/org/deepin/dde/Bluetooth1", "/org/deepin/dde/Audio1", "/"}
	var str3 = []dbus.ObjectPath{"/org/deepin/dde/Bluetooth1", "/org/deepin/dde/Accounts1"}

	assert.Equal(t, objectPathSliceEqual(str, str1), true)
	assert.Equal(t, objectPathSliceEqual(str, str2), false)
	assert.Equal(t, objectPathSliceEqual(str, str3), false)
}

func Test_isPortExists(t *testing.T) {
	var tests = []pulse.PortInfo{
		{Name: "MG-T1S", Description: "audio", Priority: 1, Available: pulse.AvailableTypeUnknow},
		{Name: "MG-T1S", Description: "audio", Priority: 2, Available: pulse.AvailableTypeNo},
		{Name: "MG-T1S", Description: "audio", Priority: 3, Available: pulse.AvailableTypeYes},
		{Description: "audio", Priority: 4, Available: pulse.AvailableTypeUnknow},
		{Description: "audio", Priority: 5, Available: pulse.AvailableTypeNo},
		{Description: "audio", Priority: 6, Available: pulse.AvailableTypeYes},
		{Name: "MG-T1S", Description: "audio", Priority: 7, Available: pulse.AvailableTypeUnknow},
		{Name: "MG-T1S", Description: "audio", Priority: 8, Available: pulse.AvailableTypeNo},
		{Name: "MG-T1S", Description: "audio", Priority: 9, Available: pulse.AvailableTypeYes},
	}
	assert.Equal(t, isPortExists("MG-T1S", tests), true)
	assert.Equal(t, isPortExists("", tests), true)
	assert.Equal(t, isPortExists("MG", tests), false)
}

func Test_isStrvEqual(t *testing.T) {
	var str = []string{"test1", "test2", "test3", "test4"}
	var str1 = []string{"test1", "test2", "test4", "test3"}
	var str2 = []string{"test1", "test2", "test3", "Test4"}

	assert.Equal(t, isStrvEqual(str, str1), true)
	assert.Equal(t, isStrvEqual(str, str2), false)

}

func TestGetBlueZSourcePorts(t *testing.T) {
	ports := pulse.CardPortInfos{
		{
			PortInfo:  pulse.PortInfo{Name: "headset-input", Description: "headset mic", Available: pulse.AvailableTypeYes},
			Direction: pulse.DirectionSource,
			Profiles:  pulse.ProfileInfos2{{Name: "headset-head-unit", Available: 1}},
		},
		{
			PortInfo:  pulse.PortInfo{Name: "headset-output", Description: "headset output", Available: pulse.AvailableTypeYes},
			Direction: pulse.DirectionSink,
			Profiles:  pulse.ProfileInfos2{{Name: "a2dp-sink", Available: 1}},
		},
	}
	a := &Audio{cards: CardList{&Card{
		Id:            89,
		Name:          "OnePlus Buds Ace",
		ActiveProfile: &Profile{Name: "headset-head-unit"},
		Ports:         ports,
	}}}

	gotPorts, gotActive := a.getBlueZSourcePorts("bluez_input.08:12:87:15:56:3B", 89)
	assert.Equal(t, []Port{{Name: "headset-input", Description: "headset mic", Available: 2}}, gotPorts)
	assert.Equal(t, Port{Name: "headset-input", Description: "headset mic", Available: 2}, gotActive)

	// An A2DP profile does not expose an input route.
	a.cards[0].ActiveProfile = &Profile{Name: "a2dp-sink"}
	gotPorts, gotActive = a.getBlueZSourcePorts("bluez_input.08:12:87:15:56:3B", 89)
	assert.Empty(t, gotPorts)
	assert.Equal(t, Port{}, gotActive)

	// Monitor sources must not receive the card input port.
	a.cards[0].ActiveProfile = &Profile{Name: "headset-head-unit"}
	gotPorts, gotActive = a.getBlueZSourcePorts("bluez_output.08:12:87:15:56:3B.monitor", 89)
	assert.Empty(t, gotPorts)
	assert.Equal(t, Port{}, gotActive)
}
