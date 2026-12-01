// SPDX-FileCopyrightText: 2025 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"fmt"

	"github.com/linuxdeepin/dde-daemon/common/scale"
	configManager "github.com/linuxdeepin/go-dbus-factory/org.desktopspec.ConfigManager"
	syspower "github.com/linuxdeepin/go-dbus-factory/system/org.deepin.dde.power1"
)

const (
	dsettingsAppID                   = "org.deepin.dde.daemon"
	dsettingsPowerName               = "org.deepin.dde.daemon.power"
	dsettingBatteryLidClosedAction   = "batteryLidClosedAction"
	dsettingLinePowerLidClosedAction = "linePowerLidClosedAction"
	powerActionDoNothing             = 5
)

// 初始化只能放在显示模块，为了给greeter-display复用
// greeter-display session/power未启动，因此只能用dconfig
// 合盖操作只能在display模块，greeter界面也需要合盖状态。
func (m *Manager) initLidSwitch() {
	logger.Debug("init lid switch")
	sysPower := syspower.NewPower(m.sysBus)
	sysPower.InitSignalExt(m.sysSigLoop, true)

	hasLid, err := sysPower.HasLidSwitch().Get(0)
	if err != nil {
		logger.Warningf("failed to get lid switch info: %v", err)
		return
	}

	if hasLid {
		logger.Info("has lid switch")
		m.syncLidState()
		sysPower.ConnectLidClosed(func() {
			logger.Warning("lid closed signal")
			m.holdAutoBrightness()
			m.handleLidSwitch(sysPower, func(closed bool) {
				m.setLidClosed(closed)
			})
		})
		sysPower.ConnectLidOpened(func() {
			logger.Warning("lid open signal")
			m.resumeAutoBrightness()
			m.handleLidSwitch(sysPower, func(closed bool) {
				m.setLidClosed(closed)
			})
		})
	}

}

func (m *Manager) syncLidState() bool {
	if m.sysBus == nil || m.getBuiltinMonitor() == nil {
		return false
	}
	closed, err := syspower.NewPower(m.sysBus).LidClosed().Get(0)
	if err != nil {
		logger.Warning("failed to sync lid state:", err)
		return false
	}
	return m.updateLidState(closed)
}

func (m *Manager) updateLidState(closed bool) bool {
	builtin := m.getBuiltinMonitor()
	if builtin == nil {
		return false
	}
	hasExternal := false
	for _, monitor := range m.cloneMonitorMap() {
		if monitor.ID != builtin.ID && monitor.realConnected && len(monitor.Modes) > 0 {
			hasExternal = true
			break
		}
	}
	// 扩展模式和仅内屏模式合盖都需要初始化外屏；仅外屏模式保持原值。
	initializeExternal := closed && hasExternal && m.shouldInitializeLidExternal(builtin)
	m.lidScaleMu.Lock()
	defer m.lidScaleMu.Unlock()
	builtin.PropsMu.Lock()
	previous := builtin.lidClosed
	builtin.lidClosed = closed && hasExternal
	changed := previous != builtin.lidClosed
	logger.Infof("sync lid closed: %v", builtin.lidClosed)
	builtin.PropsMu.Unlock()
	if changed {
		m.lidScalePending = initializeExternal
	}
	return changed
}

func (m *Manager) handleLidSwitch(sysPower syspower.Power, handleFunc func(bool)) {
	lidClosed, err := sysPower.LidClosed().Get(0)
	if err != nil {
		logger.Warning(err)
		return
	}
	if !lidClosed || _greeterMode {
		handleFunc(lidClosed)
		return
	}
	hasBat, err := sysPower.OnBattery().Get(0)
	if err != nil {
		logger.Warning(err)
		return
	}
	key := dsettingLinePowerLidClosedAction
	if hasBat {
		key = dsettingBatteryLidClosedAction
	}
	action, err := m.getPowerLidAction(key)
	if err != nil {
		logger.Warning(err)
		return
	}
	if action == powerActionDoNothing {
		handleFunc(lidClosed)
	}
}

func (m *Manager) getPowerLidAction(key string) (int64, error) {
	dsg := configManager.NewConfigManager(m.sysBus)
	powerConfigManagerPath, err := dsg.AcquireManager(0, dsettingsAppID, dsettingsPowerName, "")
	if err != nil {
		return 0, err
	}
	dsPowerConfigManager, err := configManager.NewManager(m.sysBus, powerConfigManagerPath)
	if err != nil {
		return 0, err
	}
	data, err := dsPowerConfigManager.Value(0, key)
	if err != nil {
		return 0, err
	}
	action, ok := data.Value().(int64)
	if ok {
		return action, nil
	} else {
		return 0, fmt.Errorf("get lid action type assert failed")
	}
}

