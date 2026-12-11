// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// 回归：配置里找不到这台显示器时（坏配置、key 与内层 UUID 不同步、EDID 暂时
// 读不到导致 UUID 漂移），绝不能把物理已连接的显示器 disable，
// 否则会把全部输出关掉，表现为黑屏且远程抓屏也是黑的。
func TestConfigureMonitorsKeepsConnectedMonitorWithoutConfig(t *testing.T) {
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", Enabled: false, realConnected: true, X: 100, Y: 300},
		2: {ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1", Enabled: false, realConnected: true, X: 5000, Y: 400},
	}
	// 典型的坏配置：内层还是旧的重复 UUID，与当前显示器的 UUID 都对不上。
	configs := SysMonitorConfigs{
		{UUID: "@DP-3|fp|v1", Name: "DP-0", Enabled: true, X: 0, Y: 0},
		{UUID: "@DP-3|fp|v1", Name: "DP-2", Enabled: true, X: 3840, Y: 0},
	}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeExtend, monitorMap, configs)

	if len(enabled) != 2 {
		t.Fatalf("enabled monitors = %d, want 2", len(enabled))
	}
	if !monitorMap[1].Enabled || !monitorMap[2].Enabled {
		t.Fatalf("connected monitors were disabled without config: %+v / %+v",
			monitorMap[1], monitorMap[2])
	}
	// 坐标必须保持原样，不能被坏配置覆盖。初始值刻意不同于配置里的 0 / 3840。
	if monitorMap[1].X != 100 || monitorMap[1].Y != 300 ||
		monitorMap[2].X != 5000 || monitorMap[2].Y != 400 {
		t.Fatalf("coordinates were rewritten by an unmatched config: %+v / %+v",
			monitorMap[1], monitorMap[2])
	}
}

// 物理未连接的输出必须保持关闭：否则 apply 会去给它们找 CRTC 而失败。
func TestConfigureMonitorsDisablesDisconnectedMonitorWithoutConfig(t *testing.T) {
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", Enabled: true, realConnected: true},
		2: {ID: 2, Name: "DP-1", uuid: "DP-1|fp|v1", Enabled: true, realConnected: false},
	}
	configs := SysMonitorConfigs{}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeExtend, monitorMap, configs)

	if !monitorMap[1].Enabled {
		t.Fatal("connected monitor was disabled")
	}
	if monitorMap[2].Enabled {
		t.Fatal("disconnected monitor was kept enabled")
	}
	if len(enabled) != 1 {
		t.Fatalf("enabled monitors = %d, want 1", len(enabled))
	}
}

// OnlyOne 模式下未被选中的显示器仍然要关闭，这是用户明确意图，不能被上面的
// 保护逻辑破坏。
func TestConfigureMonitorsOnlyOneDisablesUnselected(t *testing.T) {
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", Enabled: true, realConnected: true},
		2: {ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1", Enabled: true, realConnected: true},
	}
	configs := SysMonitorConfigs{
		{UUID: "DP-0|fp|v1", Name: "DP-0", Enabled: true, Primary: true,
			X: 0, Y: 0, Width: 3840, Height: 2160, RefreshRate: 60},
	}

	m := &Manager{}
	primary, enabled := m.configureMonitorsFromConfigs(DisplayModeOnlyOne, monitorMap, configs)

	if primary != 1 {
		t.Fatalf("primary monitor id = %d, want 1", primary)
	}
	if len(enabled) != 1 {
		t.Fatalf("enabled monitors = %d, want 1", len(enabled))
	}
	if !monitorMap[1].Enabled {
		t.Fatal("selected monitor was disabled")
	}
	if monitorMap[2].Enabled {
		t.Fatal("unselected monitor was kept enabled in only-one mode")
	}
}

