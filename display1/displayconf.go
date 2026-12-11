// SPDX-FileCopyrightText: 2022 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	sysConfigVersion  = "1.0"
	userConfigVersion = "1.0"
)

type SysRootConfig struct {
	mu       sync.Mutex
	Version  string
	Config   SysConfig
	UpdateAt string
}

func (c *SysRootConfig) copyFrom(newSysConfig *SysRootConfig) {
	c.mu.Lock()

	c.Version = newSysConfig.Version
	c.Config = newSysConfig.Config
	c.UpdateAt = newSysConfig.UpdateAt

	c.mu.Unlock()
}

// SysConfig v1
type SysConfig struct {
	DisplayMode byte
	Screens     map[string]*SysScreenConfig
	//ScaleFactors map[string]float64 // 缩放比例, 方案变更，缩放放到dconfig中：org.deepin.XSettings的individual-scaling
	FillModes map[string]string // key 是特殊的 fillMode Key
	Cache     SysCache
}

type SysCache struct {
	BuiltinMonitor string
	ConnectTime    map[string]time.Time
}

// UserConfig v1
type UserConfig struct {
	Version string
	Screens map[string]UserScreenConfig
}

func (cfg *UserConfig) fix() {
	for _, screenConfig := range cfg.Screens {
		screenConfig.fix()
	}
}

type UserScreenConfig map[string]*UserMonitorModeConfig

const (
	KeyModeMirror        = "Mirror"
	KeyModeExtend        = "Extend"
	KeyModeOnlyOnePrefix = "OnlyOne-"
	KeySingle            = "Single"
)

type UserMonitorModeConfig struct {
	ColorTemperatureMode   int32
	ColorTemperatureManual int32
	ColorTemperatureModeOn int32 //记录用户开启色温时的模式
	// 以后如果有必要
	// Monitors UserMonitorConfigs
}

func (c *UserMonitorModeConfig) fix() {
	if !isValidColorTempMode(c.ColorTemperatureMode) {
		c.ColorTemperatureMode = defaultTemperatureMode
	}
	if !isValidColorTempValue(c.ColorTemperatureManual) {
		c.ColorTemperatureManual = _dsDefaultTemperatureManual
	}
	if c.ColorTemperatureMode != ColorTemperatureModeNone {
		c.ColorTemperatureModeOn = c.ColorTemperatureMode
	}
}

func (c *UserMonitorModeConfig) clone() *UserMonitorModeConfig {
	if c == nil {
		return nil
	}
	cfgCp := *c
	return &cfgCp
}

func getDefaultUserMonitorModeConfig() *UserMonitorModeConfig {
	return &UserMonitorModeConfig{
		ColorTemperatureMode:   defaultTemperatureMode,
		ColorTemperatureManual: _dsDefaultTemperatureManual,
		// TODO: 如果配置缺失，需要一个色温使能的模式
		ColorTemperatureModeOn: ColorTemperatureModeAuto,
	}
}

func (m *Manager) getUserScreenConfig(monitorsId monitorsId) UserScreenConfig {
	m.userCfgMu.Lock()
	defer m.userCfgMu.Unlock()

	screens := m.userConfig.Screens
	screenCfg := screens[monitorsId.v1]
	if screenCfg != nil {
		return screenCfg.clone()
	}

	return UserScreenConfig{}
}

func (m *Manager) setUserScreenConfig(monitorsId monitorsId, screenCfg UserScreenConfig) {
	m.userCfgMu.Lock()
	defer m.userCfgMu.Unlock()

	screens := m.userConfig.Screens
	if screens == nil {
		screens = make(map[string]UserScreenConfig)
		m.userConfig.Screens = screens
	}
	screens[monitorsId.v1] = screenCfg.clone()
}

// getSysScreenConfig 根据 monitorsId 参数返回不同的屏幕配置，不同 monitorsId 则屏幕配置不同。
// monitorsId 代表了已连接了哪些显示器。
func (m *Manager) getSysScreenConfig(monitorsId monitorsId) *SysScreenConfig {
	m.sysConfig.mu.Lock()
	defer m.sysConfig.mu.Unlock()

	screens := m.sysConfig.Config.Screens
	screenCfg := screens[monitorsId.v1]
	if screenCfg != nil {
		return screenCfg.clone()
	}

	return &SysScreenConfig{}
}

func (m *Manager) updateConfigUuid(monitors Monitors) {
	// 先迁移 SysConfig 并记录它为每个新 key 选中的旧 key，
	// 再让 UserConfig 在多个历史 key 竞争同一新 key 时跟随同样的选择。
	preferred := m.updateSysConfigUuid(monitors)
	m.updateUserConfigUuid(monitors, preferred)
}

func (m *Manager) updateUserConfigUuid(monitors Monitors, preferred map[string]string) {
	m.userCfgMu.Lock()
	defer m.userCfgMu.Unlock()

	needSave := m.userConfig.migrateDuplicateUuidScreens(monitors, preferred)
	if m.userConfig.updateUuid(monitors) {
		needSave = true
	}
	if needSave {
		err := m.saveUserConfigNoLock()
		if err != nil {
			logger.Warning("save user config failed:", err)
		}
	}
}

func (cfg *UserConfig) updateUuid(monitors Monitors) (changed bool) {
	screens := cfg.Screens
	// screensAdditional 待插入 screens 的键值
	var screensAdditional map[string]UserScreenConfig
	for monitorsId, screenCfg := range screens {
		monitorUuids := strings.Split(monitorsId, monitorsIdDelimiter)

		var partMonitors Monitors
		for _, uuid := range monitorUuids {
			monitor := monitors.GetByUuid(uuid)
			if monitor != nil {
				partMonitors = append(partMonitors, monitor)
			}
		}

		// 如果 monitorsId 中所有显示器的 uuid 都能在 monitors 中找到，
		// 则可以进行对 screens 中这个 monitorsId 和 screenCfg 的替换。
		if len(monitorUuids) == len(partMonitors) {
			newMonitorsId := partMonitors.getMonitorsId()
			screenCfgChanged := false
			screenCfg, screenCfgChanged = screenCfg.updateUuid(monitors)
			if newMonitorsId.v1 != monitorsId || screenCfgChanged {
				// 与 SysConfig 相同：key 与内层（OnlyOne 的 uuid key）必须一致，
				// 否则会留下“新 key + 旧内层 uuid”的坏配置。
				if !userScreenCfgUuidsResolvable(screenCfg, partMonitors) {
					logger.Warningf("skip uuid update for user screen config %q: only-one uuid does not match current monitors", monitorsId)
					continue
				}
				if screensAdditional == nil {
					screensAdditional = make(map[string]UserScreenConfig)
				}
				screensAdditional[newMonitorsId.v1] = screenCfg
				delete(screens, monitorsId)
				changed = true
			}
		}
	}

	for key, screenCfg := range screensAdditional {
		screens[key] = screenCfg
	}
	return
}

