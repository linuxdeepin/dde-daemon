// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"bytes"
	"reflect"
	"testing"
)

func newMigrationTestMonitor(name string, edid []byte) *Monitor {
	return &Monitor{
		Name:          name,
		Connected:     true,
		realConnected: true,
		edid:          edid,
		uuid:          getOutputUuid(name, "", edid),
	}
}

func newDuplicateUuidTestConfig() (oldUuid string, monitors Monitors) {
	edid := bytes.Repeat([]byte{0x5c}, 128)
	monitors = Monitors{
		newMigrationTestMonitor("DP-0", edid),
		newMigrationTestMonitor("DP-2", edid),
	}
	return "@DP-1|" + edidFingerprint(edid) + "|v1", monitors
}

func TestMigrateDuplicateUuidScreens(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	edid := monitors[0].edid

	cfg := &SysConfig{
		DisplayMode: DisplayModeExtend,
		Screens: map[string]*SysScreenConfig{
			oldKey: {
				Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
					{UUID: oldUuid, Name: "DP-0", Enabled: true, X: 0, Y: 0, Width: 3840, Height: 2160, RefreshRate: 60, Primary: true},
					{UUID: oldUuid, Name: "DP-2", Enabled: true, X: 3840, Y: 0, Width: 3840, Height: 2160, RefreshRate: 59.94},
				}},
			},
		},
		FillModes: map[string]string{
			oldUuid + fillModeKeyDelimiter + "3840x2160": "16:9",
		},
	}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); !changed {
		t.Fatal("duplicate uuid screens were not migrated")
	}

	wantKey := monitors.getMonitorsId().v1
	screen := cfg.Screens[wantKey]
	if screen == nil {
		t.Fatalf("config key = %v, want %q", keysOfSysScreens(cfg.Screens), wantKey)
	}
	if _, ok := cfg.Screens[oldKey]; ok {
		t.Fatal("old duplicate uuid key was not removed")
	}
	monitorsCfgs := screen.Extend.Monitors
	if len(monitorsCfgs) != 2 {
		t.Fatalf("got %d monitor configs, want 2", len(monitorsCfgs))
	}
	wantUUIDs := map[string]string{
		"DP-0": getOutputUuid("DP-0", "", edid),
		"DP-2": getOutputUuid("DP-2", "", edid),
	}
	for _, mc := range monitorsCfgs {
		if got := wantUUIDs[mc.Name]; mc.UUID != got {
			t.Fatalf("monitor %s UUID = %q, want %q", mc.Name, mc.UUID, got)
		}
	}
	if monitorsCfgs[0].X != 0 || monitorsCfgs[1].X != 3840 {
		t.Fatalf("layout was not preserved: %+v", monitorsCfgs)
	}
	for _, mon := range monitors {
		key := mon.uuid + fillModeKeyDelimiter + "3840x2160"
		if cfg.FillModes[key] != "16:9" {
			t.Fatalf("fill mode %q = %q, want 16:9", key, cfg.FillModes[key])
		}
	}
	// 旧 key 保留给同 EDID 但当前未接入的显示器，避免以后拿不到填充模式。
	if cfg.FillModes[oldUuid+fillModeKeyDelimiter+"3840x2160"] != "16:9" {
		t.Fatalf("legacy fill mode was removed: %v", cfg.FillModes)
	}
	if len(cfg.FillModes) != 3 {
		t.Fatalf("fill modes = %v, want legacy + 2 new entries", cfg.FillModes)
	}
}

func keysOfSysScreens(screens map[string]*SysScreenConfig) []string {
	keys := make([]string, 0, len(screens))
	for key := range screens {
		keys = append(keys, key)
	}
	return keys
}

func TestMigrateDuplicateUuidScreensSkipsAmbiguousGeometry(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "DP-9"},
			{UUID: oldUuid, Name: "DP-8"},
		}}},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("screen with ambiguous name and geometry should not be migrated")
	}
	if cfg.Screens[oldKey] == nil {
		t.Fatal("original config was removed after a rejected migration")
	}
}