// 回归：key 与内层 UUID 必须一致。内层 UUID 形如 xxx|v1 时 updateUuid 会判定
// 为“已是当前版本”而跳过，只改 key 会留下“新 key + 旧内层”的坏配置。
func TestUpdateUuidSkipsKeyRewriteWhenInnerUuidsUnresolvable(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	// key 故意用未排序顺序，保证 newMonitorsId != key，从而走到改写分支。
	oldKey := "DP-2|fp|v1,DP-0|fp|v1"
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: "@DP-3|fp|v1", Name: "DP-0", Enabled: true},
			{UUID: "@DP-3|fp|v1", Name: "DP-2", Enabled: true},
		}}},
	}}

	if cfg.updateUuid(monitors) {
		t.Fatal("updateUuid rewrote the key while inner monitor uuids are unresolvable")
	}
	if _, ok := cfg.Screens[oldKey]; !ok {
		t.Fatalf("legacy key %q was dropped", oldKey)
	}
	if len(cfg.Screens) != 1 {
		t.Fatalf("screens = %d entries, want the untouched legacy key", len(cfg.Screens))
	}
}

// 内层 UUID 都能解析时，key 改写必须照常进行，不能被上面的保护逻辑误伤。
func TestUpdateUuidRewritesKeyWhenInnerUuidsResolvable(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	oldKey := "DP-2|fp|v1,DP-0|fp|v1"
	newKey := "DP-0|fp|v1,DP-2|fp|v1"
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: "DP-0|fp|v1", Name: "DP-0", Enabled: true},
			{UUID: "DP-2|fp|v1", Name: "DP-2", Enabled: true},
		}}},
	}}

	if !cfg.updateUuid(monitors) {
		t.Fatal("updateUuid did not rewrite a consistent key")
	}
	if _, ok := cfg.Screens[newKey]; !ok {
		t.Fatalf("expected rewritten key %q, got %v", newKey, cfg.Screens)
	}
	if _, ok := cfg.Screens[oldKey]; ok {
		t.Fatalf("legacy key %q should have been removed", oldKey)
	}
}

// 回归：旧重复 UUID 迁移必须校验条目覆盖度。条目少于当前显示器数时，迁移出的
// 新 key 会漏掉显示器，apply 时漏掉的那台会被 disable（黑屏）。
func TestMigrateDuplicateUuidRejectsIncompleteConfig(t *testing.T) {
	edid := bytes.Repeat([]byte{0x5a}, 128)
	m1 := &Monitor{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", edid: edid, realConnected: true}
	m2 := &Monitor{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1", edid: edid, realConnected: true}
	legacy := "@DP-3|" + edidFingerprint(edid) + "|v1"

	migration := &duplicateUuidMigration{
		groups:   map[string]Monitors{legacy: {m1, m2}},
		monitors: Monitors{m1, m2},
	}
	// 只有一条配置，覆盖不了两台显示器。
	cfg := &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{UUID: legacy, Name: "DP-0", Enabled: true},
	}}}

	if _, ok := cfg.migrateDuplicateUuid(migration); ok {
		t.Fatal("migration accepted a config that does not cover every monitor")
	}
}

// 覆盖完整时迁移必须成功，不能被覆盖度校验误伤。
func TestMigrateDuplicateUuidAcceptsCompleteConfig(t *testing.T) {
	edid := bytes.Repeat([]byte{0x5a}, 128)
	m1 := &Monitor{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", edid: edid, realConnected: true, X: 0, Y: 0}
	m2 := &Monitor{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1", edid: edid, realConnected: true, X: 3840, Y: 0}
	legacy := "@DP-3|" + edidFingerprint(edid) + "|v1"

	migration := &duplicateUuidMigration{
		groups:   map[string]Monitors{legacy: {m1, m2}},
		monitors: Monitors{m1, m2},
	}
	cfg := &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{UUID: legacy, Name: "DP-0", Enabled: true, X: 0, Y: 0},
		{UUID: legacy, Name: "DP-2", Enabled: true, X: 3840, Y: 0},
	}}}

	migrated, ok := cfg.migrateDuplicateUuid(migration)
	if !ok || migrated == nil {
		t.Fatal("migration rejected a complete config")
	}
	counts := map[string]int{}
	for _, mc := range migrated.Extend.Monitors {
		counts[mc.UUID]++
	}
	if counts[m1.uuid] != 1 || counts[m2.uuid] != 1 {
		t.Fatalf("migrated uuids = %v, want each current uuid exactly once", counts)
	}
}

