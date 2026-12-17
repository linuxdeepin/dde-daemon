// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	"github.com/godbus/dbus/v5"

	"github.com/linuxdeepin/dde-daemon/display1/brightness"
	"github.com/linuxdeepin/dde-daemon/display1/utils"
	"github.com/linuxdeepin/go-x11-client/ext/randr"
)

type InvalidOutputNameError struct {
	Name string
}

// initBacklightCurve 初始化背光曲线相关特征配置
// 与 startdde 保持相同的特征判定逻辑：
//  1. backLight-max-brightness-choose-big：ProductName 命中列表
//  2. BoardName 匹配：custom-brightness-curves 配置 boardName 与 DMI 板名匹配
func (m *Manager) initBacklightCurve() {
	brightness.SetProductName(getDmiProductName())
	brightness.SetDeviceBoardName(getDmiBoardName())

	m.getBackLightMaxBrightnessChooseBigConfig()
	m.getDsgBrightnessPercentage()
	m.getCustomBrightnessCurves()
	m.getDefaultBrightnessCurve()
	m.getMaxBrightnessUnlimited()

	m.refreshMaxBacklightBrightness()
}

// getDsgBrightnessPercentage 读取实际亮度百分比（取值范围 [50,100]）
func (m *Manager) getDsgBrightnessPercentage() {
	percentage := int32(100)

	v, err := m.displayConfigMgr.Value(0, DSettingsKeyBrightnessPercentage)
	if err != nil {
		logger.Warning(err)
	} else {
		switch vType := v.Value().(type) {
		case float64:
			percentage = int32(vType)
		case int64:
			percentage = int32(vType)
		default:
			logger.Warning("type is wrong!")
		}
	}

	// limit min/max value
	if percentage < 50 {
		percentage = 50
	} else if percentage > 100 {
		percentage = 100
	}
	atomic.StoreInt32(&m.dsgBrightnessPercentage, percentage)
	logger.Info("Brightness percentage value:", percentage)
}

// refreshMaxBacklightBrightness 重新计算并刷新 MaxBacklightBrightness 属性
func (m *Manager) refreshMaxBacklightBrightness() {
	m.setPropMaxBacklightBrightness(uint32(brightness.GetMaxBacklightBrightness()))
}

// getBackLightMaxBrightnessChooseBigConfig 读取 ProductName 命中后选最大亮度的机型列表
func (m *Manager) getBackLightMaxBrightnessChooseBigConfig() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyBackLightMaxBrightnessChooseBigConfig)
	if err != nil {
		logger.Warning(err)
		return
	}
	itemList, ok := v.Value().([]dbus.Variant)
	if !ok {
		logger.Warning("Backlight choose big product names configuration is not a list")
		return
	}
	var list []string
	for _, i := range itemList {
		item, ok := i.Value().(string)
		if !ok {
			logger.Warning("Backlight choose big product name is not a string")
			return
		}
		list = append(list, item)
	}
	m.chooseBigProductNames = list
	brightness.SetChooseBigProductNames(list)
	logger.Info("Backlight choose big product names:", list)
}

// getCustomBrightnessCurves 读取自定义亮度曲线配置
func (m *Manager) getCustomBrightnessCurves() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyCustomBrightnessCurves)
	if err != nil {
		logger.Warning(err)
		return
	}
	jsonStr, ok := v.Value().(string)
	if !ok {
		logger.Warning("Custom brightness curves configuration is not a string")
		return
	}
	brightness.SetCustomBrightnessCurves(jsonStr)
	m.setPropCurveMaxScale(brightness.GetCurrentMaxScale())
}

// getDefaultBrightnessCurve 读取默认亮度曲线配置
func (m *Manager) getDefaultBrightnessCurve() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyDefaultBrightnessCurve)
	if err != nil {
		logger.Warning(err)
		return
	}
	jsonStr, ok := v.Value().(string)
	if !ok {
		logger.Warning("Default brightness curve configuration is not a string")
		return
	}
	brightness.SetDefaultBrightnessCurve(jsonStr)
}