// Name 被旧逻辑写空/写错时，仍可用唯一的位置和分辨率恢复布局。
func TestMigrateDuplicateUuidScreensByGeometry(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	monitors[0].X, monitors[0].Y = 0, 0
	monitors[1].X, monitors[1].Y = 3840, 0
	monitors[0].Width, monitors[0].Height = 3840, 2160
	monitors[1].Width, monitors[1].Height = 3840, 2160
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "", Width: 3840, Height: 2160, X: 0, Y: 0, Primary: true},
			{UUID: oldUuid, Name: "DP-9", Width: 3840, Height: 2160, X: 3840, Y: 0},
		}}},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); !changed {
		t.Fatal("screen with recoverable geometry was not migrated")
	}
	screen := cfg.Screens[monitors.getMonitorsId().v1]
	if screen == nil {
		t.Fatal("migrated screen config not found")
	}
	for _, mc := range screen.Extend.Monitors {
		want := monitors[0].uuid
		if mc.X == 3840 {
			want = monitors[1].uuid
		}
		if mc.UUID != want {
			t.Fatalf("monitor at X=%d got UUID %q, want %q", mc.X, mc.UUID, want)
		}
		if mc.Name == "" || mc.Name == "DP-9" {
			t.Fatalf("monitor at X=%d kept stale name %q", mc.X, mc.Name)
		}
	}
}

func TestMigrateDuplicateUuidScreensSkipsCountMismatch(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	// 旧 key 是四屏配置，当前只接了两台：数量不一致，不能猜。
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid + monitorsIdDelimiter + oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "DP-0"},
			{UUID: oldUuid, Name: "DP-2"},
		}}},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("screen with 4 old uuids and 2 current monitors should not be migrated")
	}
}

func TestMigrateDuplicateUuidScreensSkipsUniqueUuids(t *testing.T) {
	_, monitors := newDuplicateUuidTestConfig()
	edidB := bytes.Repeat([]byte{0x6d}, 128)
	other := newMigrationTestMonitor("DP-4", edidB)
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		monitors[0].uuid: {Single: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: monitors[0].uuid, Name: "DP-0"},
		}}},
		other.uuid + monitorsIdDelimiter + monitors[0].uuid: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: other.uuid, Name: "DP-4"},
			{UUID: monitors[0].uuid, Name: "DP-0"},
		}}},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("unique uuid configs must not be migrated")
	}
}

func TestMigrateDuplicateUuidScreensOnlyOne(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	primary := &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{UUID: oldUuid, Name: "DP-2", Primary: true},
	}}
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			OnlyOneMap:  map[string]*SysMonitorModeConfig{oldUuid: primary},
			OnlyOneUuid: oldUuid,
		},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); !changed {
		t.Fatal("OnlyOne config was not migrated")
	}
	screen := cfg.Screens[monitors.getMonitorsId().v1]
	if screen == nil {
		t.Fatal("migrated screen config not found")
	}
	dp2UUID := getOutputUuid("DP-2", "", monitors[0].edid)
	if screen.OnlyOneMap[dp2UUID] == nil {
		t.Fatalf("OnlyOneMap keys = %v, want %q", keysOfModeConfigs(screen.OnlyOneMap), dp2UUID)
	}
	if got := screen.OnlyOneMap[dp2UUID].Monitors[0].UUID; got != dp2UUID {
		t.Fatalf("OnlyOneMap embedded monitor UUID = %q, want %q", got, dp2UUID)
	}
	if screen.OnlyOneUuid != dp2UUID {
		t.Fatalf("OnlyOneUuid = %q, want %q", screen.OnlyOneUuid, dp2UUID)
	}
}

func keysOfModeConfigs(m map[string]*SysMonitorModeConfig) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	return keys
}

