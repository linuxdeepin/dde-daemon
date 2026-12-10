// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"fmt"
	"testing"

	"github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/suite"
)

func TestParseKWinBlackScreenDelay(t *testing.T) {
	delay, ok := parseKWinBlackScreenDelay(int64(1500))
	assert.True(t, ok)
	assert.Equal(t, int64(1500), delay)

	delay, ok = parseKWinBlackScreenDelay(float64(2000))
	assert.True(t, ok)
	assert.Equal(t, int64(2000), delay)

	_, ok = parseKWinBlackScreenDelay(int64(-1))
	assert.False(t, ok)

	_, ok = parseKWinBlackScreenDelay(int64(60001))
	assert.False(t, ok)

	_, ok = parseKWinBlackScreenDelay(float64(1.5))
	assert.False(t, ok)

	_, ok = parseKWinBlackScreenDelay("1500")
	assert.False(t, ok)
}

type UnitTestSuite struct {
	suite.Suite
	m *Manager
}

func (s *UnitTestSuite) SetupSuite() {
	var err error
	s.m = &Manager{}
	s.m.service, err = dbusutil.NewSessionService()
	if err != nil {
		s.T().Skip(fmt.Sprintf("failed to get service: %v", err))
	}

	s.m.sysBus, err = dbus.SystemBus()
	if err != nil {
		s.T().Skip(fmt.Sprintf("failed to get service: %v", err))
	}
}

func (s *UnitTestSuite) Test_initScreenRotation() {
	s.m.initScreenRotation()
}

func TestUnitTestSuite(t *testing.T) {
	suite.Run(t, new(UnitTestSuite))
}

func newMirrorTestManager() *Manager {
	m := &Manager{}
	m.sysConfig.Config.Screens = make(map[string]*SysScreenConfig)
	return m
}

func newMirrorTestMonitor(id uint32, name, uuid string) *Monitor {
	mode := ModeInfo{Width: 1920, Height: 1080, Rate: 60}
	return &Monitor{
		ID:        id,
		Name:      name,
		uuid:      uuid,
		Connected: true,
		BestMode:  mode,
		Modes:     []ModeInfo{mode},
	}
}

func Test_getInheritedPrimaryMonitor(t *testing.T) {
	edp := newMirrorTestMonitor(1, "eDP-1", "uuid-edp")
	hdmi := newMirrorTestMonitor(2, "HDMI-0", "uuid-hdmi")
	monitors := Monitors{edp, hdmi}
	id := monitorsId{v1: "uuid-edp,uuid-hdmi"}
	m := newMirrorTestManager()

	// 扩展模式下用当前主屏
	m.DisplayMode = DisplayModeExtend
	m.Primary = "HDMI-0"
	assert.Equal(t, hdmi, m.getInheritedPrimaryMonitor(id, monitors))

	// 仅显示模式下当前主屏是用户选中的那块唯一显示器，不代表扩展模式主屏
	m.DisplayMode = DisplayModeOnlyOne
	assert.Nil(t, m.getInheritedPrimaryMonitor(id, monitors))

	// 当前主屏未知时不作继承
	m.DisplayMode = DisplayModeExtend
	m.Primary = ""
	assert.Nil(t, m.getInheritedPrimaryMonitor(id, monitors))

	// randr 1.2 以下的老回退路径会把主屏名设成 Default
	m.Primary = "Default"
	assert.Nil(t, m.getInheritedPrimaryMonitor(id, monitors))

	// 扩展模式下保存的主屏优先，即便当前处于仅显示模式、当前主屏是副屏
	m.DisplayMode = DisplayModeOnlyOne
	m.Primary = "eDP-1"
	saveExtendPrimary(m, id, "uuid-hdmi")
	assert.Equal(t, hdmi, m.getInheritedPrimaryMonitor(id, monitors))

	// 扩展模式下保存的主屏已不在可用显示器列表中：回落到当前主屏
	m.DisplayMode = DisplayModeExtend
	saveExtendPrimary(m, id, "uuid-gone")
	assert.Equal(t, edp, m.getInheritedPrimaryMonitor(id, monitors))
}