// getMaxBrightnessUnlimited 读取最大亮度不受限开关，并在 BoardName 匹配时启用
func (m *Manager) getMaxBrightnessUnlimited() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyMaxBrightnessUnlimited)
	if err != nil {
		logger.Warning(err)
		return
	}
	enabled, ok := v.Value().(bool)
	if !ok {
		logger.Warning("max-brightness-unlimited is not bool type")
		return
	}

	// device board name 已在 initBacklightCurve 中设置

	// 关闭操作不依赖曲线是否可用，必须始终生效，避免曲线被移除后
	// 已开启的功能无法关闭。
	if !enabled {
		if err := m.setMaxBrightnessUnlimited(false); err != nil {
			logger.Warning(err)
		}
		return
	}

	if !brightness.IsDeviceSupported() {
		logger.Warningf("Current board %s not match config", getDmiBoardName())
		return
	}

	if maxScale := brightness.GetCurrentMaxScale(); maxScale <= 100 {
		logger.Warningf("Curve scale %d too low", maxScale)
		return
	}

	logger.Info("Max brightness unlimited:", enabled)

	// 同步 DBus 属性与受限亮度（setMaxBrightnessUnlimited 内部会触发 resetLimitedBrightness）
	if err := m.setMaxBrightnessUnlimited(enabled); err != nil {
		logger.Warning(err)
	}
}

// resetLimitedBrightness 根据缩放值变化调整亮度属性值
func (m *Manager) resetLimitedBrightness() {
	builtinMonitor := m.getBuiltinMonitor()
	if builtinMonitor == nil {
		return
	}
	currentBr := builtinMonitor.Brightness
	var newBr float64
	maxScale := brightness.GetCurrentMaxScale()
	if maxScale <= 100 {
		return
	}
	if m.MaxBrightnessUnlimited {
		newBr = currentBr * 100.0 / float64(maxScale)
	} else {
		newBr = currentBr * float64(maxScale) / 100.0
	}
	logger.Debugf("Updating brightness property for scale change: %f -> %f", currentBr, newBr)

	if newBr > 1.0 {
		newBr = 1.0
		m.SetBrightness(builtinMonitor.Name, newBr)
	} else {
		// 切换受限模式时仅更新上报/滑块亮度，不改写背光，保持实际亮度不变；
		// 只有 newBr 超出 1.0、无法用滑块表示时才在上面的分支把背光限制到最大值。
		builtinMonitor.setPropBrightnessWithLock(newBr)
		m.syncPropBrightness()
	}
}

// setMaxBrightnessUnlimited 设置最大亮度不受限功能（DBus 属性写回调）
func (m *Manager) setMaxBrightnessUnlimited(enabled bool) error {
	logger.Infof("SetMaxBrightnessUnlimited called with: %v", enabled)

	if enabled {
		boardSupported := brightness.IsDeviceSupported()
		if !boardSupported {
			logger.Warningf("Current board %s not match config, cannot enable max brightness limit", getDmiBoardName())
			return errors.New("board name mismatch: current board not supported")
		}

		maxScale := brightness.GetCurrentMaxScale()
		if maxScale <= 100 {
			logger.Warningf("Curve max scale too small: %d", maxScale)
			return errors.New("Curve config: max scale too low")
		}
	}

	changed := m.MaxBrightnessUnlimited != enabled

	brightness.SetMaxBrightnessUnlimited(enabled)

	if changed {
		m.MaxBrightnessUnlimited = enabled
		m.emitPropChangedMaxBrightnessUnlimited(enabled)
		// 仅在模式实际切换时重新换算滑块亮度，避免 DConfig 回调或重复写入
		// 对已经调整过的亮度再次缩放。
		m.resetLimitedBrightness()
	}

	return nil
}

// emitPropChangedMaxBrightnessUnlimited 发送 MaxBrightnessUnlimited 属性变化信号
func (m *Manager) emitPropChangedMaxBrightnessUnlimited(value bool) error {
	return m.service.EmitPropertyChanged(m, "MaxBrightnessUnlimited", value)
}