func TestMigrateDuplicateUuidUserConfig(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	userCfg := &UserConfig{Screens: map[string]UserScreenConfig{
		oldKey: {
			KeyModeExtend:                  {ColorTemperatureMode: 1},
			KeyModeOnlyOnePrefix + oldUuid: {ColorTemperatureMode: 2},
		},
	}}

	if changed := userCfg.migrateDuplicateUuidScreens(monitors, nil); !changed {
		t.Fatal("user config was not migrated")
	}
	newKey := monitors.getMonitorsId().v1
	screenCfg := userCfg.Screens[newKey]
	if screenCfg == nil {
		t.Fatalf("user config key = %v, want %q", keysOfUserScreens(userCfg.Screens), newKey)
	}
	if _, ok := userCfg.Screens[oldKey]; ok {
		t.Fatal("old user config key was not removed")
	}
	if screenCfg[KeyModeExtend] == nil || screenCfg[KeyModeExtend].ColorTemperatureMode != 1 {
		t.Fatalf("Extend color temp config lost: %+v", screenCfg[KeyModeExtend])
	}
	// 重复 UUID 无法区分 OnlyOne 的用户设置，复制到该 EDID 组的每台显示器。
	// 每台必须拿到独立副本，后续修改一台的色温不能连带改到另一台。
	var onlyOneCfg *UserMonitorModeConfig
	for _, mon := range monitors {
		got := screenCfg[KeyModeOnlyOnePrefix+mon.uuid]
		if got == nil || got.ColorTemperatureMode != 2 {
			t.Fatalf("OnlyOne config for %s lost: %+v", mon.Name, got)
		}
		if onlyOneCfg == nil {
			onlyOneCfg = got
		} else if got == onlyOneCfg {
			t.Fatal("OnlyOne user config is shared between monitors")
		}
	}
}

func keysOfUserScreens(screens map[string]UserScreenConfig) []string {
	keys := make([]string, 0, len(screens))
	for key := range screens {
		keys = append(keys, key)
	}
	return keys
}

// 多个历史 key 映射到同一个新 key 时，应选择与当前实际布局最接近的那条，
// 而不是依赖 map 遍历顺序。
func TestMigrateDuplicateUuidScreensPicksCurrentLayout(t *testing.T) {
	_, monitors := newDuplicateUuidTestConfig()
	monitors[0].X, monitors[0].Y = 3840, 0
	monitors[1].X, monitors[1].Y = 0, 0
	fp := edidFingerprint(monitors[0].edid)
	currentUuid := "@DP-3|" + fp + "|v1"
	historyUuid := "@DP-1|" + fp + "|v1"

	makeScreen := func(uuid string, dp0X, dp2X int16) *SysScreenConfig {
		return &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: uuid, Name: "DP-0", Enabled: true, X: dp0X, Y: 0},
			{UUID: uuid, Name: "DP-2", Enabled: true, X: dp2X, Y: 0},
		}}}
	}
	currentKey := currentUuid + monitorsIdDelimiter + currentUuid
	historyKey := historyUuid + monitorsIdDelimiter + historyUuid
	cfg := &SysConfig{
		DisplayMode: DisplayModeExtend,
		Screens: map[string]*SysScreenConfig{
			historyKey: makeScreen(historyUuid, 0, 3840),
			currentKey: makeScreen(currentUuid, 3840, 0),
		},
	}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); !changed {
		t.Fatal("screens were not migrated")
	}
	newKey := monitors.getMonitorsId().v1
	screen := cfg.Screens[newKey]
	if screen == nil {
		t.Fatalf("config key = %v, want %q", keysOfSysScreens(cfg.Screens), newKey)
	}
	// 只有被采用（写入新 key）的 currentKey 才删除；历史 key 未被采用，
	// 必须保留以便后续重试/回滚。
	if _, ok := cfg.Screens[currentKey]; ok {
		t.Fatal("adopted key with duplicate uuids was not removed")
	}
	if _, ok := cfg.Screens[historyKey]; !ok {
		t.Fatal("historical key was removed even though it was not adopted")
	}
	byName := map[string]int16{}
	for _, mc := range screen.Extend.Monitors {
		byName[mc.Name] = mc.X
	}
	if byName["DP-0"] != 3840 || byName["DP-2"] != 0 {
		t.Fatalf("migration did not pick the current layout: %+v", byName)
	}
}