func (m *Manager) setLidClosed(closed bool) error {
	if m.getBuiltinMonitor() == nil {
		logger.Warning("Lid event, but no builtin monitor found")
		return nil
	}
	if m.updateLidState(closed) {
		m.updateMonitorsId(nil)
	}
	return nil
}

func (m *Manager) shouldInitializeLidExternal(builtin *Monitor) bool {
	m.sysConfig.mu.Lock()
	displayMode := m.sysConfig.Config.DisplayMode
	m.sysConfig.mu.Unlock()
	if displayMode == DisplayModeExtend {
		return true
	}
	if displayMode != DisplayModeOnlyOne {
		return false
	}

	var physicalMonitors Monitors
	for _, monitor := range m.cloneMonitorMap() {
		if monitor.realConnected {
			physicalMonitors = append(physicalMonitors, monitor)
		}
	}
	screenCfg := m.getSysScreenConfig(physicalMonitors.getMonitorsId())
	return screenCfg.OnlyOneUuid == "" || screenCfg.OnlyOneUuid == builtin.uuid
}

func (m *Manager) lidDisplayResetPending() bool {
	m.lidScaleMu.Lock()
	defer m.lidScaleMu.Unlock()
	return m.lidScalePending
}

// 显示配置成功应用后再调整缩放，避免失败或中间状态污染当前配置。
func (m *Manager) applyLidScale(monitorMap map[uint32]*Monitor) {
	if m.xsManager == nil {
		return
	}
	builtin := m.getBuiltinMonitor()
	if builtin == nil {
		return
	}
	builtin = monitorMap[builtin.ID]
	if builtin == nil {
		return
	}
	m.lidScaleMu.Lock()
	defer m.lidScaleMu.Unlock()
	m.userCfgMu.Lock()
	defer m.userCfgMu.Unlock()
	state := m.userConfig.LidScale
	if !builtin.lidClosed && builtin.Enabled && state != nil && state.ExternalUUID != "" {
		// 切回内屏前保存外屏最后使用的值，不能下次合盖又重置为默认值。
		factors, err := m.xsManager.GetScreenScaleFactors(0)
		if err != nil {
			logger.Warning("failed to read external scale before lid open:", err)
			return
		}
		state.Factors[state.ExternalUUID] = factors
		if err := m.xsManager.SetScreenScaleFactors(0, state.Factors[builtin.uuid]); err != nil {
			logger.Warning("failed to restore builtin scale after lid open:", err)
			return
		}
		state.ExternalUUID = ""
		if err := m.saveUserConfigNoLock(); err != nil {
			logger.Warning("failed to save lid scale config:", err)
		}
	}
	if !m.lidScalePending || !builtin.lidClosed || builtin.Enabled {
		return
	}
	var external *Monitor
	for _, monitor := range monitorMap {
		if monitor.ID != builtin.ID && monitor.realConnected && monitor.Enabled {
			if external != nil {
				return // 多外屏组合沿用原有逻辑，不擅自套用单外屏的缩放。
			}
			external = monitor
		}
	}
	if external == nil {
		return
	}
	if state != nil && state.ExternalUUID == external.uuid {
		// 合盖期间重启服务时，当前值已经属于外屏，不能拿它覆盖内屏记录。
		m.lidScalePending = false
		return
	}
	factors, err := m.xsManager.GetScreenScaleFactors(0)
	if err != nil {
		logger.Warning("failed to read builtin scale before lid close:", err)
		return
	}
	if state == nil {
		state = &LidScaleConfig{Factors: make(map[string]map[string]float64)}
		m.userConfig.LidScale = state
	}
	state.Factors[builtin.uuid] = factors
	target := state.Factors[external.uuid]
	if len(target) == 0 {
		// 仅首次使用该外屏时计算默认值，之后优先恢复用户保存的值。
		target = map[string]float64{"ALL": scale.GetRecommendedScaleFactor(m.xConn)}
	}
	state.ExternalUUID = external.uuid
	if err := m.saveUserConfigNoLock(); err != nil {
		state.ExternalUUID = ""
		logger.Warning("failed to save builtin scale before lid close:", err)
		return
	}
	if err := m.xsManager.SetScreenScaleFactors(0, target); err != nil {
		logger.Warning("failed to initialize external scale after lid close:", err)
		return
	}
	m.lidScalePending = false
	logger.Infof("applied external scale after lid close: %v", target)
}