// setPropCurveMaxScale 设置 CurveMaxScale 属性
func (m *Manager) setPropCurveMaxScale(value int32) {
	if m.CurveMaxScale != value {
		m.CurveMaxScale = value
		m.emitPropChangedCurveMaxScale(value)
	}
}

func (m *Manager) emitPropChangedCurveMaxScale(value int32) error {
	return m.service.EmitPropertyChanged(m, "CurveMaxScale", value)
}

func (err InvalidOutputNameError) Error() string {
	return fmt.Sprintf("invalid output name %q", err.Name)
}

func (m *Manager) saveBrightnessInCfg(valueMap map[string]float64) error {
	if len(valueMap) == 0 {
		return nil
	}
	changed := false
	m.modifySuitableSysMonitorConfigs(func(configs SysMonitorConfigs) SysMonitorConfigs {
		for _, config := range configs {
			v, ok := valueMap[config.Name]
			if ok {
				config.Brightness = v
			} else {
				// 存在当从wayland切换到x11后，在wayland中设置过显示配置，此时配置文件中Name与切换到x11之后中的Name不匹配
				// 因此当失败时，在通过uuid查找一次，把Name改写，亮度不变
				monitors := m.getConnectedMonitors()
				for name := range valueMap {
					monitor := monitors.GetByName(name)
					if monitor == nil {
						logger.Warning("call GetByName failed: ", name)
						continue
					}

					if config.UUID == monitor.uuid {
						other := monitors.GetByUuidAndName(config.UUID, config.Name)
						if other != nil && other != monitor {
							// 存在其他的名字和UUID都对应配置的显示器，不要改该配置
							continue
						}
						config.Name = name
						config.Brightness = v
					}
				}
			}
			changed = true
		}
		return configs
	})

	if !changed {
		return nil
	}

	err := m.saveSysConfig("brightness changed")
	return err
}

func (m *Manager) changeBrightness(raised bool) error {
	var step = 0.05
	if m.MaxBacklightBrightness < 100 && m.MaxBacklightBrightness != 0 {
		step = 1 / float64(m.MaxBacklightBrightness)
	}
	if !raised {
		step = -step
	}

	monitors := m.getConnectedMonitors()

	successMap := make(map[string]float64)
	for _, monitor := range monitors {
		// 如果此显示器不支持亮度调节，则退出
		if ok, err := m.CanSetBrightness(monitor.Name); !ok {
			logger.Warning("call CanSetBrightness failed: ", err)
			continue
		}

		v, ok := m.Brightness[monitor.Name]
		if !ok {
			v = 1.0
		}

		var br float64
		br = v + step
		if br > 1.0 {
			br = 1.0
		}
		if br < 0.0 {
			br = 0.0
		}
		logger.Debug("[changeBrightness] will set to:", monitor.Name, br)
		err := m.setBrightnessAndSync(monitor.Name, br)
		if err != nil {
			logger.Warning(err)
			continue
		}
		// 配置保存屏幕实际显示值：setBrightness 会把 <=0.1 钳到最低亮度，
		// 这里同样钳制，避免存入低于最低亮度的值破坏"配置=显示值"的不变量。
		displayed := br
		if displayed < minBrightness {
			displayed = minBrightness
		}
		successMap[monitor.Name] = displayed
	}
	err := m.saveBrightnessInCfg(successMap)
	if err != nil {
		logger.Warning(err)
	}
	return nil
}

func (m *Manager) initBrightness() {
	m.Brightness = make(map[string]float64)
	monitors := m.getConnectedMonitors()
	monitorsId := monitors.getMonitorsId()
	configs := m.getSuitableSysMonitorConfigs(m.DisplayMode, monitorsId, monitors)
	for _, config := range configs {
		if config.Enabled {
			// 配置中保存的即屏幕实际显示值，直接使用
			m.Brightness[config.Name] = config.Brightness
		}
	}
}