// 当前 key 已存在时，迁移不能覆盖用户正在使用的布局；此时旧 key 也未被采用，
// 必须保留，供迁移重试和回滚，不能删除。
func TestMigrateDuplicateUuidScreensKeepsExistingKey(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	newKey := monitors.getMonitorsId().v1
	existing := &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{UUID: monitors[0].uuid, Name: "DP-0", X: 100},
		{UUID: monitors[1].uuid, Name: "DP-2", X: 200},
	}}}
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "DP-0", X: 0},
			{UUID: oldUuid, Name: "DP-2", X: 3840},
		}}},
		newKey: existing,
	}}

	// 没有写入任何新 key，迁移不算发生变更。
	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("migration reported a change although nothing was adopted")
	}
	if got := cfg.Screens[newKey].Extend.Monitors[0].X; got != 100 {
		t.Fatalf("existing layout was overwritten: X = %d, want 100", got)
	}
	if _, ok := cfg.Screens[oldKey]; !ok {
		t.Fatal("old duplicate key was removed even though its config was not adopted")
	}
}

// 物理插着但被禁用的显示器（Connected=false，realConnected=true）必须计入
// 迁移，过滤条件要与调用方 getConnectedMonitors 使用的 realConnected 一致。
func TestMigrateDuplicateUuidScreensCountsPhysicallyConnected(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	monitors[1].Connected = false // 物理连接，但没有 CRTC（被禁用）
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{DisplayMode: DisplayModeExtend, Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "DP-0", Enabled: true, X: 0},
			{UUID: oldUuid, Name: "DP-2", Enabled: false, X: 3840},
		}}},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); !changed {
		t.Fatal("migration should count physically connected but disabled monitors")
	}
	newKey := monitors.getMonitorsId().v1
	screen := cfg.Screens[newKey]
	if screen == nil {
		t.Fatalf("config key = %v, want %q", keysOfSysScreens(cfg.Screens), newKey)
	}
	if len(screen.Extend.Monitors) != 2 {
		t.Fatalf("got %d monitor configs, want 2", len(screen.Extend.Monitors))
	}
	if _, ok := cfg.Screens[oldKey]; ok {
		t.Fatal("adopted old key was not removed")
	}
}

// 时序回归：第一次迁移因数量不匹配失败，随后 applyModeExtend 把默认布局写进
// 新 key；第二次迁移虽然成功，但不能覆盖新 key，并且旧 key 必须保留。
func TestMigrateDuplicateUuidScreensKeepsOldKeyAfterFailedThenDefault(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{DisplayMode: DisplayModeExtend, Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "DP-0", X: 0},
			{UUID: oldUuid, Name: "DP-2", X: 3840},
		}}},
	}}

	// 第一次只有一台显示器在线，数量不匹配，迁移被放弃。
	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors[:1]); changed {
		t.Fatal("migration with a single monitor should be rejected")
	}
	if cfg.Screens[oldKey] == nil {
		t.Fatal("old key was removed after a rejected migration")
	}

	// 模拟 applyModeExtend 把默认布局写到新 key。
	newKey := monitors.getMonitorsId().v1
	cfg.Screens[newKey] = &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{UUID: monitors[0].uuid, Name: "DP-0", X: 100},
		{UUID: monitors[1].uuid, Name: "DP-2", X: 200},
	}}}

	// 第二次两台都就绪，迁移可以成功，但新 key 已存在，不能采用。
	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("migration reported a change although the new key already existed")
	}
	if cfg.Screens[oldKey] == nil {
		t.Fatal("old key was removed although the migration result was not adopted")
	}
	if got := cfg.Screens[newKey].Extend.Monitors[0].X; got != 100 {
		t.Fatalf("default layout was overwritten: X = %d, want 100", got)
	}
}

