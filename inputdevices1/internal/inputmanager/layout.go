// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package inputmanager

import (
	"context"
	"fmt"
	"time"

	"github.com/linuxdeepin/dde-api/wayland"
	"github.com/linuxdeepin/dde-api/wayland/core"
)

// SetKeyboardLayout updates the default Treeland seat's XKB layout and variant,
// leaving its current model and options intact.
func SetKeyboardLayout(layout, variant string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	d, err := core.Connect(ctx)
	if err != nil {
		return err
	}
	defer d.Close()
	deadline, _ := ctx.Deadline()
	if err := d.SetDeadline(deadline); err != nil {
		return err
	}
	Register(d.Conn)

	obj, err := d.GetRegistry()
	if err != nil {
		return err
	}
	registry := core.WlRegistry{Object: obj}
	var managerName uint32
	var seats []uint32
	registry.OnGlobal(func(name uint32, iface string, version uint32) {
		switch iface {
		case core.WlSeatInterface.Name:
			seats = append(seats, name)
		case TreelandInputManagerV1Interface.Name:
			if version >= 2 && managerName == 0 {
				managerName = name
			}
		}
	})
	registry.OnGlobalRemove(func(name uint32) {
		if name == managerName {
			managerName = 0
		}
		for i, seat := range seats {
			if name == seat {
				seats = append(seats[:i], seats[i+1:]...)
				break
			}
		}
	})
	if err := d.Roundtrip(); err != nil {
		return err
	}
	if managerName == 0 {
		return fmt.Errorf("Treeland input manager v2 is not available")
	}
	if len(seats) == 0 {
		return fmt.Errorf("Treeland has no Wayland seat")
	}
	// Treeland requires the client to bind the default wl_seat before its manager.
	for _, name := range seats {
		if _, err := registry.Bind(name, core.WlSeatInterface.Name, 1); err != nil {
			return err
		}
	}
	obj, err = registry.Bind(managerName, TreelandInputManagerV1Interface.Name, 2)
	if err != nil {
		return err
	}
	manager := TreelandInputManagerV1{Object: obj}
	var seat *wayland.Object
	manager.OnCapabilityAvailable(func(types uint32, obj *wayland.Object) {
		if types&TreelandInputManagerV1DeviceTypeKeyboard != 0 && seat == nil {
			seat = obj
		}
	})
	manager.OnCapabilityUnavailable(func(types uint32, obj *wayland.Object) {
		if types&TreelandInputManagerV1DeviceTypeKeyboard != 0 && seat == obj {
			seat = nil
		}
	})
	if err := d.Roundtrip(); err != nil {
		return err
	}
	if seat == nil {
		return fmt.Errorf("Treeland seat does not advertise keyboard capability")
	}
	obj, err = manager.GetKeyboardSettings(seat)
	if err != nil {
		return err
	}
	keyboard := TreelandKeyboardSettingsV1{Object: obj}
	var model, options string
	var ready, gotRules, failed bool
	keyboard.OnXkbRules(func(_, currentModel, _, currentOptions string) {
		model, options, gotRules = currentModel, currentOptions, true
	})
	keyboard.OnDone(func() { ready = true })
	keyboard.OnFailed(func() { failed = true })
	for !ready && !failed && seat != nil {
		if err := d.Dispatch(); err != nil {
			return err
		}
	}
	if !ready || !gotRules || failed || seat == nil {
		return fmt.Errorf("Treeland keyboard settings are not ready")
	}
	if err := keyboard.SetXkbRules(&layout, &model, &variant, &options); err != nil {
		return err
	}
	if err := keyboard.Apply(); err != nil {
		return err
	}
	if err := d.Roundtrip(); err != nil {
		return err
	}
	if failed || seat == nil {
		return fmt.Errorf("Treeland did not apply the keyboard layout")
	}
	return nil
}