// 每轮刷新不探测明确断连的 connector：未连接的端口读 edid 必然为空，
// 却同样会触发一次内核 DDC 事务。status 文件不存在时保持旧行为（兼容测试用伪目录）。
// 通过注入 reader 断言断连 connector 根本不会被读取，而不只是被结果过滤。
func TestListSysDrmConnectorsSkipsDisconnected(t *testing.T) {
	dir := t.TempDir()
	edid := bytes.Repeat([]byte{0x5a}, 128)

	writeTestConnector(t, dir, "card1-DP-3", "connected", edid)
	writeTestConnector(t, dir, "card1-DP-4", "disconnected", edid)
	writeTestConnector(t, dir, "card1-DP-5", "", edid)

	oldReader := readSysDrmEdidFunc
	defer func() { readSysDrmEdidFunc = oldReader }()

	var mu sync.Mutex
	calls := make(map[string]int)
	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		mu.Lock()
		calls[name]++
		mu.Unlock()
		return readSysDrmEdid(dir, name)
	}

	names := make(map[string]bool)
	for _, connector := range listSysDrmConnectors(dir) {
		names[connector.name] = true
	}

	if !names["DP-3"] {
		t.Fatal("connected connector was not probed")
	}
	if names["DP-4"] {
		t.Fatal("disconnected connector was probed")
	}
	if !names["DP-5"] {
		t.Fatal("connector without status file should still be probed")
	}

	mu.Lock()
	defer mu.Unlock()
	if calls["card1-DP-4"] != 0 {
		t.Fatalf("disconnected connector EDID reader was called %d times, want 0", calls["card1-DP-4"])
	}
	if calls["card1-DP-3"] != 1 {
		t.Fatalf("connected connector EDID reader was called %d times, want 1", calls["card1-DP-3"])
	}
}

// status 为 unknown 的 connector 仍可能读到 EDID（DDC 链路尚未稳定），
// 不能按未连接跳过，否则 UUID 会退化、已保存布局丢失。
func TestListSysDrmConnectorsProbesUnknownStatus(t *testing.T) {
	dir := t.TempDir()
	edid := bytes.Repeat([]byte{0x5b}, 128)

	writeTestConnector(t, dir, "card1-DP-6", "unknown", edid)

	connectors := listSysDrmConnectors(dir)
	if len(connectors) != 1 || connectors[0].name != "DP-6" {
		t.Fatalf("unknown-status connector was not probed: %+v", connectors)
	}
	if !bytes.Equal(connectors[0].edid, edid) {
		t.Fatal("unknown-status connector returned wrong EDID")
	}
}

// 读取超时后必须能使用上一次成功读取的 EDID，避免同一拓扑的 UUID 漂移。
func TestReadSysDrmEdidTimeoutFallsBackToCache(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-7"
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	edid := bytes.Repeat([]byte{0x5c}, 128)
	if err := os.WriteFile(filepath.Join(path, "edid"), edid, 0644); err != nil {
		t.Fatal(err)
	}

	oldReader := readSysDrmEdidFunc
	oldTimeout := sysDrmEdidTimeout
	defer func() {
		readSysDrmEdidFunc = oldReader
		sysDrmEdidTimeout = oldTimeout
	}()
	sysDrmEdidTimeout = 30 * time.Millisecond

	// 第一次正常读取，填充缓存。
	if got, err := readSysDrmEdidTimeout(dir, name); err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("initial read = %x, %v; want cached EDID", got, err)
	}

	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		defer wg.Done()
		<-release
		return nil, errSysDrmEdidTimeout
	}

	start := time.Now()
	got, err := readSysDrmEdidTimeout(dir, name)
	if err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("timed-out read = %x, %v; want cached EDID", got, err)
	}
	elapsed := time.Since(start)
	if elapsed < sysDrmEdidTimeout/2 {
		t.Fatalf("cached fallback returned after %v, before timeout %v", elapsed, sysDrmEdidTimeout)
	}
	if elapsed > time.Second {
		t.Fatalf("cached fallback took %v, want around the timeout", elapsed)
	}

	close(release)
	wg.Wait()
}