func (m *Manager) updateSysConfigUuid(monitors Monitors) map[string]string {
	m.sysConfig.mu.Lock()
	defer m.sysConfig.mu.Unlock()

	changed, preferred := m.sysConfig.Config.migrateDuplicateUuidScreens(monitors)
	needSave := changed
	if m.sysConfig.Config.updateUuid(monitors) {
		needSave = true
	}
	if needSave {
		err := m.saveSysConfigNoLock("update uuid")
		if err != nil {
			logger.Warning("save sys config failed:", err)
		}
	}
	return preferred
}

func (m *Manager) setSysScreenConfig(monitorsId monitorsId, screenCfg *SysScreenConfig) {
	m.sysConfig.mu.Lock()
	defer m.sysConfig.mu.Unlock()

	screens := m.sysConfig.Config.Screens
	if screens == nil {
		screens = make(map[string]*SysScreenConfig)
		m.sysConfig.Config.Screens = screens
	}
	screens[monitorsId.v1] = screenCfg.clone()
}

func (cfg *SysConfig) getMonitorConfigs(monitorsId monitorsId, displayMode byte, single bool) SysMonitorConfigs {
	if cfg == nil {
		return nil
	}
	screens := cfg.Screens
	sc := screens[monitorsId.v1]
	if sc == nil {
		return nil
	}

	if single {
		return sc.getSingleMonitorConfigs()
	}
	return sc.getMonitorConfigs(displayMode, sc.OnlyOneUuid)
}

func (cfg *SysConfig) updateUuid(monitors Monitors) (changed bool) {
	// 更新 screens 中的 uuid
	screens := cfg.Screens
	// screensAdditional 待插入 screens 的键值
	var screensAdditional map[string]*SysScreenConfig
	for monitorsId, screenCfg := range screens {
		monitorUuids := strings.Split(monitorsId, monitorsIdDelimiter)

		var partMonitors Monitors
		for _, uuid := range monitorUuids {
			monitor := monitors.GetByUuid(uuid)
			if monitor != nil {
				partMonitors = append(partMonitors, monitor)
			}
		}

		// 如果 monitorsId 中所有显示器的 uuid 都能在 monitors 中找到，
		// 则可以进行对 screens 中这个 monitorsId 和 screenCfg 的替换。
		if len(monitorUuids) == len(partMonitors) {
			newMonitorsId := partMonitors.getMonitorsId()
			screenCfgChanged := false
			screenCfg, screenCfgChanged = screenCfg.updateUuid(monitors)
			if newMonitorsId.v1 != monitorsId || screenCfgChanged {
				// key 与内层 UUID 必须保持一致：只改 key 不改内层（内层 UUID
				// 形如 xxx|v1 时 updateUuid 会判定为“已是当前版本”而跳过），
				// 会得到“key 是新 UUID、内层还是旧 UUID”的坏配置，apply 时
				// 匹配不到任何显示器。这里校验不通过就整体放弃本次改写。
				if !screenCfgUuidsResolvable(screenCfg, partMonitors) {
					logger.Warningf("skip uuid update for screen config %q: monitor configs do not match current monitors", monitorsId)
					continue
				}
				if screensAdditional == nil {
					screensAdditional = make(map[string]*SysScreenConfig)
				}
				screensAdditional[newMonitorsId.v1] = screenCfg
				delete(screens, monitorsId)
				changed = true
			}
		}
	}

	for key, screenCfg := range screensAdditional {
		screens[key] = screenCfg
	}

	// 更新 fillModes 中的 uuid
	fillModes := cfg.FillModes
	var fillModesAdditional map[string]string

	for key, value := range fillModes {
		// key 的格式是 uuid:(width)x(height)
		fields := strings.SplitN(key, fillModeKeyDelimiter, 2)
		if len(fields) != 2 {
			// 删除无效的键
			changed = true
			delete(fillModes, key)
			continue
		}
		uuid := fields[0]
		uuidChanged := false
		uuid, uuidChanged = updateUuid(uuid, monitors)
		if uuidChanged {
			if fillModesAdditional == nil {
				fillModesAdditional = make(map[string]string)
			}
			newKey := uuid + fillModeKeyDelimiter + fields[1]
			fillModesAdditional[newKey] = value
			delete(fillModes, key)
			changed = true
		}
	}

	for key, value := range fillModesAdditional {
		fillModes[key] = value
	}
	return
}

func (usc UserScreenConfig) getMonitorModeConfig(mode byte, uuid string) (cfg *UserMonitorModeConfig) {
	switch mode {
	case DisplayModeMirror:
		return usc[KeyModeMirror]
	case DisplayModeExtend:
		return usc[KeyModeExtend]
	case DisplayModeOnlyOne:
		return usc[KeyModeOnlyOnePrefix+uuid]
	}
	return nil
}

func (usc UserScreenConfig) setMonitorModeConfig(mode byte, uuid string, cfg *UserMonitorModeConfig) {
	switch mode {
	case DisplayModeMirror:
		usc[KeyModeMirror] = cfg
	case DisplayModeExtend:
		usc[KeyModeExtend] = cfg
	case DisplayModeOnlyOne:
		usc[KeyModeOnlyOnePrefix+uuid] = cfg
	}
}

func (usc UserScreenConfig) fix() {
	for _, config := range usc {
		config.fix()
	}
}

func (usc UserScreenConfig) clone() UserScreenConfig {
	if usc == nil {
		return nil
	}
	result := make(UserScreenConfig, len(usc))
	for key, config := range usc {
		result[key] = config.clone()
	}
	return result
}