func Test_getMirrorConfigs(t *testing.T) {
	edp := newMirrorTestMonitor(1, "eDP-1", "uuid-edp")
	hdmi := newMirrorTestMonitor(2, "HDMI-0", "uuid-hdmi")
	monitors := Monitors{edp, hdmi}
	id := monitorsId{v1: "uuid-edp,uuid-hdmi"}

	// 首次生成复制配置：主屏沿用扩展模式主屏，而不是内置屏优先的默认规则
	m := newMirrorTestManager()
	m.builtinMonitor = edp
	m.DisplayMode = DisplayModeExtend
	m.Primary = "HDMI-0"
	configs, needSaveCfg, err := m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.True(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-hdmi").Primary)
	assert.False(t, configs.getByUuid("uuid-edp").Primary)

	// 没有可继承的主屏时，回落到默认规则（内置屏）
	m.Primary = ""
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.True(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-edp").Primary)
	assert.False(t, configs.getByUuid("uuid-hdmi").Primary)

	// 先切到仅副屏显示，再切复制模式：主屏要跟随扩展模式主屏，而不是那块副屏
	m = newMirrorTestManager()
	m.builtinMonitor = edp
	m.DisplayMode = DisplayModeOnlyOne
	m.Primary = "HDMI-0"
	saveExtendPrimary(m, id, "uuid-edp")
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.True(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-edp").Primary)
	assert.False(t, configs.getByUuid("uuid-hdmi").Primary)

	// 没有扩展模式记录时，仅显示模式下的当前主屏同样不能作为继承源
	m = newMirrorTestManager()
	m.builtinMonitor = edp
	m.DisplayMode = DisplayModeOnlyOne
	m.Primary = "HDMI-0"
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.True(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-edp").Primary)

	// 已保存的复制配置：主屏标记要刷新成当前主屏
	m = newMirrorTestManager()
	m.DisplayMode = DisplayModeExtend
	saveMirrorConfigs := func(primary, disabledName string) {
		configs := SysMonitorConfigs{
			{Name: "eDP-1", UUID: "uuid-edp", Enabled: true},
			{Name: "HDMI-0", UUID: "uuid-hdmi", Enabled: true},
		}
		for _, cfg := range configs {
			cfg.Primary = cfg.Name == primary
			if cfg.Name == disabledName {
				cfg.Enabled = false
			}
		}
		m.sysConfig.Config.Screens[id.v1] = &SysScreenConfig{
			Mirror: &SysMonitorModeConfig{Monitors: configs},
		}
	}

	saveMirrorConfigs("eDP-1", "")
	m.Primary = "HDMI-0"
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.True(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-hdmi").Primary)
	assert.False(t, configs.getByUuid("uuid-edp").Primary)

	// 主屏已经是当前主屏：不需要再存盘
	saveMirrorConfigs("HDMI-0", "")
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.False(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-hdmi").Primary)

	// 没有可继承的主屏：保留已保存的主屏
	saveMirrorConfigs("eDP-1", "")
	m.Primary = ""
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.False(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-edp").Primary)

	// 要继承的主屏在复制配置里未启用：保留已保存的主屏
	saveMirrorConfigs("eDP-1", "HDMI-0")
	m.Primary = "HDMI-0"
	configs, needSaveCfg, err = m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.False(t, needSaveCfg)
	assert.True(t, configs.getByUuid("uuid-edp").Primary)
}

// 重复 UUID 且复制配置 Name 过期时，getMirrorConfigs 必须只把几何命中的
// 唯一配置设为主屏，不能出现多条 Primary。
func Test_getMirrorConfigsDuplicateUuidKeepsSinglePrimary(t *testing.T) {
	const uuid = "@DP-1|hash|v1"

	dp0 := newMirrorTestMonitor(1, "DP-1", uuid)
	dp0.X, dp0.Y, dp0.Width, dp0.Height = 0, 0, 1920, 1080
	dp1 := newMirrorTestMonitor(2, "DP-2", uuid)
	dp1.X, dp1.Y, dp1.Width, dp1.Height = 1920, 0, 1920, 1080
	monitors := Monitors{dp0, dp1}
	id := monitorsId{v1: uuid + "," + uuid}

	m := newMirrorTestManager()
	m.DisplayMode = DisplayModeExtend
	m.Primary = "DP-2"
	m.sysConfig.Config.Screens[id.v1] = &SysScreenConfig{
		Mirror: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: uuid, Name: "DP-8", Enabled: true, X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
			{UUID: uuid, Name: "DP-9", Enabled: true, X: 1920, Y: 0, Width: 1920, Height: 1080},
		}},
	}

	configs, needSaveCfg, err := m.getMirrorConfigs(id, monitors)
	assert.NoError(t, err)
	assert.True(t, needSaveCfg)

	primaryCount := 0
	var primary *SysMonitorConfig
	for _, cfg := range configs {
		if cfg.Primary {
			primaryCount++
			primary = cfg
		}
	}
	assert.Equal(t, 1, primaryCount, "duplicate UUID configs produced multiple primaries: %+v", configs)
	if assert.NotNil(t, primary) {
		assert.Equal(t, "DP-9", primary.Name)
		assert.Equal(t, int16(1920), primary.X)
	}
}

// primaryFillModeKey 不能在 Name 为空或过期时解引用 nil monitor。
func TestPrimaryFillModeKey(t *testing.T) {
	monitor := &Monitor{Name: "DP-2", uuid: "uuid-2", Width: 1920, Height: 1080}
	monitors := Monitors{monitor}
	want := "uuid-2:1920x1080"

	tests := []struct {
		name    string
		configs SysMonitorConfigs
		want    string
	}{
		{
			name:    "empty name falls back to uuid",
			configs: SysMonitorConfigs{{UUID: "uuid-2", Name: "", Primary: true}},
			want:    want,
		},
		{
			name:    "stale name falls back to uuid",
			configs: SysMonitorConfigs{{UUID: "uuid-2", Name: "DP-9", Primary: true}},
			want:    want,
		},
		{
			name:    "stale name and uuid are skipped",
			configs: SysMonitorConfigs{{UUID: "stale-uuid", Name: "", Primary: true}},
			want:    "",
		},
		{
			name:    "non primary entry is ignored",
			configs: SysMonitorConfigs{{UUID: "uuid-2", Name: "DP-2"}},
			want:    "",
		},
		{
			name: "unresolvable primary is skipped",
			configs: SysMonitorConfigs{
				{UUID: "stale-uuid", Name: "DP-9", Primary: true},
				{UUID: "uuid-2", Name: "DP-2", Primary: true},
			},
			want: want,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := primaryFillModeKey(monitors, tt.configs); got != tt.want {
				t.Fatalf("primaryFillModeKey() = %q, want %q", got, tt.want)
			}
		})
	}
}

// saveExtendPrimary 模拟"扩展模式主屏"：把扩展模式配置里的主屏写成 primaryUuid。
func saveExtendPrimary(m *Manager, id monitorsId, primaryUuid string) {
	m.sysConfig.Config.Screens[id.v1] = &SysScreenConfig{
		Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{Name: "eDP-1", UUID: "uuid-edp", Enabled: true, Primary: primaryUuid == "uuid-edp"},
			{Name: "HDMI-0", UUID: "uuid-hdmi", Enabled: true, Primary: primaryUuid == "uuid-hdmi"},
		}},
	}
}