func (m *Manager) getSetterConfig() int {
	// NOTE: 特殊处理龙芯笔记本亮度设置问题
	blDir := "/sys/class/backlight/loongson"
	_, err := os.Stat(blDir)
	if err == nil {
		_, err := os.Stat(filepath.Join(blDir, "device/edid"))
		if err != nil {
			return brightness.SetterBacklight
		}
	}

	v, err := m.displayConfigMgr.Value(0, DSettingsKeyBrightnessSetter)
	if err != nil {
		logger.Warning(err)
		return brightness.SetterAuto
	}

	return int(v.Value().(int64))
}

// isBuiltinMonitor 判断某个输出是否为内置屏（笔记本/AIO 自带面板）。
//
// 优先读取 RandR 的 ConnectorType 属性（驱动给出的物理连接器类型，如 Panel/eDP/LVDS/DSI），
// 它与输出名、输出 ID 都无关，能正确处理 NVIDIA 把 eDP 内屏命名成 "DP-N" 的情况
// （参考 GNOME 2019 年的 commit "Use connector_type from mutter to fix detection of
// builtin display on NVIDIA"）。
//
// 若驱动没有暴露该属性（旧驱动/虚拟机/被禁用），则回退到旧的按名字猜测逻辑
// （源自 gnome-desktop 的 _gnome_rr_output_name_is_builtin_display）。
func (m *Manager) isBuiltinMonitor(name string) bool {
	if m.mm != nil {
		if mon := m.getConnectedMonitors().GetByName(name); mon != nil {
			connectorType, err := m.mm.getOutputConnectorType(randr.Output(mon.ID))
			if err == nil && connectorType != "" {
				switch strings.ToLower(connectorType) {
				case "panel", "edp", "lvds", "dsi":
					return true
				case "hdmi", "displayport", "vga", "dvi", "dvi-i", "dvi-d", "dvi-a",
					"composite", "s-video", "svideo", "tv":
					return false
				}
			}
		}
	}
	return isBuiltinMonitorByName(name)
}

// isBuiltinMonitorByName 是旧的名字前缀判定，作为读不到 ConnectorType 时的回退。
//
// see also: gnome-desktop/libgnome-desktop/gnome-rr.c
//
//	'_gnome_rr_output_name_is_builtin_display'
func isBuiltinMonitorByName(name string) bool {
	name = strings.ToLower(name)
	switch {
	case strings.HasPrefix(name, "vga"):
		return false
	case strings.HasPrefix(name, "hdmi"):
		return false

	case strings.HasPrefix(name, "dvi"):
		return true
	case strings.HasPrefix(name, "lvds"):
		// Most drivers use an "LVDS" prefix
		return true
	case strings.HasPrefix(name, "lcd"):
		// fglrx uses "LCD" in some versions
		return true
	case strings.HasPrefix(name, "edp"):
		// eDP is for internal built-in panel connections
		return true
	case strings.HasPrefix(name, "dsi"):
		return true
	case name == "default":
		return true
	}
	return false
}

func (m *Manager) setMonitorBrightness(monitor *Monitor, brightnessValue float64) error {
	// 根据dsg调整实际亮度百分比，不在此处量化到整数百分比，避免损失精度
	percentage := atomic.LoadInt32(&m.dsgBrightnessPercentage)
	if percentage <= 0 {
		percentage = 100
	}
	brightnessValue = brightnessValue * float64(percentage) / 100.0
	logger.Debug("setMonitorBrightness reality value:", brightnessValue)

	setter := m.createBrightnessSetter(monitor)
	if setter == nil {
		return fmt.Errorf("failed to create brightness setter for monitor %s", monitor.Name)
	}
	return setter(brightnessValue)
}