// UserConfig 版本：新 key 已存在时同样不能删旧 key。
func TestMigrateDuplicateUuidUserConfigKeepsExistingKey(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	newKey := monitors.getMonitorsId().v1
	userCfg := &UserConfig{Screens: map[string]UserScreenConfig{
		oldKey: {
			KeyModeExtend: {ColorTemperatureMode: 1},
		},
		newKey: {
			KeyModeExtend: {ColorTemperatureMode: 5},
		},
	}}

	if changed := userCfg.migrateDuplicateUuidScreens(monitors, nil); changed {
		t.Fatal("migration reported a change although the new key already existed")
	}
	if userCfg.Screens[oldKey] == nil {
		t.Fatal("old user config key was removed although it was not adopted")
	}
	if got := userCfg.Screens[newKey][KeyModeExtend].ColorTemperatureMode; got != 5 {
		t.Fatalf("existing user config was overwritten: ColorTemperatureMode = %d, want 5", got)
	}
}

// 打分只看当前显示模式：历史 key 即使多带一个 Mirror 快照，也不能因此
// 压过与当前 Extend 布局一致的那条。
func TestScoreDuplicateUuidCandidateUsesCurrentMode(t *testing.T) {
	_, monitors := newDuplicateUuidTestConfig()
	monitors[0].X, monitors[0].Y = 0, 0
	monitors[1].X, monitors[1].Y = 3840, 0
	byName := map[string]*Monitor{"DP-0": monitors[0], "DP-2": monitors[1]}

	current := &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{Name: "DP-0", X: 0, Y: 0},
		{Name: "DP-2", X: 3840, Y: 0},
	}}}
	historical := &SysScreenConfig{
		Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{Name: "DP-0", X: 0, Y: 2160},
			{Name: "DP-2", X: 0, Y: 0},
		}},
		Mirror: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{Name: "DP-0", X: 0, Y: 0},
			{Name: "DP-2", X: 3840, Y: 0},
		}},
	}
	if got, want := scoreDuplicateUuidCandidate(current, byName, DisplayModeExtend),
		scoreDuplicateUuidCandidate(historical, byName, DisplayModeExtend); got <= want {
		t.Fatalf("current Extend score %d should beat historical %d", got, want)
	}
}

// OnlyOne 的 Name 为空时也应能通过唯一几何位置恢复，并写回 Name。
func TestMigrateDuplicateUuidScreensOnlyOneByGeometry(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	monitors[0].X, monitors[0].Y = 0, 0
	monitors[1].X, monitors[1].Y = 3840, 0
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			OnlyOneMap: map[string]*SysMonitorModeConfig{oldUuid: {Monitors: SysMonitorConfigs{
				{UUID: oldUuid, Name: "", X: 3840, Y: 0},
			}}},
			OnlyOneUuid: oldUuid,
		},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); !changed {
		t.Fatal("OnlyOne config was not migrated")
	}
	screen := cfg.Screens[monitors.getMonitorsId().v1]
	if screen == nil {
		t.Fatal("migrated screen not found")
	}
	dp2Uuid := monitors[1].uuid
	entry := screen.OnlyOneMap[dp2Uuid]
	if entry == nil {
		t.Fatalf("OnlyOneMap keys = %v, want %q", keysOfModeConfigs(screen.OnlyOneMap), dp2Uuid)
	}
	if entry.Monitors[0].Name != "DP-2" {
		t.Fatalf("OnlyOne entry name = %q, want DP-2", entry.Monitors[0].Name)
	}
	if screen.OnlyOneUuid != dp2Uuid {
		t.Fatalf("OnlyOneUuid = %q, want %q", screen.OnlyOneUuid, dp2Uuid)
	}
}