func (usc UserScreenConfig) updateUuid(monitors Monitors) (outCfg UserScreenConfig, changed bool) {
	if usc == nil {
		return nil, false
	}
	outCfg = make(UserScreenConfig, len(usc))
	for key, config := range usc {
		if strings.HasPrefix(key, KeyModeOnlyOnePrefix) {
			uuid := key[len(KeyModeOnlyOnePrefix):]
			uuidChanged := false
			uuid, uuidChanged = updateUuid(uuid, monitors)
			changed = changed || uuidChanged
			key = KeyModeOnlyOnePrefix + uuid
		}
		outCfg[key] = config
	}
	if !changed {
		outCfg = usc
	}
	return
}

// SysScreenConfig 系统级屏幕配置
// NOTE: Single 可以看作是特殊的显示模式，和 Mirror,Extend 等模式共用 SysMonitorModeConfig 结构可以保持设计上的统一，不必在乎里面有 Monitors
type SysScreenConfig struct {
	Mirror      *SysMonitorModeConfig            `json:",omitempty"`
	Extend      *SysMonitorModeConfig            `json:",omitempty"`
	Single      *SysMonitorModeConfig            `json:",omitempty"`
	OnlyOneMap  map[string]*SysMonitorModeConfig `json:",omitempty"`
	OnlyOneUuid string                           `json:",omitempty"`
}

// monitorConfigsResolvable 判断一组显示器配置里的 UUID 是否都能在 monitors 中找到。
func monitorConfigsResolvable(cfgs SysMonitorConfigs, monitors Monitors) bool {
	for _, mc := range cfgs {
		if mc == nil {
			// 空条目无法 apply，按不可解析处理，避免写坏配置后在
			// getByUuidAndNameWithMonitor 里解引用 nil。
			return false
		}
		if monitors.GetByUuid(mc.UUID) == nil {
			return false
		}
	}
	return true
}

// screenCfgUuidsResolvable 判断一条屏幕配置里所有显示器配置的 UUID 是否都能在
// monitors 中找到。key 被改写成当前 UUID 之后，内层配置如果仍停留在旧 UUID，
// apply 时就匹配不到任何显示器；这类配置必须放弃改写，避免写出坏配置。
//
// OnlyOne 还需要校验选择器本身：OnlyOneUuid 和 OnlyOneMap 的 key 都必须能
// 对应到当前显示器，并且 map key 要与其内层显示器配置的 UUID 一致，否则
// applyModeOnlyOne 会找不到保存的选择，或者把选择套到另一台显示器上。
func screenCfgUuidsResolvable(screenCfg *SysScreenConfig, monitors Monitors) bool {
	if screenCfg == nil {
		return true
	}
	for _, cfg := range []*SysMonitorModeConfig{screenCfg.Mirror, screenCfg.Extend, screenCfg.Single} {
		if cfg == nil {
			continue
		}
		if !monitorConfigsResolvable(cfg.Monitors, monitors) {
			return false
		}
	}
	for uuid, cfg := range screenCfg.OnlyOneMap {
		monitor := monitors.GetByUuid(uuid)
		if uuid == "" || monitor == nil || monitor.uuid != uuid {
			return false
		}
		if cfg == nil || len(cfg.Monitors) == 0 {
			return false
		}
		matched := false
		for _, mc := range cfg.Monitors {
			if mc == nil {
				return false
			}
			inner := monitors.GetByUuid(mc.UUID)
			if inner == nil || inner.uuid != mc.UUID {
				return false
			}
			if mc.UUID == uuid {
				matched = true
			}
		}
		if !matched {
			return false
		}
	}
	if screenCfg.OnlyOneUuid != "" {
		monitor := monitors.GetByUuid(screenCfg.OnlyOneUuid)
		if monitor == nil || monitor.uuid != screenCfg.OnlyOneUuid {
			return false
		}
		if _, ok := screenCfg.OnlyOneMap[screenCfg.OnlyOneUuid]; !ok {
			return false
		}
	}
	return true
}

// userScreenCfgUuidsResolvable 判断用户配置里 OnlyOne 的 uuid key 是否都能在
// monitors 中找到。
func userScreenCfgUuidsResolvable(usc UserScreenConfig, monitors Monitors) bool {
	for key := range usc {
		if !strings.HasPrefix(key, KeyModeOnlyOnePrefix) {
			continue
		}
		uuid := strings.TrimPrefix(key, KeyModeOnlyOnePrefix)
		if uuid == "" {
			return false
		}
		if monitors.GetByUuid(uuid) == nil {
			return false
		}
	}
	return true
}

func isCurrentVersionUuid(uuid string) bool {
	return strings.HasSuffix(uuid, "|v1")
}

func (c *SysScreenConfig) updateUuid(monitors Monitors) (result *SysScreenConfig, overallChanged bool) {
	if c == nil {
		return nil, false
	}

	result = &SysScreenConfig{}

	if c.Mirror != nil {
		changed := false
		result.Mirror, changed = c.Mirror.updateUuid(monitors)
		overallChanged = overallChanged || changed
	}
	if c.Extend != nil {
		changed := false
		result.Extend, changed = c.Extend.updateUuid(monitors)
		overallChanged = overallChanged || changed
	}
	if c.Single != nil {
		changed := false
		result.Single, changed = c.Single.updateUuid(monitors)
		overallChanged = overallChanged || changed
	}
	if len(c.OnlyOneMap) > 0 {
		result.OnlyOneMap = make(map[string]*SysMonitorModeConfig, len(c.OnlyOneMap))
		for uuid, config := range c.OnlyOneMap {
			changed := false
			uuid, changed = updateUuid(uuid, monitors)
			overallChanged = overallChanged || changed

			result.OnlyOneMap[uuid], changed = config.updateUuid(monitors)
			overallChanged = overallChanged || changed
		}
	}

	changed := false
	result.OnlyOneUuid, changed = updateUuid(c.OnlyOneUuid, monitors)
	overallChanged = overallChanged || changed

	return result, overallChanged
}

func updateUuid(uuid string, monitors Monitors) (newUuid string, change bool) {
	if uuid == "" {
		return "", false
	}
	if isCurrentVersionUuid(uuid) {
		return uuid, false
	}
	monitor := monitors.GetByUuid(uuid)
	if monitor != nil {
		return monitor.uuid, true
	}
	// 放弃修改
	return uuid, false
}