func (m *Manager) createBrightnessSetter(monitor *Monitor) func(float64) error {
	isBuiltin := m.isBuiltinMonitor(monitor.Name)
	edid := utils.EncodeEdidBase64(monitor.edid)
	_uuid := monitor.uuid
	if _useWayland {
		_uuid = monitor.uuidV0
	}

	// 获取当前色温值，用于 gamma 设置路径
	temperature := m.getColorTemperatureValue()

	setter := m.getSetterConfig()

	var setterFunc func(float64) error

	switch setter {
	case brightness.SetterBacklight:
		setterFunc = func(brightnessValue float64) error {
			return brightness.SetBacklight(brightnessValue)
		}
	case brightness.SetterAuto:
		if isBuiltin && brightness.SupportBacklight() {
			setterFunc = func(brightnessValue float64) error {
				return brightness.SetBacklight(brightnessValue)
			}
		} else {
			setterFunc = func(brightnessValue float64) error {
				return brightness.SetOutputGama(brightnessValue, temperature, monitor.ID, m.xConn, _uuid)
			}
		}
	case brightness.SetterDDCCI:
		if isBuiltin {
			setterFunc = func(brightnessValue float64) error {
				return brightness.SetBacklight(brightnessValue)
			}
		} else {
			setterFunc = func(brightnessValue float64) error {
				return brightness.SetDDCCIBrightness(brightnessValue, edid)
			}
		}
	case brightness.SetterGamma:
	case brightness.SetterDRM:
	default: // BrightnessSetterGamma
		setterFunc = func(brightnessValue float64) error {
			return brightness.SetOutputGama(brightnessValue, temperature, monitor.ID, m.xConn, _uuid)
		}
	}

	return setterFunc
}

// setColorTemperature 设置色温（通过 gamma）
func (m *Manager) setColorTemperature(monitor *Monitor, brightnessVal float64) error {
	temperature := m.getColorTemperatureValue()
	logger.Debug("setColorTemperature", monitor.Name, temperature)

	isBuiltin := m.isBuiltinMonitor(monitor.Name)
	_uuid := monitor.uuid
	if _useWayland {
		_uuid = monitor.uuidV0
	}

	// 内建显示器使用背光时，色温通过 gamma 设置（亮度为1）
	if isBuiltin && brightness.SupportBacklight() {
		brightnessVal = 1
	}

	return brightness.SetOutputGama(brightnessVal, temperature, monitor.ID, m.xConn, _uuid)
}

func (m *Manager) setBrightness(name string, value float64) error {
	m.brightnessWriteMu.Lock()
	defer m.brightnessWriteMu.Unlock()
	logger.Debug("Starting brightness setting", name, value)
	monitors := m.getConnectedMonitors()
	monitor := monitors.GetByName(name)
	if monitor == nil {
		logger.Debug("Monitor not found:", name)
		return InvalidOutputNameError{Name: name}
	}

	monitor.PropsMu.RLock()
	enabled := monitor.Enabled
	monitor.PropsMu.RUnlock()

	value = math.Round(value*1000) / 1000 // 通过该方法，用来对亮度值(亮度值范围为0-1)四舍五入保留小数点后三位有效数字
	if enabled {
		// 保持最小亮度，不能全黑
		if value <= 0.1 {
			value = 0.1
		} else if value > 1 {
			value = 1
		}

		err := m.setMonitorBrightness(monitor, value)
		if err != nil {
			logger.Warningf("failed to set brightness for %s: %v", name, err)
			return err
		}
	}

	monitor.setPropBrightnessWithLock(value)

	logger.Debug("end set brightness", name, value)

	return nil
}

func (m *Manager) setBrightnessAndSync(name string, value float64) error {
	err := m.setBrightness(name, value)
	if err == nil {
		m.syncPropBrightness()
	}
	return err
}

// getDefaultMonitorBrightness 获取默认显示器亮度（带 fallback 逻辑）
func (m *Manager) getDefaultMonitorBrightness(name string) float64 {
	if v, ok := m.Brightness[name]; ok {
		return v
	}
	if v, ok := m.Brightness["default"]; ok {
		return v
	}
	return 1
}

func (m *Manager) shouldUseDDCCIBrightness(name string) bool {
	return m.getSetterConfig() == brightness.SetterDDCCI && !m.isBuiltinMonitor(name)
}