// B2：OnlyOneUuid 指向的 OnlyOneMap 条目不存在时，不能迁移整条 screen key，
// 否则 OnlyOne 选择会静默丢失并回退到默认主屏。
func TestMigrateDuplicateUuidScreensRejectsMissingOnlyOneEntry(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			OnlyOneMap: map[string]*SysMonitorModeConfig{
				oldUuid: {Monitors: SysMonitorConfigs{
					{UUID: oldUuid, Name: "DP-2", Primary: true},
				}},
			},
			OnlyOneUuid: "@DP-9|" + edidFingerprint(monitors[0].edid) + "|v1",
		},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("screen with an OnlyOneUuid missing from OnlyOneMap should not be migrated")
	}
	if cfg.Screens[oldKey] == nil {
		t.Fatal("original config was removed after a rejected migration")
	}
}

// B2：OnlyOneUuid 对应的条目无法映射到当前显示器时同样不能迁移。
func TestMigrateDuplicateUuidScreensRejectsUnmappableOnlyOneEntry(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			OnlyOneMap: map[string]*SysMonitorModeConfig{
				oldUuid: {Monitors: SysMonitorConfigs{
					{UUID: oldUuid, Name: "DP-9", X: 1234, Y: 5678},
				}},
			},
			OnlyOneUuid: oldUuid,
		},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("screen with an unmappable OnlyOneUuid should not be migrated")
	}
	if cfg.Screens[oldKey] == nil {
		t.Fatal("original config was removed after a rejected migration")
	}
}

// 未被 OnlyOneUuid 选中的旧 OnlyOneMap 条目无法映射时，迁移结果仍会带着
// 旧内层 UUID/旧 map key；这种配置不能写入新 screen key。
func TestMigrateDuplicateUuidScreensRejectsStaleNonSelectedOnlyOneEntry(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	const missingUuid = "@DP-9|missing|v1"
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
				{UUID: oldUuid, Name: "DP-0", Enabled: true, X: 0, Y: 0, Width: 3840, Height: 2160},
				{UUID: oldUuid, Name: "DP-2", Enabled: true, X: 3840, Y: 0, Width: 3840, Height: 2160},
			}},
			OnlyOneMap: map[string]*SysMonitorModeConfig{
				oldUuid: {Monitors: SysMonitorConfigs{
					{UUID: oldUuid, Name: "DP-2", Primary: true},
				}},
				missingUuid: {Monitors: SysMonitorConfigs{
					{UUID: missingUuid, Name: "DP-9"},
				}},
			},
			OnlyOneUuid: oldUuid,
		},
	}}

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("screen with a stale non-selected OnlyOne entry should not be migrated")
	}
	if _, ok := cfg.Screens[oldKey]; !ok {
		t.Fatal("original config was removed after a rejected migration")
	}
	if _, ok := cfg.Screens[monitors.getMonitorsId().v1]; ok {
		t.Fatal("new screen key was written with stale inner uuids")
	}
}