// sysfs read 无法取消：超时后允许一次有界重试，但不能无限启动后台读。
func TestReadSysDrmEdidTimeoutBoundedRetry(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-8"

	oldReader := readSysDrmEdidFunc
	oldTimeout := sysDrmEdidTimeout
	oldRetry := sysDrmEdidRetryInterval
	defer func() {
		readSysDrmEdidFunc = oldReader
		sysDrmEdidTimeout = oldTimeout
		sysDrmEdidRetryInterval = oldRetry
	}()
	sysDrmEdidTimeout = 20 * time.Millisecond
	sysDrmEdidRetryInterval = 20 * time.Millisecond

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	done := make(chan struct{}, 4)
	var mu sync.Mutex
	calls := 0
	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		started <- struct{}{}
		<-release
		done <- struct{}{}
		return nil, errSysDrmEdidTimeout
	}

	if _, err := readSysDrmEdidTimeout(dir, name); err != errSysDrmEdidTimeout {
		t.Fatalf("first timed-out read error = %v, want %v", err, errSysDrmEdidTimeout)
	}
	<-started // 第一次后台读取已启动

	// 冷却后允许第二次（也是最后一次）尝试。
	time.Sleep(2 * sysDrmEdidRetryInterval)
	if _, err := readSysDrmEdidTimeout(dir, name); err != errSysDrmEdidTimeout {
		t.Fatalf("retry read error = %v, want %v", err, errSysDrmEdidTimeout)
	}
	<-started // 第二次后台读取已启动

	// 达到上限后必须直接返回，不能再启动第三次后台读取。
	if _, err := readSysDrmEdidTimeout(dir, name); err != errSysDrmEdidInFlight {
		t.Fatalf("third read error = %v, want %v", err, errSysDrmEdidInFlight)
	}
	select {
	case <-started:
		t.Fatal("third EDID read was started despite max attempts")
	default:
	}

	close(release)
	<-done
	<-done

	mu.Lock()
	defer mu.Unlock()
	if calls != sysDrmEdidMaxAttempts {
		t.Fatalf("EDID reader called %d times, want %d", calls, sysDrmEdidMaxAttempts)
	}
}

// OnlyOne 的选择器也必须校验：OnlyOneUuid 和 OnlyOneMap key 都要能对应到
// 当前显示器，且 map key 要与内层显示器配置的 UUID 一致。
func TestScreenCfgUuidsResolvableValidatesOnlyOneSelectors(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	validEntry := func(uuid string) *SysMonitorModeConfig {
		return &SysMonitorModeConfig{Monitors: SysMonitorConfigs{{UUID: uuid, Name: "DP-0", Enabled: true}}}
	}

	tests := []struct {
		name string
		cfg  *SysScreenConfig
		want bool
	}{
		{
			name: "valid selector",
			cfg: &SysScreenConfig{
				OnlyOneMap:  map[string]*SysMonitorModeConfig{"DP-0|fp|v1": validEntry("DP-0|fp|v1")},
				OnlyOneUuid: "DP-0|fp|v1",
			},
			want: true,
		},
		{
			name: "empty selector with valid map",
			cfg: &SysScreenConfig{
				OnlyOneMap: map[string]*SysMonitorModeConfig{"DP-0|fp|v1": validEntry("DP-0|fp|v1")},
			},
			want: true,
		},
		{
			name: "stale map key",
			cfg: &SysScreenConfig{
				OnlyOneMap:  map[string]*SysMonitorModeConfig{"@DP-9|fp|v1": validEntry("DP-0|fp|v1")},
				OnlyOneUuid: "DP-0|fp|v1",
			},
			want: false,
		},
		{
			name: "map key does not match inner uuid",
			cfg: &SysScreenConfig{
				OnlyOneMap:  map[string]*SysMonitorModeConfig{"DP-0|fp|v1": validEntry("DP-2|fp|v1")},
				OnlyOneUuid: "DP-0|fp|v1",
			},
			want: false,
		},
		{
			name: "stale only-one uuid",
			cfg: &SysScreenConfig{
				OnlyOneMap:  map[string]*SysMonitorModeConfig{"DP-0|fp|v1": validEntry("DP-0|fp|v1")},
				OnlyOneUuid: "@DP-9|fp|v1",
			},
			want: false,
		},
		{
			name: "only-one uuid not in map",
			cfg: &SysScreenConfig{
				OnlyOneMap:  map[string]*SysMonitorModeConfig{"DP-0|fp|v1": validEntry("DP-0|fp|v1")},
				OnlyOneUuid: "DP-2|fp|v1",
			},
			want: false,
		},
		{
			name: "empty map key",
			cfg: &SysScreenConfig{
				OnlyOneMap: map[string]*SysMonitorModeConfig{"": validEntry("DP-0|fp|v1")},
			},
			want: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := screenCfgUuidsResolvable(test.cfg, monitors); got != test.want {
				t.Fatalf("screenCfgUuidsResolvable = %v, want %v", got, test.want)
			}
		})
	}
}

