// SPDX-FileCopyrightText: 2018 - 2022 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	dbus "github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/keyfile"
)

const clearData = "\033\143\n"

// shutdownClearData clears the VT screen, moves cursor to home position,
// and clears the scrollback buffer. Used during shutdown to prevent
// old console content from being scanned out by fbcon.
const shutdownClearData = "\033[2J\033[H\033[3J"

// clearScreenForShutdown clears all VT console buffers and fbdev memory
// to prevent old screen content from flashing during shutdown.
// When Xorg exits, KDSETMODE KD_TEXT triggers kernel fbcon reactivation
// which scans out stale pixels from the GEM buffer; clearing both vc
// buffers (/dev/tty*) and fbdev (/dev/fb*) ensures no old content remains.
func clearScreenForShutdown() {
	logger.Info("clearing screen for shutdown")

	// Clear all VT console buffers (tty1..tty63)
	for i := 1; i <= 63; i++ {
		ttyPath := fmt.Sprintf("/dev/tty%d", i)
		clearTtyDevice(ttyPath)
	}

	// Clear fbdev GEM memory
	fbPaths, err := filepath.Glob("/dev/fb*")
	if err != nil {
		logger.Warning("failed to glob /dev/fb*:", err)
	} else {
		for _, fbPath := range fbPaths {
			clearFbDevice(fbPath)
		}
	}
}

// clearTtyDevice writes the clear escape sequence to the specified TTY device.
func clearTtyDevice(path string) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return
	}
	defer func() {
		_ = f.Close()
	}()
	_, err = f.WriteString(shutdownClearData)
	if err != nil {
		logger.Warningf("failed to clear %s: %v", path, err)
	}
}

// clearFbDevice writes zeros to the framebuffer device to clear stale
// pixel data from the GEM buffer. ENOSPC at the end is expected when
// the device buffer is full.
func clearFbDevice(path string) {
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		logger.Warningf("failed to open %s: %v", path, err)
		return
	}
	defer func() {
		_ = f.Close()
	}()

	zero, err := os.Open("/dev/zero")
	if err != nil {
		logger.Warning("failed to open /dev/zero:", err)
		return
	}
	defer func() {
		_ = zero.Close()
	}()

	// io.Copy will stop when the framebuffer device returns an error
	// (typically ENOSPC when the buffer is full), which is expected.
	_, _ = io.Copy(f, zero)
}

const polkitActionSystemAdministration = "org.deepin.dde.daemon.system-administration"

func (*Daemon) ClearTtys() *dbus.Error {
	for _, tty := range getValidTtys() {
		err := clearTtyAux(tty)
		if err != nil {
			return dbusutil.ToError(err)
		}
	}
	return nil
}

func (*Daemon) ClearTty(number uint32) *dbus.Error {
	err := clearTty(number)
	if err != nil {
		logger.Warning(err)
	}
	return dbusutil.ToError(err)
}

func getValidTtys() (res []string) {
	output, err := exec.Command("w", "-h", "-s").Output()
	if err != nil {
		logger.Error(err)
		return nil
	}
	lines := strings.Split(string(output), "\n")
	for _, line := range lines {
		if len(line) == 0 {
			continue
		}
		context := strings.Fields(line)
		if len(context) > 2 && strings.Contains(context[1], "tty") {
			res = append(res, context[1])
		}
	}
	return res
}

func clearTty(number uint32) error {
	file := fmt.Sprintf("tty%d", number)
	// 判断是否是有效tty, 无效直接返回"this tty number is not exist"
	ttys := getValidTtys()
	for _, tty := range ttys {
		if file == tty {
			return clearTtyAux(file)
		}
	}
	return errors.New("this tty number is not exist")
}

func clearTtyAux(file string) error {
	f, err := os.OpenFile(filepath.Join("/dev/", file), os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		logger.Error("clearTtyAux:", err)
		return err
	}
	defer func() {
		_ = f.Close()
	}()

	_, err = f.WriteString(clearData)
	if err != nil {
		logger.Error("clearTtyAux:", err)
	}
	return err
}

const (
	logindConfDir               = "/etc/systemd/logind.conf.d"
	ddeLogindConf               = "deepin-daemon.conf"
	systemdLogindConfigSection  = "Login"
	systemdLogindConfigNAutoVTs = "NAutoVTs"
)

// SetLogindTTY
// NAutoVTs:默认最多可以自动启动多少个终端;若设为"0"则表示禁止自动启动任何虚拟终端,也就是禁止自动从 autovt@.service 模版实例化.
// resetCustom:重置自定义设置
// live:实时生效tty控制
func (d *Daemon) SetLogindTTY(sender dbus.Sender, NAutoVTs int, resetCustom bool, live bool) *dbus.Error {
	// 所有用户都需要通过 polkit 鉴权
	err := checkAuth(polkitActionSystemAdministration, string(sender))
	if err != nil {
		logger.Warningf("SetLogindTTY auth failed: %v", err)
		return dbusutil.ToError(err)
	}

	logger.Infof("SetLogindTTY NAutoVTs:%v resetCustom:%v live:%v", NAutoVTs, resetCustom, live)
	ddeLogindConfPath := filepath.Join(logindConfDir, ddeLogindConf)
	if resetCustom {
		err := os.RemoveAll(ddeLogindConfPath)
		if err != nil {
			logger.Warning(err)
			return dbusutil.ToError(err)
		}
	} else {
		// 增加tty配置,用于禁用tty启动
		logindDDEConf := keyfile.NewKeyFile()
		logindDDEConf.SetInt(systemdLogindConfigSection, systemdLogindConfigNAutoVTs, NAutoVTs)
		err := logindDDEConf.SaveToFile(ddeLogindConfPath)
		if err != nil {
			logger.Warning(err)
			return dbusutil.ToError(err)
		}
	}
	if live {
		_, err := d.systemd.RestartUnit(0, "systemd-logind.service", "replace")
		if err != nil {
			logger.Warning(err)
			return dbusutil.ToError(err)
		}
	}
	return nil
}