// B2：打分必须使用 OnlyOneUuid 选中的条目，而不是 map 的随机第一条；
// OnlyOneUuid 失效时才按排序后的第一个有效条目兜底。
func TestScoreDuplicateUuidCandidateOnlyOneUsesSelectedEntry(t *testing.T) {
	_, monitors := newDuplicateUuidTestConfig()
	monitors[0].X = 100
	byName := map[string]*Monitor{"DP-0": monitors[0], "DP-2": monitors[1]}

	screenCfg := &SysScreenConfig{OnlyOneMap: map[string]*SysMonitorModeConfig{
		"uuid-a": {Monitors: SysMonitorConfigs{{UUID: "uuid-a", Name: "DP-0", X: 999}}},
		"uuid-z": {Monitors: SysMonitorConfigs{{UUID: "uuid-z", Name: "DP-0", X: 100}}},
	}, OnlyOneUuid: "uuid-z"}

	selected := scoreDuplicateUuidCandidate(screenCfg, byName, DisplayModeOnlyOne)
	if want := scoreDuplicateUuidCandidate(&SysScreenConfig{OnlyOneMap: map[string]*SysMonitorModeConfig{
		"uuid-z": screenCfg.OnlyOneMap["uuid-z"],
	}}, byName, DisplayModeOnlyOne); selected != want {
		t.Fatalf("OnlyOne score = %d, want selected entry score %d", selected, want)
	}
	if got := scoreDuplicateUuidCandidate(&SysScreenConfig{OnlyOneMap: screenCfg.OnlyOneMap}, byName, DisplayModeOnlyOne); got != scoreDuplicateUuidCandidate(&SysScreenConfig{OnlyOneMap: map[string]*SysMonitorModeConfig{
		"uuid-a": screenCfg.OnlyOneMap["uuid-a"],
	}}, byName, DisplayModeOnlyOne) {
		t.Fatal("missing OnlyOneUuid should fall back to the sorted first entry")
	}
	if selected <= scoreDuplicateUuidCandidate(&SysScreenConfig{OnlyOneMap: map[string]*SysMonitorModeConfig{
		"uuid-a": screenCfg.OnlyOneMap["uuid-a"],
	}}, byName, DisplayModeOnlyOne) {
		t.Fatal("selected OnlyOne entry was not scored as the expected one")
	}
}

// B2：UserConfig 中 OnlyOne-<uuid> 的 uuid 无法映射时必须保留原条目。
func TestMigrateDuplicateUuidUserConfigKeepsUnmappableOnlyOne(t *testing.T) {
	oldUuid, monitors := newDuplicateUuidTestConfig()
	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	const missingUuid = "@DP-9|missing|v1"
	userCfg := &UserConfig{Screens: map[string]UserScreenConfig{
		oldKey: {
			KeyModeExtend:                      {ColorTemperatureMode: 1},
			KeyModeOnlyOnePrefix + missingUuid: {ColorTemperatureMode: 2},
		},
	}}

	if changed := userCfg.migrateDuplicateUuidScreens(monitors, nil); !changed {
		t.Fatal("user config was not migrated")
	}
	newKey := monitors.getMonitorsId().v1
	screenCfg := userCfg.Screens[newKey]
	if screenCfg == nil {
		t.Fatalf("user config key = %v, want %q", keysOfUserScreens(userCfg.Screens), newKey)
	}
	if got := screenCfg[KeyModeOnlyOnePrefix+missingUuid]; got == nil || got.ColorTemperatureMode != 2 {
		t.Fatalf("unmappable OnlyOne user config was dropped: %+v", screenCfg)
	}
}