// uuidEdidFingerprint 从 v1 UUID（形如 name|md5|v1）中取出 EDID 指纹。
func uuidEdidFingerprint(uuid string) string {
	parts := strings.Split(uuid, "|")
	if len(parts) != 3 || parts[2] != "v1" || parts[1] == "" {
		return ""
	}
	return parts[1]
}

// duplicateUuidMigration 描述旧「重复 UUID」配置到当前显示器的映射。
//
// 旧版本给相同 EDID 的显示器生成相同 UUID，屏幕配置 key 里会出现重复 UUID，
// 升级后这些 key 无法再被匹配。迁移只依赖 UUID 中的 EDID 指纹和配置条目的
// Name：数量对不上或名称无法唯一确定时放弃迁移，避免把布局写到错误的显示器。
type duplicateUuidMigration struct {
	groups   map[string]Monitors // 旧 UUID -> 当前显示器
	monitors Monitors            // 该 key 涉及的全部当前显示器
}

func planDuplicateUuidMigration(monitorUuids []string, monitors Monitors) (*duplicateUuidMigration, bool) {
	if len(monitorUuids) < 2 || len(monitors) < 2 {
		return nil, false
	}

	uuidCount := make(map[string]int, len(monitorUuids))
	hasDuplicate := false
	for _, uuid := range monitorUuids {
		uuidCount[uuid]++
		if uuidCount[uuid] > 1 {
			hasDuplicate = true
		}
	}
	if !hasDuplicate {
		return nil, false
	}
	key := strings.Join(monitorUuids, monitorsIdDelimiter)

	// 必须用 realConnected（物理连接）而不是 Connected（有 CRTC 才算），
	// 与调用方 getConnectedMonitors 保持一致：物理插着但被禁用的同型号屏
	// 也要计入，否则数量对不上会白白放弃迁移。
	monitorsByFingerprint := make(map[string]Monitors)
	for _, monitor := range monitors {
		if !monitor.realConnected || len(monitor.edid) < 128 {
			continue
		}
		fingerprint := edidFingerprint(monitor.edid)
		if fingerprint == "" {
			continue
		}
		monitorsByFingerprint[fingerprint] = append(monitorsByFingerprint[fingerprint], monitor)
	}

	migration := &duplicateUuidMigration{groups: make(map[string]Monitors, len(uuidCount))}
	claimed := make(map[*Monitor]struct{}, len(monitors))
	for uuid, count := range uuidCount {
		fingerprint := uuidEdidFingerprint(uuid)
		if fingerprint == "" {
			logger.Warningf("skip duplicate uuid migration for key %q: cannot parse EDID fingerprint from uuid %q", key, uuid)
			return nil, false
		}
		candidates := monitorsByFingerprint[fingerprint]
		if len(candidates) != count {
			logger.Warningf("skip duplicate uuid migration for key %q: %d current monitors match fingerprint %q, but old key uses uuid %d times",
				key, len(candidates), fingerprint, count)
			return nil, false
		}
		for _, monitor := range candidates {
			if _, ok := claimed[monitor]; ok {
				logger.Warningf("skip duplicate uuid migration for key %q: monitor %q matched more than once", key, monitor.Name)
				return nil, false
			}
			claimed[monitor] = struct{}{}
		}
		migration.groups[uuid] = candidates
		migration.monitors = append(migration.monitors, candidates...)
	}
	if len(migration.monitors) != len(monitorUuids) {
		logger.Warningf("skip duplicate uuid migration for key %q: %d current monitors match %d old uuids",
			key, len(migration.monitors), len(monitorUuids))
		return nil, false
	}
	return migration, true
}

// matchMonitorByGeometry 在剩余显示器中按位置和分辨率寻找唯一匹配。
// 旧配置的 Name 可能被历史逻辑写成空或错误值，几何信息是最后可用的线索；
// 只有唯一匹配时才采用，镜像等无法区分的场景仍然放弃迁移。
func (m *duplicateUuidMigration) matchMonitorByGeometry(monitorCfg *SysMonitorConfig, assigned map[*Monitor]struct{}) *Monitor {
	fingerprint := uuidEdidFingerprint(monitorCfg.UUID)
	var matched *Monitor
	for _, monitor := range m.monitors {
		if _, ok := assigned[monitor]; ok {
			continue
		}
		if fingerprint != edidFingerprint(monitor.edid) {
			continue
		}
		if monitorCfg.X != monitor.X || monitorCfg.Y != monitor.Y {
			continue
		}
		if monitorCfg.Width != 0 && (monitorCfg.Width != monitor.Width || monitorCfg.Height != monitor.Height) {
			continue
		}
		if matched != nil {
			return nil
		}
		matched = monitor
	}
	return matched
}

// remapMonitorUuids 按 Name 把配置条目对应到当前显示器，并写入新 UUID。
// Name 无法确定时退回几何匹配，仍不唯一则放弃整条配置的迁移。
func (m *duplicateUuidMigration) remapMonitorUuids(config *SysMonitorModeConfig, byName map[string]*Monitor) bool {
	if config == nil {
		return true
	}
	assigned := make(map[*Monitor]struct{}, len(config.Monitors))
	for _, monitorCfg := range config.Monitors {
		monitor := byName[monitorCfg.Name]
		if monitor != nil {
			if _, ok := assigned[monitor]; ok {
				monitor = nil
			}
		}
		if monitor == nil || uuidEdidFingerprint(monitorCfg.UUID) != edidFingerprint(monitor.edid) {
			monitor = m.matchMonitorByGeometry(monitorCfg, assigned)
		}
		if monitor == nil {
			return false
		}
		assigned[monitor] = struct{}{}
		monitorCfg.UUID = monitor.uuid
		monitorCfg.Name = monitor.Name
	}
	return true
}