// key 需要改写但 OnlyOne 选择器已经失效时，必须保留旧 key，不能写出
// “新 key + 旧 OnlyOne 选择器”的坏配置。
func TestUpdateUuidSkipsKeyRewriteWhenOnlyOneSelectorStale(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	oldKey := "DP-2|fp|v1,DP-0|fp|v1"
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			OnlyOneMap: map[string]*SysMonitorModeConfig{
				"@DP-9|fp|v1": {Monitors: SysMonitorConfigs{
					{UUID: "@DP-9|fp|v1", Name: "DP-0", Enabled: true},
				}},
			},
			OnlyOneUuid: "@DP-9|fp|v1",
		},
	}}

	if cfg.updateUuid(monitors) {
		t.Fatal("updateUuid rewrote the key while OnlyOne selectors are stale")
	}
	if _, ok := cfg.Screens[oldKey]; !ok {
		t.Fatalf("legacy key %q was dropped", oldKey)
	}
}

// OnlyOneUuid 为空时不能被 updateUuid 误填成第一台显示器（uuidV0 为空时
// GetByUuid 曾会匹配空字符串）。
func TestUpdateUuidKeepsEmptyOnlyOneUuid(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	cfg := &SysScreenConfig{Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
		{UUID: "DP-0|fp|v1", Name: "DP-0", Enabled: true},
		{UUID: "DP-2|fp|v1", Name: "DP-2", Enabled: true},
	}}}
	result, changed := cfg.updateUuid(monitors)
	if changed {
		t.Fatal("updateUuid changed a config with an empty OnlyOneUuid")
	}
	if result == nil {
		t.Fatal("updateUuid returned nil result")
	}
	if result.OnlyOneUuid != "" {
		t.Fatalf("result.OnlyOneUuid = %q, want empty", result.OnlyOneUuid)
	}
}

// Single 只保存一台显示器，不能要求它覆盖完整拓扑；否则一条 Single 配置
// 会阻止整条旧配置迁移。
func TestMigrateDuplicateUuidAcceptsSingleLayoutWithPartialTopology(t *testing.T) {
	edid := bytes.Repeat([]byte{0x5a}, 128)
	m1 := &Monitor{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", edid: edid, realConnected: true, X: 0, Y: 0}
	m2 := &Monitor{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1", edid: edid, realConnected: true, X: 3840, Y: 0}
	legacy := "@DP-3|" + edidFingerprint(edid) + "|v1"

	migration := &duplicateUuidMigration{
		groups:   map[string]Monitors{legacy: {m1, m2}},
		monitors: Monitors{m1, m2},
	}
	cfg := &SysScreenConfig{
		Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: legacy, Name: "DP-0", Enabled: true, X: 0, Y: 0},
			{UUID: legacy, Name: "DP-2", Enabled: true, X: 3840, Y: 0},
		}},
		Single: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: legacy, Name: "DP-0", Enabled: true, X: 0, Y: 0},
		}},
	}

	migrated, ok := cfg.migrateDuplicateUuid(migration)
	if !ok || migrated == nil {
		t.Fatal("migration rejected a config because of its partial Single layout")
	}
	if migrated.Single == nil || len(migrated.Single.Monitors) != 1 {
		t.Fatalf("Single layout was not migrated: %+v", migrated.Single)
	}
	if got := migrated.Single.Monitors[0].UUID; got != m1.uuid {
		t.Fatalf("Single monitor uuid = %q, want %q", got, m1.uuid)
	}
}