// B3：多个历史 key 竞争同一新 key 时，UserConfig 应跟随 SysConfig 选中的
// 旧 key，而不是按字典序取第一条。
func TestMigrateDuplicateUuidUserConfigFollowsSysConfigWinner(t *testing.T) {
	_, monitors := newDuplicateUuidTestConfig()
	monitors[0].X, monitors[0].Y = 0, 0
	monitors[1].X, monitors[1].Y = 3840, 0
	fp := edidFingerprint(monitors[0].edid)
	firstUuid := "@DP-0|" + fp + "|v1"  // 字典序在前
	secondUuid := "@DP-3|" + fp + "|v1" // 字典序在后
	firstKey := firstUuid + monitorsIdDelimiter + firstUuid
	secondKey := secondUuid + monitorsIdDelimiter + secondUuid
	newKey := monitors.getMonitorsId().v1

	makeScreen := func(uuid string, dp0X, dp2X int16) *SysScreenConfig {
		return &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: uuid, Name: "DP-0", Enabled: true, X: dp0X, Y: 0},
			{UUID: uuid, Name: "DP-2", Enabled: true, X: dp2X, Y: 0},
		}}}
	}
	sysCfg := &SysConfig{
		DisplayMode: DisplayModeExtend,
		Screens: map[string]*SysScreenConfig{
			firstKey:  makeScreen(firstUuid, 999, 999),
			secondKey: makeScreen(secondUuid, 0, 3840),
		},
	}
	changed, preferred := sysCfg.migrateDuplicateUuidScreens(monitors)
	if !changed {
		t.Fatal("sys config was not migrated")
	}
	if preferred[secondKey] != newKey {
		t.Fatalf("sys preferred mapping = %v, want %q -> %q", preferred, secondKey, newKey)
	}
	if _, ok := preferred[firstKey]; ok {
		t.Fatalf("sys config should not prefer the lexicographically first key: %v", preferred)
	}

	userCfg := &UserConfig{Screens: map[string]UserScreenConfig{
		firstKey:  {KeyModeExtend: {ColorTemperatureMode: 1}},
		secondKey: {KeyModeExtend: {ColorTemperatureMode: 2}},
	}}
	if changed := userCfg.migrateDuplicateUuidScreens(monitors, preferred); !changed {
		t.Fatal("user config was not migrated")
	}
	if got := userCfg.Screens[newKey][KeyModeExtend].ColorTemperatureMode; got != 2 {
		t.Fatalf("user config followed the wrong historical key: ColorTemperatureMode = %d, want 2", got)
	}
	if _, ok := userCfg.Screens[firstKey]; !ok {
		t.Fatal("non-preferred historical key should be kept for retry")
	}
}

// B5：旧重复 UUID key 需要两台同指纹显示器，但当前只接一台且该显示器仍保留
// 这个 UUID 时，migrateDuplicateUuidScreens + updateUuid 都不能删除旧 key、
// 生成含重复 UUID 的新 key 或改写配置内容。
func TestUpdateUuidKeepsLegacyDuplicateKeyWithSingleMonitor(t *testing.T) {
	edid := bytes.Repeat([]byte{0x5c}, 128)
	oldUuid := "@DP-1|" + edidFingerprint(edid) + "|v1"
	monitor := newMigrationTestMonitor("DP-1", edid)
	monitor.uuid = oldUuid
	monitor.uuidV0 = "v0-" + oldUuid
	monitors := Monitors{monitor}

	oldKey := oldUuid + monitorsIdDelimiter + oldUuid
	cfg := &SysConfig{DisplayMode: DisplayModeExtend, Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: oldUuid, Name: "DP-1", Enabled: true, X: 0, Y: 0, Width: 1920, Height: 1080, Primary: true},
			{UUID: oldUuid, Name: "DP-2", Enabled: true, X: 1920, Y: 0, Width: 1920, Height: 1080},
		}}},
	}}
	before := cfg.Screens[oldKey].clone()

	if changed, _ := cfg.migrateDuplicateUuidScreens(monitors); changed {
		t.Fatal("migration should be rejected when only one of the two monitors is connected")
	}
	if changed := cfg.updateUuid(monitors); changed {
		t.Fatal("updateUuid should not rewrite a legacy duplicate key that still matches the single monitor")
	}
	if cfg.Screens[oldKey] == nil {
		t.Fatal("old duplicate uuid key was removed")
	}
	if len(cfg.Screens) != 1 {
		t.Fatalf("a new screen key was generated: %v", keysOfSysScreens(cfg.Screens))
	}
	for key := range cfg.Screens {
		if key != oldKey {
			t.Fatalf("unexpected screen key %q, want only %q", key, oldKey)
		}
	}
	if !reflect.DeepEqual(before, cfg.Screens[oldKey]) {
		t.Fatalf("config content was rewritten:\nbefore: %+v\nafter:  %+v", before, cfg.Screens[oldKey])
	}
}