// migrateDuplicateUuid 尝试把一条旧屏幕配置迁移到当前显示器。
// 返回迁移后的配置；false 表示无法安全迁移，调用方应保留原配置。
func (c *SysScreenConfig) migrateDuplicateUuid(migration *duplicateUuidMigration) (*SysScreenConfig, bool) {
	byName := make(map[string]*Monitor, len(migration.monitors))
	for _, monitor := range migration.monitors {
		if monitor.Name == "" {
			return nil, false
		}
		if _, ok := byName[monitor.Name]; ok {
			return nil, false
		}
		byName[monitor.Name] = monitor
	}

	result := c.clone()
	// Mirror/Extend 是“这套显示器”的完整布局，条目数必须覆盖
	// migration.monitors；否则迁移出的新 key 会漏掉显示器，apply 时漏掉的
	// 那台会被 disable（黑屏）。数量不齐时整体放弃迁移，保留旧 key。
	// Single 是单显示器布局（只保存一台），不能要求它覆盖完整拓扑，否则
	// 一条 Single 配置就会阻止整条屏幕配置的迁移。
	for _, config := range []*SysMonitorModeConfig{result.Mirror, result.Extend} {
		if config != nil && len(config.Monitors) != len(migration.monitors) {
			logger.Warningf("skip duplicate uuid migration: config has %d monitor configs, want %d",
				len(config.Monitors), len(migration.monitors))
			return nil, false
		}
	}
	for _, config := range []*SysMonitorModeConfig{result.Mirror, result.Extend, result.Single} {
		if !migration.remapMonitorUuids(config, byName) {
			return nil, false
		}
	}

	migratedOnlyOne := make(map[string]string, len(result.OnlyOneMap))
	if len(result.OnlyOneMap) > 0 {
		onlyOneMap := make(map[string]*SysMonitorModeConfig, len(result.OnlyOneMap))
		for oldUuid, config := range result.OnlyOneMap {
			if config == nil || len(config.Monitors) != 1 {
				onlyOneMap[oldUuid] = config
				continue
			}
			monitorCfg := config.Monitors[0]
			monitor := byName[monitorCfg.Name]
			if monitor == nil {
				monitor = migration.matchMonitorByGeometry(monitorCfg, nil)
			}
			if monitor == nil || uuidEdidFingerprint(oldUuid) != edidFingerprint(monitor.edid) {
				onlyOneMap[oldUuid] = config
				continue
			}
			monitorCfg.UUID = monitor.uuid
			monitorCfg.Name = monitor.Name
			onlyOneMap[monitor.uuid] = config
			migratedOnlyOne[oldUuid] = monitor.uuid
			if oldUuid == c.OnlyOneUuid {
				result.OnlyOneUuid = monitor.uuid
			}
		}
		result.OnlyOneMap = onlyOneMap
	}
	if c.OnlyOneUuid != "" {
		// OnlyOneUuid 指向的条目不存在或无法映射时放弃整条配置的迁移，
		// 否则迁移后 OnlyOne 选择会静默丢失并回退到默认主屏。
		newUuid, ok := migratedOnlyOne[c.OnlyOneUuid]
		if !ok {
			logger.Warningf("skip duplicate uuid migration: OnlyOneUuid %q cannot be mapped to a current monitor", c.OnlyOneUuid)
			return nil, false
		}
		result.OnlyOneUuid = newUuid
	}
	if result.Single != nil && len(result.Single.Monitors) != 1 {
		logger.Warningf("skip duplicate uuid migration: Single has %d monitor configs, want 1", len(result.Single.Monitors))
		return nil, false
	}
	if !screenCfgUuidsResolvable(result, migration.monitors) {
		logger.Warningf("skip duplicate uuid migration: migrated config still has stale inner uuids")
		return nil, false
	}
	return result, true
}

// migrateDuplicateUuidFillModes 把旧重复 UUID 对应的填充模式复制到新 UUID。
func (cfg *SysConfig) migrateDuplicateUuidFillModes(migration *duplicateUuidMigration) {
	if len(cfg.FillModes) == 0 {
		return
	}
	// 旧 key 不删除：同一 EDID 组的显示器可能只接入了子集，旧 key 还要服务
	// 尚未接入的同类显示器；删除会让它们以后拿不到填充模式。
	for oldUuid, group := range migration.groups {
		prefix := oldUuid + fillModeKeyDelimiter
		for key, value := range cfg.FillModes {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			suffix := key[len(oldUuid):]
			for _, monitor := range group {
				if monitor.uuid == oldUuid {
					continue
				}
				newKey := monitor.uuid + suffix
				if _, ok := cfg.FillModes[newKey]; !ok {
					cfg.FillModes[newKey] = value
				}
			}
		}
	}
}

// scoreDuplicateUuidCandidate 用当前实际布局给候选旧配置打分：多个历史 key
// 可能映射到同一个新 key（例如不同时期探测到的不同端口名），应选择与用户
// 当前所见布局最接近的那条，而不是依赖 map 遍历顺序。
func scoreDuplicateUuidCandidate(screenCfg *SysScreenConfig, byName map[string]*Monitor, displayMode byte) int {
	var modeCfg *SysMonitorModeConfig
	switch displayMode {
	case DisplayModeMirror:
		modeCfg = screenCfg.Mirror
	case DisplayModeExtend:
		modeCfg = screenCfg.Extend
	case DisplayModeOnlyOne:
		modeCfg = screenCfg.OnlyOneMap[screenCfg.OnlyOneUuid]
		if modeCfg == nil {
			// OnlyOneUuid 未记录或已失效时按排序后第一个有效条目，
			// 避免依赖 map 的随机遍历顺序。
			keys := make([]string, 0, len(screenCfg.OnlyOneMap))
			for key := range screenCfg.OnlyOneMap {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				if config := screenCfg.OnlyOneMap[key]; config != nil {
					modeCfg = config
					break
				}
			}
		}
	default:
		modeCfg = screenCfg.Single
	}
	if modeCfg == nil {
		return 0
	}

	score := 0
	for _, monitorCfg := range modeCfg.Monitors {
		monitor := byName[monitorCfg.Name]
		if monitor == nil {
			continue
		}
		if monitorCfg.X == monitor.X && monitorCfg.Y == monitor.Y {
			score += 2
		}
		if monitorCfg.Width == monitor.Width && monitorCfg.Height == monitor.Height {
			score++
		}
		if monitorCfg.Enabled == monitor.Enabled {
			score++
		}
		if diff := monitorCfg.RefreshRate - monitor.RefreshRate; diff > -0.01 && diff < 0.01 {
			score++
		}
	}
	return score
}