// 断连时必须清掉缓存；重插新显示器后不能继续返回旧显示器的 EDID。
func TestListSysDrmConnectorsDisconnectedInvalidatesCache(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-9"
	oldEdid := bytes.Repeat([]byte{0x5d}, 128)
	newEdid := bytes.Repeat([]byte{0x5e}, 128)

	writeTestConnector(t, dir, name, "connected", oldEdid)
	connectors := listSysDrmConnectors(dir)
	if len(connectors) != 1 || !bytes.Equal(connectors[0].edid, oldEdid) {
		t.Fatalf("initial probe = %+v, want old EDID", connectors)
	}

	if err := os.WriteFile(filepath.Join(dir, name, "status"), []byte("disconnected\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if connectors := listSysDrmConnectors(dir); len(connectors) != 0 {
		t.Fatalf("disconnected connector was returned: %+v", connectors)
	}

	if err := os.WriteFile(filepath.Join(dir, name, "edid"), newEdid, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name, "status"), []byte("connected\n"), 0644); err != nil {
		t.Fatal(err)
	}
	connectors = listSysDrmConnectors(dir)
	if len(connectors) != 1 || !bytes.Equal(connectors[0].edid, newEdid) {
		t.Fatalf("reconnected probe = %+v, want new EDID instead of cached old one", connectors)
	}
}

// reader 快速返回错误/空内容时也要沿用上次成功缓存，不能丢掉显示器身份。
func TestReadSysDrmEdidTimeoutFallsBackToCacheOnReadError(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-10"
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	edid := bytes.Repeat([]byte{0x5f}, 128)
	if err := os.WriteFile(filepath.Join(path, "edid"), edid, 0644); err != nil {
		t.Fatal(err)
	}

	oldReader := readSysDrmEdidFunc
	defer func() { readSysDrmEdidFunc = oldReader }()

	if got, err := readSysDrmEdidTimeout(dir, name); err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("initial read = %x, %v; want EDID", got, err)
	}

	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		return nil, errors.New("ordinary DDC read error")
	}
	got, err := readSysDrmEdidTimeout(dir, name)
	if err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("ordinary-error read = %x, %v; want cached EDID", got, err)
	}

	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		return nil, nil
	}
	got, err = readSysDrmEdidTimeout(dir, name)
	if err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("empty-result read = %x, %v; want cached EDID", got, err)
	}
}

// 配置里 Name/UUID 能匹配到已断开显示器且 Enabled=true 时，也不能启用它，
// 否则 apply 会找不到可用 CRTC。
func TestConfigureMonitorsDisablesDisconnectedMonitorWithMatchingEnabledConfig(t *testing.T) {
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", Enabled: true, realConnected: true},
		2: {ID: 2, Name: "DP-1", uuid: "DP-1|fp|v1", Enabled: true, realConnected: false},
	}
	configs := SysMonitorConfigs{
		{UUID: "DP-0|fp|v1", Name: "DP-0", Enabled: true, X: 0, Y: 0},
		{UUID: "DP-1|fp|v1", Name: "DP-1", Enabled: true, X: 3840, Y: 0},
	}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeExtend, monitorMap, configs)
	if len(enabled) != 1 || enabled[0] != monitorMap[1] {
		t.Fatalf("enabled monitors = %+v, want only the connected DP-0", enabled)
	}
	if monitorMap[2].Enabled {
		t.Fatal("disconnected monitor was enabled by a matching saved config")
	}
}

// 屏幕配置里出现 nil monitor 条目时，key 不能被改写；否则后续匹配会 panic。
func TestUpdateUuidSkipsKeyRewriteWithNilMonitorEntry(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	oldKey := "DP-2|fp|v1,DP-0|fp|v1"
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
			{UUID: "DP-0|fp|v1", Name: "DP-0", Enabled: true},
			nil,
			{UUID: "DP-2|fp|v1", Name: "DP-2", Enabled: true},
		}}},
	}}

	if cfg.updateUuid(monitors) {
		t.Fatal("updateUuid rewrote a config containing a nil monitor entry")
	}
	if _, ok := cfg.Screens[oldKey]; !ok {
		t.Fatalf("legacy key %q was dropped", oldKey)
	}
}