// migrateDuplicateUuidScreens 迁移旧版本因 EDID 相同而生成重复 UUID 的屏幕配置。
// 只有 UUID 数量与当前显示器一一对应、且每个配置条目的 Name 都能唯一确定时才迁移。
func (cfg *SysConfig) migrateDuplicateUuidScreens(monitors Monitors) (changed bool, preferred map[string]string) {
	if len(cfg.Screens) == 0 {
		return false, nil
	}

	byName := make(map[string]*Monitor, len(monitors))
	for _, monitor := range monitors {
		byName[monitor.Name] = monitor
	}

	keys := make([]string, 0, len(cfg.Screens))
	for key := range cfg.Screens {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	type candidate struct {
		screenCfg *SysScreenConfig
		migration *duplicateUuidMigration
		oldKey    string
		score     int
	}
	chosen := make(map[string]*candidate)
	for _, key := range keys {
		uuids := strings.Split(key, monitorsIdDelimiter)
		migration, ok := planDuplicateUuidMigration(uuids, monitors)
		if !ok {
			continue
		}
		screenCfg := cfg.Screens[key]
		if screenCfg == nil {
			continue
		}
		newScreenCfg, ok := screenCfg.migrateDuplicateUuid(migration)
		if !ok {
			logger.Warningf("skip duplicate uuid migration for key %q: cannot map every monitor config to a current monitor", key)
			continue
		}
		newKey := migration.monitors.getMonitorsId().v1
		if newKey == "" || newKey == key {
			continue
		}
		item := &candidate{
			screenCfg: newScreenCfg,
			migration: migration,
			oldKey:    key,
			score:     scoreDuplicateUuidCandidate(newScreenCfg, byName, cfg.DisplayMode),
		}
		if old, ok := chosen[newKey]; !ok || item.score > old.score {
			chosen[newKey] = item
		}
	}
	if len(chosen) == 0 {
		return false, nil
	}

	// 记录每个新 key 由 SysConfig 选中的旧 key，供 UserConfig 在多个历史
	// key 竞争同一新 key 时保持同样的选择；即使新 key 已存在未被采用，
	// 这个选择仍然是当前布局下最可信的历史来源。
	preferred = make(map[string]string, len(chosen))
	for newKey, item := range chosen {
		preferred[item.oldKey] = newKey
	}

	// 只有真正写入 cfg.Screens[newKey] 的旧 key 才删除；未被采用的旧 key
	// （例如第一次迁移失败后默认布局已经写进新 key）必须保留，供后续重试
	// 和回滚，否则旧布局会永久丢失。
	deletedKeys := make(map[string]struct{}, len(chosen))
	for newKey, item := range chosen {
		if _, ok := cfg.Screens[newKey]; ok {
			logger.Debugf("duplicate uuid screen config %q already exists, keep legacy key %q for retry", newKey, item.oldKey)
			continue
		}
		if !screenCfgUuidsResolvable(item.screenCfg, item.migration.monitors) {
			// 迁移结果里仍有无法解析的 OnlyOne/内层 UUID 时，不能写入新 key，
			// 否则会得到“新 key + 旧内层 UUID”的坏配置。
			logger.Warningf("skip duplicate uuid migration for key %q: migrated config still has stale inner uuids", item.oldKey)
			continue
		}
		cfg.Screens[newKey] = item.screenCfg
		deletedKeys[item.oldKey] = struct{}{}
		logger.Infof("migrate duplicate uuid screen config to %q", newKey)
		cfg.migrateDuplicateUuidFillModes(item.migration)
	}
	if len(deletedKeys) == 0 {
		return false, preferred
	}
	for key := range deletedKeys {
		delete(cfg.Screens, key)
	}
	return true, preferred
}

// migrateDuplicateUuidScreens 迁移用户配置中旧重复 UUID 的 key。
// preferred 是 SysConfig 迁移时为每个新 key 选中的旧 key（oldKey -> newKey），
// 多个历史 key 竞争同一新 key 时优先跟随它；为空时退回按键名排序的第一条。
func (cfg *UserConfig) migrateDuplicateUuidScreens(monitors Monitors, preferred map[string]string) (changed bool) {
	keys := make([]string, 0, len(cfg.Screens))
	for key := range cfg.Screens {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	preferredOldKey := make(map[string]string, len(preferred))
	for oldKey, newKey := range preferred {
		if oldKey != "" && newKey != "" {
			preferredOldKey[newKey] = oldKey
		}
	}

	type candidate struct {
		oldKey string
		result UserScreenConfig
	}
	chosen := make(map[string]*candidate)
	for _, key := range keys {
		screenCfg := cfg.Screens[key]
		uuids := strings.Split(key, monitorsIdDelimiter)
		migration, ok := planDuplicateUuidMigration(uuids, monitors)
		if !ok {
			continue
		}
		newKey := migration.monitors.getMonitorsId().v1
		if newKey == "" || newKey == key {
			continue
		}
		result := make(UserScreenConfig, len(screenCfg))
		for modeKey, modeCfg := range screenCfg {
			if strings.HasPrefix(modeKey, KeyModeOnlyOnePrefix) {
				oldUuid := strings.TrimPrefix(modeKey, KeyModeOnlyOnePrefix)
				group, ok := migration.groups[oldUuid]
				if !ok || len(group) == 0 {
					// uuid 无法映射时保留原条目，避免用户 OnlyOne 设置静默丢失。
					result[modeKey] = modeCfg
					continue
				}
				for _, monitor := range group {
					// 每个 key 使用独立副本，避免多台显示器共享同一个配置指针、
					// 后续修改一台的色温/模式时连带改到其他显示器。
					result[KeyModeOnlyOnePrefix+monitor.uuid] = modeCfg.clone()
				}
				continue
			}
			result[modeKey] = modeCfg
		}
		item := &candidate{oldKey: key, result: result}
		old, exists := chosen[newKey]
		if !exists || (preferredOldKey[newKey] == key && old.oldKey != key) {
			chosen[newKey] = item
		}
	}

	for newKey, item := range chosen {
		if _, ok := cfg.Screens[newKey]; ok {
			// 新 key 已存在时不覆盖用户当前配置，也保留旧 key 供后续重试/回滚。
			logger.Debugf("duplicate uuid user config %q already exists, keep legacy key %q for retry", newKey, item.oldKey)
			continue
		}
		cfg.Screens[newKey] = item.result
		logger.Infof("migrate duplicate uuid user config to %q", newKey)
		delete(cfg.Screens, item.oldKey)
		changed = true
	}
	return changed
}

// 更新配置中的所有 uuid 的版本
func (c *SysMonitorModeConfig) updateUuid(monitors Monitors) (*SysMonitorModeConfig, bool) {
	if c == nil {
		return nil, false
	}
	monitorConfigs := c.Monitors
	for _, monitorCfg := range monitorConfigs {
		if monitorCfg == nil {
			// 空条目无法 remap，保持原配置，交给 screenCfgUuidsResolvable
			// 拒绝 key 改写，避免后续解引用 nil。
			return &SysMonitorModeConfig{Monitors: monitorConfigs}, false
		}
	}
	hasChanged := false
	outMonitorCfgs := make(SysMonitorConfigs, 0, len(monitorConfigs))
	for _, monitorCfg := range monitorConfigs {
		if !isCurrentVersionUuid(monitorCfg.UUID) {
			monitor := monitors.GetByUuid(monitorCfg.UUID)
			if monitor != nil {
				outMonitorCfg := *monitorCfg
				// 更新 uuid
				outMonitorCfg.UUID = monitor.uuid
				hasChanged = true
				outMonitorCfgs = append(outMonitorCfgs, &outMonitorCfg)
			}
		} else {
			outMonitorCfgs = append(outMonitorCfgs, monitorCfg)
		}
	}
	result := SysMonitorModeConfig{}
	if hasChanged && len(outMonitorCfgs) == len(monitorConfigs) {
		result.Monitors = outMonitorCfgs
	} else {
		// 放弃更新 uuid
		result.Monitors = monitorConfigs
	}
	return &result, hasChanged
}

func (c *SysScreenConfig) clone() *SysScreenConfig {
	if c == nil {
		return nil
	}
	result := &SysScreenConfig{
		Mirror:      c.Mirror.clone(),
		Extend:      c.Extend.clone(),
		Single:      c.Single.clone(),
		OnlyOneUuid: c.OnlyOneUuid,
	}
	if len(c.OnlyOneMap) > 0 {
		result.OnlyOneMap = make(map[string]*SysMonitorModeConfig, len(c.OnlyOneMap))
		for uuid, config := range c.OnlyOneMap {
			result.OnlyOneMap[uuid] = config.clone()
		}
	}
	return result
}

func (c *SysScreenConfig) fix() {
	if c.Mirror != nil {
		c.Mirror.fix()
	}
	if c.Extend != nil {
		c.Extend.fix()
	}
	if c.Single != nil {
		c.Single.fix()
	}
	for uuid, config := range c.OnlyOneMap {
		if config != nil {
			config.fix()
		} else {
			delete(c.OnlyOneMap, uuid)
		}
	}
}

type SysMonitorModeConfig struct {
	Monitors SysMonitorConfigs
}

func (c *SysMonitorModeConfig) fix() {
	for _, monitor := range c.Monitors {
		if monitor != nil {
			monitor.fix()
		}
	}
}

func (c *SysMonitorModeConfig) clone() *SysMonitorModeConfig {
	if c == nil {
		return nil
	}
	return &SysMonitorModeConfig{
		Monitors: c.Monitors.clone(),
	}
}

type SysMonitorConfig struct {
	UUID        string
	Name        string
	Enabled     bool
	X           int16
	Y           int16
	Width       uint16
	Height      uint16
	Rotation    uint16
	Reflect     uint16
	RefreshRate float64
	Brightness  float64
	Primary     bool
}

func (c *SysMonitorConfig) fix() {
	// c.Enable 为 false，但 c.Primary 为 true 的，错误情况
	if !c.Enabled && c.Primary {
		c.Primary = false
	}
	if !isValidBrightness(c.Brightness) {
		c.Brightness = 1
	}
}

func (c *SysMonitorConfig) modify(changes monitorChanges) {
	for name, value := range changes {
		var ok bool
		switch name {
		case monitorPropX:
			c.X, ok = value.(int16)
		case monitorPropY:
			c.Y, ok = value.(int16)
		case monitorPropWidth:
			c.Width, ok = value.(uint16)
		case monitorPropHeight:
			c.Height, ok = value.(uint16)
		case monitorPropRotation:
			c.Rotation, ok = value.(uint16)
		case monitorPropRefreshRate:
			c.RefreshRate, ok = value.(float64)
		case monitorPropEnabled:
			c.Enabled, ok = value.(bool)
		default:
			ok = true
			logger.Warningf("invalid monitor property name, uuid: %v, name: %v", c.UUID, name)
		}

		if !ok {
			logger.Warningf("failed to set value, uuid: %v, name: %v, value: %v", c.UUID, name, value)
		} else {
			logger.Debugf("config %v set value %v = %v", c.UUID, name, value)
		}
	}
}

func isValidBrightness(value float64) bool {
	// 不含 0
	return value > 0 && value <= 1
}

type SysMonitorConfigs []*SysMonitorConfig

func (cfgs SysMonitorConfigs) clone() SysMonitorConfigs {
	if cfgs == nil {
		return nil
	}
	result := make(SysMonitorConfigs, len(cfgs))
	for i, config := range cfgs {
		if config == nil {
			result[i] = nil
			continue
		}
		configCp := *config
		result[i] = &configCp
	}
	return result
}

func (s *SysScreenConfig) getSingleMonitorConfigs() SysMonitorConfigs {
	if s == nil || s.Single == nil {
		return nil
	}
	return s.Single.Monitors
}

func (s *SysScreenConfig) getMonitorConfigs(mode uint8, uuid string) SysMonitorConfigs {
	if s == nil {
		return nil
	}
	switch mode {
	case DisplayModeMirror:
		if s.Mirror == nil {
			return nil
		}
		return s.Mirror.Monitors

	case DisplayModeExtend:
		if s.Extend == nil {
			return nil
		}
		return s.Extend.Monitors

	case DisplayModeOnlyOne:
		if uuid == "" {
			return nil
		}
		config := s.OnlyOneMap[uuid]
		if config != nil {
			return config.Monitors
		}
	}

	return nil
}

func (s *SysScreenConfig) setSingleMonitorConfigs(configs SysMonitorConfigs) {
	if s.Single == nil {
		s.Single = &SysMonitorModeConfig{}
	}
	s.Single.Monitors = configs
}

func (s *SysScreenConfig) setMonitorConfigs(mode uint8, uuid string, configs SysMonitorConfigs) {
	switch mode {
	case DisplayModeMirror:
		if s.Mirror == nil {
			s.Mirror = &SysMonitorModeConfig{}
		}
		s.Mirror.Monitors = configs

	case DisplayModeExtend:
		if s.Extend == nil {
			s.Extend = &SysMonitorModeConfig{}
		}
		s.Extend.Monitors = configs

	case DisplayModeOnlyOne:
		s.setMonitorConfigsOnlyOne(uuid, configs)
	}
}

func (s *SysScreenConfig) setMonitorConfigsOnlyOne(uuid string, configs SysMonitorConfigs) {
	if uuid == "" {
		return
	}
	if s.OnlyOneMap == nil {
		s.OnlyOneMap = make(map[string]*SysMonitorModeConfig)
	}

	if s.OnlyOneMap[uuid] == nil {
		s.OnlyOneMap[uuid] = &SysMonitorModeConfig{}
	}

	if len(configs) > 1 {
		// 去除非使能的 monitor
		var tmpCfg *SysMonitorConfig
		for _, config := range configs {
			if config.Enabled {
				tmpCfg = config
				break
			}
		}
		if tmpCfg != nil {
			configs = SysMonitorConfigs{tmpCfg}
		}
	}

	s.OnlyOneMap[uuid].Monitors = configs
}

func (cfgs SysMonitorConfigs) getByUuid(uuid string) *SysMonitorConfig {
	for _, mc := range cfgs {
		if mc != nil && uuid == mc.UUID {
			return mc
		}
	}
	return nil
}

// getByUuidAndNameWithMonitor 优先用 UUID + Name 精确匹配配置，并可利用当前
// 显示器的几何信息消除重复 UUID 的歧义。UUID 唯一时行为与旧实现完全一致：
// Name 不匹配仍回退到该 UUID 的唯一配置，避免旧配置导致显示器被禁用。
// UUID 重复且 Name 不匹配时，只有与当前显示器 X/Y/Width/Height 完全一致
// 且唯一的配置才会被采用；否则返回 nil，避免多台显示器被写入相同坐标。
func (cfgs SysMonitorConfigs) getByUuidAndNameWithMonitor(uuid, name string, monitor *Monitor) *SysMonitorConfig {
	if name != "" {
		for _, mc := range cfgs {
			if mc != nil && uuid == mc.UUID && name == mc.Name {
				return mc
			}
		}
	}

	var matches SysMonitorConfigs
	for _, mc := range cfgs {
		if mc != nil && uuid == mc.UUID {
			matches = append(matches, mc)
		}
	}
	if len(matches) <= 1 {
		if len(matches) == 1 {
			return matches[0]
		}
		return nil
	}

	if monitor == nil {
		logger.Warningf("duplicate uuid %q has %d configs and no monitor information to disambiguate", uuid, len(matches))
		return nil
	}

	var matched *SysMonitorConfig
	for _, mc := range matches {
		if mc.X != monitor.X || mc.Y != monitor.Y ||
			mc.Width != monitor.Width || mc.Height != monitor.Height {
			continue
		}
		if matched != nil {
			logger.Warningf("duplicate uuid %q has multiple configs matching monitor %s geometry, skip", uuid, monitor.Name)
			return nil
		}
		matched = mc
	}
	if matched == nil {
		logger.Warningf("duplicate uuid %q has no config matching monitor %s geometry, skip", uuid, monitor.Name)
	}
	return matched
}

// countByUuid 返回配置中同一 UUID 出现的次数。
func (cfgs SysMonitorConfigs) countByUuid(uuid string) int {
	count := 0
	for _, mc := range cfgs {
		if mc != nil && mc.UUID == uuid {
			count++
		}
	}
	return count
}

func (cfgs SysMonitorConfigs) setPrimaryByUuidAndName(uuid, name string) {
	if name != "" {
		matched := false
		for _, mc := range cfgs {
			if mc != nil && mc.UUID == uuid && mc.Name == name {
				matched = true
				break
			}
		}
		if !matched {
			// 与 getByUuidAndNameWithMonitor 的兼容兜底一致：Name 过期时按 UUID
			// 设置，不能把所有配置的 Primary 都清掉。但重复 UUID 时按 UUID 会
			// 把同一条 UUID 的多条配置全部设成 Primary，必须放弃修改。
			if cfgs.countByUuid(uuid) > 1 {
				logger.Warningf("duplicate uuid %q with stale name %q, keep primary unchanged", uuid, name)
				return
			}
			name = ""
		}
	}

	for _, mc := range cfgs {
		if mc == nil {
			continue
		}
		mc.Primary = mc.UUID == uuid && (name == "" || mc.Name == name)
	}
}

// setPrimaryConfig 把已经通过 UUID+Name/几何消歧唯一匹配到的 target 配置设为
// 主屏，其余配置一律清除非主屏标记。
// 重复 UUID 时不能再按 UUID+Name 二次查找：Name 过期会退化成只按 UUID 匹配，
// 从而把同一 UUID 的多条配置全部置为 Primary。
func (cfgs SysMonitorConfigs) setPrimaryConfig(target *SysMonitorConfig) {
	if target == nil {
		return
	}

	for _, mc := range cfgs {
		if mc == nil {
			continue
		}
		mc.Primary = mc == target
	}
}

// cfgs 和 otherCfgs 之间是否仅亮度不同
// 前置条件：cfgs 和 otherCfgs 不相同
func (cfgs SysMonitorConfigs) onlyBrNotEq(otherCfgs SysMonitorConfigs) bool {
	if len(cfgs) != len(otherCfgs) {
		return false
	}
	// 除了亮度设置为 0， 其他字段都复制
	partCpCfgs := func(cfgs SysMonitorConfigs) SysMonitorConfigs {
		copyCfgs := make(SysMonitorConfigs, len(cfgs))
		for i, cfg := range cfgs {
			cpCfg := &SysMonitorConfig{}
			*cpCfg = *cfg
			cpCfg.Brightness = 0
			copyCfgs[i] = cpCfg
		}
		return copyCfgs
	}

	c1 := partCpCfgs(cfgs)
	c2 := partCpCfgs(otherCfgs)
	// 把亮度都安全的设置为0, 如果 c1 和 c2 是相同的，则可以说明是仅亮度不同。
	if reflect.DeepEqual(c1, c2) {
		return true
	}
	return false
}

func (cfgs SysMonitorConfigs) sort() {
	sort.Slice(cfgs, func(i, j int) bool {
		return strings.Compare(cfgs[i].UUID, cfgs[j].UUID) < 0
	})
}