// uuidV0 是旧版的 UUID 别名，key 改写时必须一并 remap 成当前 monitor.uuid，
// 包括 OnlyOneMap key 和 OnlyOneUuid。
func TestUpdateUuidRemapsLegacyUuidV0Alias(t *testing.T) {
	monitors := Monitors{
		{ID: 1, Name: "DP-0", uuid: "DP-0|fp|v1", uuidV0: "v0-alias"},
		{ID: 2, Name: "DP-2", uuid: "DP-2|fp|v1"},
	}
	oldKey := "v0-alias,DP-2|fp|v1"
	newKey := "DP-0|fp|v1,DP-2|fp|v1"
	cfg := &SysConfig{Screens: map[string]*SysScreenConfig{
		oldKey: {
			Extend: &SysMonitorModeConfig{Monitors: SysMonitorConfigs{
				{UUID: "v0-alias", Name: "DP-0", Enabled: true},
				{UUID: "DP-2|fp|v1", Name: "DP-2", Enabled: true},
			}},
			OnlyOneMap: map[string]*SysMonitorModeConfig{
				"v0-alias": {Monitors: SysMonitorConfigs{
					{UUID: "v0-alias", Name: "DP-0", Enabled: true},
				}},
			},
			OnlyOneUuid: "v0-alias",
		},
	}}

	if !cfg.updateUuid(monitors) {
		t.Fatal("updateUuid did not rewrite a legacy uuidV0 alias")
	}
	screenCfg := cfg.Screens[newKey]
	if screenCfg == nil {
		t.Fatalf("rewritten key %q not found: %v", newKey, cfg.Screens)
	}
	if screenCfg.Extend.Monitors[0].UUID != "DP-0|fp|v1" {
		t.Fatalf("Extend uuid = %q, want canonical DP-0 uuid", screenCfg.Extend.Monitors[0].UUID)
	}
	if screenCfg.OnlyOneUuid != "DP-0|fp|v1" {
		t.Fatalf("OnlyOneUuid = %q, want canonical DP-0 uuid", screenCfg.OnlyOneUuid)
	}
	if _, ok := screenCfg.OnlyOneMap["DP-0|fp|v1"]; !ok {
		t.Fatalf("OnlyOneMap key was not remapped: %v", screenCfg.OnlyOneMap)
	}
}

// 多次成功读取后 state.attempt 必须归零，否则后续超时无法再重试。
func TestReadSysDrmEdidTimeoutRetriesAfterPriorSuccesses(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-11"
	key := filepath.Join(dir, name)
	edid := bytes.Repeat([]byte{0x6a}, 128)

	oldReader := readSysDrmEdidFunc
	oldTimeout := sysDrmEdidTimeout
	oldRetry := sysDrmEdidRetryInterval
	defer func() {
		readSysDrmEdidFunc = oldReader
		sysDrmEdidTimeout = oldTimeout
		sysDrmEdidRetryInterval = oldRetry
		sysDrmEdidStates.Delete(key)
	}()
	sysDrmEdidTimeout = 20 * time.Millisecond
	sysDrmEdidRetryInterval = 20 * time.Millisecond

	for i := 0; i < 3; i++ {
		readSysDrmEdidFunc = func(dir, name string) ([]byte, error) { return edid, nil }
		if got, err := readSysDrmEdidTimeout(dir, name); err != nil || !bytes.Equal(got, edid) {
			t.Fatalf("success read %d = %x, %v", i, got, err)
		}
	}

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	blockedCalls := 0
	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		mu.Lock()
		blockedCalls++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return nil, errSysDrmEdidTimeout
	}

	if got, err := readSysDrmEdidTimeout(dir, name); err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("first blocked read = %x, %v; want cached EDID after timeout", got, err)
	}
	<-started
	time.Sleep(2 * sysDrmEdidRetryInterval)
	if got, err := readSysDrmEdidTimeout(dir, name); err != nil || !bytes.Equal(got, edid) {
		t.Fatalf("retry after prior successes = %x, %v; want cached EDID", got, err)
	}
	<-started
	close(release)
	time.Sleep(20 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if blockedCalls != 2 {
		t.Fatalf("blocked reader called %d times, want retry to start (2)", blockedCalls)
	}
}

// connector 目录消失后必须清掉缓存；同一路径换上不同显示器时不能复用旧 EDID。
func TestListSysDrmConnectorsForgetsRemovedConnector(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-12"
	oldEdid := bytes.Repeat([]byte{0x6b}, 128)
	newEdid := bytes.Repeat([]byte{0x6c}, 128)

	writeTestConnector(t, dir, name, "connected", oldEdid)
	connectors := listSysDrmConnectors(dir)
	if len(connectors) != 1 || !bytes.Equal(connectors[0].edid, oldEdid) {
		t.Fatalf("initial probe = %+v, want old EDID", connectors)
	}

	if err := os.RemoveAll(filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
	if connectors := listSysDrmConnectors(dir); len(connectors) != 0 {
		t.Fatalf("removed connector was still returned: %+v", connectors)
	}

	writeTestConnector(t, dir, name, "connected", newEdid)
	oldReader := readSysDrmEdidFunc
	oldTimeout := sysDrmEdidTimeout
	defer func() {
		readSysDrmEdidFunc = oldReader
		sysDrmEdidTimeout = oldTimeout
	}()
	sysDrmEdidTimeout = 20 * time.Millisecond
	release := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		defer wg.Done()
		<-release
		return nil, errSysDrmEdidTimeout
	}

	if connectors := listSysDrmConnectors(dir); len(connectors) != 0 {
		t.Fatalf("reappeared connector reused stale cached EDID: %+v", connectors)
	}
	close(release)
	wg.Wait()
}

// 反复断连/重连不能绕过 outstanding 上限，否则会无限累积卡住的读取 goroutine。
func TestReadSysDrmEdidTimeoutReconnectRespectsOutstandingLimit(t *testing.T) {
	dir := t.TempDir()
	name := "card1-DP-13"
	key := filepath.Join(dir, name)

	oldReader := readSysDrmEdidFunc
	oldTimeout := sysDrmEdidTimeout
	oldRetry := sysDrmEdidRetryInterval
	defer func() {
		readSysDrmEdidFunc = oldReader
		sysDrmEdidTimeout = oldTimeout
		sysDrmEdidRetryInterval = oldRetry
		sysDrmEdidStates.Delete(key)
	}()
	sysDrmEdidTimeout = 10 * time.Millisecond
	sysDrmEdidRetryInterval = 10 * time.Millisecond

	started := make(chan struct{}, 4)
	release := make(chan struct{})
	var mu sync.Mutex
	calls := 0
	readSysDrmEdidFunc = func(dir, name string) ([]byte, error) {
		mu.Lock()
		calls++
		mu.Unlock()
		started <- struct{}{}
		<-release
		return nil, errSysDrmEdidTimeout
	}

	if _, err := readSysDrmEdidTimeout(dir, name); err != errSysDrmEdidTimeout {
		t.Fatalf("first read error = %v, want timeout", err)
	}
	<-started
	forgetSysDrmEdid(key)

	time.Sleep(2 * sysDrmEdidRetryInterval)
	if _, err := readSysDrmEdidTimeout(dir, name); err != errSysDrmEdidTimeout {
		t.Fatalf("second read error = %v, want timeout", err)
	}
	<-started
	forgetSysDrmEdid(key)

	if _, err := readSysDrmEdidTimeout(dir, name); err != errSysDrmEdidInFlight {
		t.Fatalf("third read error = %v, want in-flight limit", err)
	}
	select {
	case <-started:
		t.Fatal("third read started despite outstanding limit")
	default:
	}

	mu.Lock()
	if calls != sysDrmEdidMaxAttempts {
		t.Fatalf("reader called %d times, want %d", calls, sysDrmEdidMaxAttempts)
	}
	mu.Unlock()
	close(release)
}

func writeTestConnector(t *testing.T, dir, name, status string, edid []byte) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("mkdir %s failed: %v", path, err)
	}
	if err := os.WriteFile(filepath.Join(path, "edid"), edid, 0644); err != nil {
		t.Fatalf("write edid failed: %v", err)
	}
	if status == "" {
		return
	}
	if err := os.WriteFile(filepath.Join(path, "status"), []byte(status+"\n"), 0644); err != nil {
		t.Fatalf("write status failed: %v", err)
	}
}
