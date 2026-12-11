// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/linuxdeepin/go-lib/utils"
)

// writeTestEdid 在伪 /sys/class/drm 目录下构造一个 connector 及其 edid 文件。
// card 用于模拟跨显卡场景（card0 / card1）。
func writeTestEdid(t *testing.T, dir, card, connector string, edid []byte) {
	t.Helper()

	path := filepath.Join(dir, card+"-"+connector)
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatalf("mkdir %s failed: %v", path, err)
	}
	if err := os.WriteFile(filepath.Join(path, "edid"), edid, 0644); err != nil {
		t.Fatalf("write edid failed: %v", err)
	}
}

type testOutput struct {
	name string
	edid []byte
}

// testOutputUuids 走与 refreshMonitorsCache 相同的两步逻辑：
// 先读取本轮 connector 列表，再由 assignStdNames 决定标准名，
// 最后用 getOutputUuid 生成最终 UUID。返回 map[X 输出名]UUID。
func testOutputUuids(t *testing.T, dir string, outputs []testOutput) map[string]string {
	t.Helper()

	owners := make([]edidOwner, 0, len(outputs))
	for _, output := range outputs {
		owners = append(owners, edidOwner{
			Name:      output.name,
			Connected: true,
			EDID:      output.edid,
		})
	}

	stdNames := assignStdNames(owners, listSysDrmConnectors(dir))

	uuids := make(map[string]string, len(owners))
	for _, owner := range owners {
		uuids[owner.Name] = getOutputUuid(owner.Name, stdNames[owner.Name], owner.EDID)
	}
	return uuids
}

func assertDistinctUuids(t *testing.T, uuids map[string]string) {
	t.Helper()

	seen := make(map[string]string, len(uuids))
	for name, uuid := range uuids {
		if other, ok := seen[uuid]; ok {
			t.Fatalf("outputs %s and %s share UUID %s", other, name, uuid)
		}
		seen[uuid] = name
	}
}

func assertXFallbackUuid(t *testing.T, name, uuid string, edid []byte) {
	t.Helper()

	want := name + "|" + edidFingerprint(edid) + "|v1"
	if uuid != want {
		t.Fatalf("output %s UUID = %q, want X-name fallback %q", name, uuid, want)
	}
}

// 场景 A：本机形态。X 侧是 nvidia 的 DP-0/DP-2，sysfs 只有 card1-DP-3/DP-4
// 报告同一 EDID。旧实现会认领 card1-DP-3 并让两台显示器共享 UUID。
func TestUuidsIdenticalEdidSharedOnOtherCard(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x11}, 128)
	edidSys := bytes.Repeat([]byte{0x11}, 256)
	writeTestEdid(t, dir, "card1", "DP-3", edidSys)
	writeTestEdid(t, dir, "card1", "DP-4", edidSys)

	uuids := testOutputUuids(t, dir, []testOutput{
		{name: "DP-0", edid: edidX},
		{name: "DP-2", edid: edidX},
	})

	assertDistinctUuids(t, uuids)
	for name, uuid := range uuids {
		assertXFallbackUuid(t, name, uuid, edidX)
	}
}

// 场景 B：四屏同源，X 输出与 DRM connector 名字一一对应但 EDID 相同。
func TestUuidsFourIdenticalEdidMonitors(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x22}, 128)
	edidSys := bytes.Repeat([]byte{0x22}, 256)
	connectors := []string{"DP-1", "DP-2", "DP-3", "DP-4"}
	for _, connector := range connectors {
		writeTestEdid(t, dir, "card0", connector, edidSys)
	}

	outputs := make([]testOutput, 0, len(connectors))
	for _, connector := range connectors {
		outputs = append(outputs, testOutput{name: connector, edid: edidX})
	}
	uuids := testOutputUuids(t, dir, outputs)

	assertDistinctUuids(t, uuids)
	if len(uuids) != 4 {
		t.Fatalf("got %d UUIDs, want 4", len(uuids))
	}
	for name, uuid := range uuids {
		// 四台输出共享同一 EDID 指纹，无法判断端口归属，一律回退到 X 名。
		// 即使 X 名与 connector 一一对应，也不能沿用 @connector 形态，否则
		// connector 探测进度变化时 UUID 会漂移。
		assertXFallbackUuid(t, name, uuid, edidX)
	}
}

// 场景 D：部分探测。sysfs 只有 card1-DP-3 已探测出 EDID，card1-DP-4 的
// edid 为空。候选修复 4c853bd7 在此会误判为唯一匹配，从而让两台屏共享 UUID。
func TestUuidsIdenticalEdidPartiallyProbed(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x33}, 128)
	edidSys := bytes.Repeat([]byte{0x33}, 256)
	writeTestEdid(t, dir, "card1", "DP-3", edidSys)
	writeTestEdid(t, dir, "card1", "DP-4", nil)

	uuids := testOutputUuids(t, dir, []testOutput{
		{name: "DP-0", edid: edidX},
		{name: "DP-2", edid: edidX},
	})

	assertDistinctUuids(t, uuids)
	for name, uuid := range uuids {
		assertXFallbackUuid(t, name, uuid, edidX)
	}
}

func TestUuidsSameEdidPrefixDifferentLengths(t *testing.T) {
	dir := t.TempDir()
	prefix := bytes.Repeat([]byte{0x3c}, 128)
	edid256 := append(append([]byte{}, prefix...), bytes.Repeat([]byte{0x5a}, 128)...)
	// 只有一个 sysfs connector 完成探测时，两个不同长度的 X EDID
	// 都会按前缀命中同一 connector，最终必须一起回退。
	writeTestEdid(t, dir, "card1", "DP-3", edid256)

	uuids := testOutputUuids(t, dir, []testOutput{
		{name: "DP-0", edid: prefix},
		{name: "DP-2", edid: edid256},
	})
	assertDistinctUuids(t, uuids)
	assertXFallbackUuid(t, "DP-0", uuids["DP-0"], prefix)
	assertXFallbackUuid(t, "DP-2", uuids["DP-2"], edid256)
}

// 场景 C：跨卡同名。两台 X 输出共享同一 EDID 时，即使其中一台与
// card0-DP-2 同名，也不能据此猜测物理端口归属，全部回退到 X output 名。
// 跨 GPU 的物理端口归属需要 RandR provider 信息，属于独立问题。
func TestUuidsCrossCardSameName(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x44}, 128)
	edidSys := bytes.Repeat([]byte{0x44}, 256)
	writeTestEdid(t, dir, "card0", "DP-2", edidSys)
	writeTestEdid(t, dir, "card1", "DP-3", edidSys)
	writeTestEdid(t, dir, "card1", "DP-4", edidSys)

	uuids := testOutputUuids(t, dir, []testOutput{
		{name: "DP-0", edid: edidX},
		{name: "DP-2", edid: edidX},
	})

	assertDistinctUuids(t, uuids)
	for name, uuid := range uuids {
		assertXFallbackUuid(t, name, uuid, edidX)
	}
}

// 场景 E：EDID 唯一，兼容性回归。每台显示器各有一个 connector 时，
// UUID 必须与旧版逐字符一致，不能让存量配置失效。
func TestUuidsUniqueEdidKeepsLegacyFormat(t *testing.T) {
	dir := t.TempDir()
	edidA := bytes.Repeat([]byte{0x55}, 128)
	edidB := bytes.Repeat([]byte{0x66}, 128)
	writeTestEdid(t, dir, "card1", "DP-3", bytes.Repeat([]byte{0x55}, 256))
	writeTestEdid(t, dir, "card1", "DP-4", bytes.Repeat([]byte{0x66}, 256))

	uuids := testOutputUuids(t, dir, []testOutput{
		{name: "DP-0", edid: edidA},
		{name: "DP-2", edid: edidB},
	})

	wantDP0 := "@DP-3|" + edidFingerprint(edidA) + "|v1"
	if got := uuids["DP-0"]; got != wantDP0 {
		t.Fatalf("DP-0 UUID = %q, want %q", got, wantDP0)
	}
	wantDP2 := "@DP-4|" + edidFingerprint(edidB) + "|v1"
	if got := uuids["DP-2"]; got != wantDP2 {
		t.Fatalf("DP-2 UUID = %q, want %q", got, wantDP2)
	}
}

func TestEdidFingerprint(t *testing.T) {
	if got := edidFingerprint(nil); got != "" {
		t.Fatalf("edidFingerprint(nil) = %q, want empty", got)
	}
	if got := edidFingerprint(bytes.Repeat([]byte{0x01}, 127)); got != "" {
		t.Fatalf("edidFingerprint(127 bytes) = %q, want empty", got)
	}

	edid128 := bytes.Repeat([]byte{0x77}, 128)
	edid256 := append(append([]byte{}, edid128...), bytes.Repeat([]byte{0x88}, 128)...)
	if got, want := edidFingerprint(edid128), edidFingerprint(edid256); got != want {
		t.Fatalf("prefix-identical EDIDs got different fingerprints: %q != %q", got, want)
	}

	want, _ := utils.SumStrMd5(string(edid128))
	if got := edidFingerprint(edid128); got != want {
		t.Fatalf("edidFingerprint = %q, want %q", got, want)
	}
}

// 跨显卡同名 connector 不应被当成两个候选：只有一台显示器时保留旧 UUID。
func TestUuidsCrossCardDuplicateConnectorSingleMonitor(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x44}, 128)
	writeTestEdid(t, dir, "card0", "DP-2", bytes.Repeat([]byte{0x44}, 256))
	writeTestEdid(t, dir, "card1", "DP-2", bytes.Repeat([]byte{0x44}, 256))

	uuids := testOutputUuids(t, dir, []testOutput{{name: "DP-2", edid: edidX}})
	want := "@DP-2|" + edidFingerprint(edidX) + "|v1"
	if uuids["DP-2"] != want {
		t.Fatalf("single monitor UUID = %q, want unchanged legacy UUID %q", uuids["DP-2"], want)
	}
}

// 只有一台 X 显示器、多个 connector 报同一 EDID（MST/扩展坞形态）时不存在
// UUID 冲突，必须保留旧实现的 @connector UUID，不能让存量配置失效。
func TestUuidsSingleMonitorMultipleConnectors(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x9a}, 128)
	writeTestEdid(t, dir, "card0", "DP-3", bytes.Repeat([]byte{0x9a}, 256))
	writeTestEdid(t, dir, "card0", "DP-4", bytes.Repeat([]byte{0x9a}, 256))

	uuids := testOutputUuids(t, dir, []testOutput{{name: "DP-0", edid: edidX}})
	want := "@DP-3|" + edidFingerprint(edidX) + "|v1"
	if uuids["DP-0"] != want {
		t.Fatalf("single monitor UUID = %q, want unchanged legacy UUID %q", uuids["DP-0"], want)
	}
}

// A1 回归：只有一台 X 输出时，即使 X 输出名与某个 connector 精确匹配，
// 也必须保持旧实现的“取第一个候选”，否则健康机器升级后 UUID 会从
// @DP-2|... 变成 @DP-3|...，存量布局丢失。
func TestUuidsSingleMonitorExactConnectorNotFirstKeepsLegacyUuid(t *testing.T) {
	edid := bytes.Repeat([]byte{0x5a}, 128)
	connectors := []drmConnector{
		{name: "DP-2", edid: edid},
		{name: "DP-3", edid: edid},
	}
	legacyCandidates := matchConnectorNames(connectors, edid)
	if len(legacyCandidates) < 2 {
		t.Fatalf("got %d connector candidates, want at least 2", len(legacyCandidates))
	}
	legacyUuid := getOutputUuid("DP-3", legacyCandidates[0], edid)

	stdNames := assignStdNames([]edidOwner{
		{Name: "DP-3", Connected: true, EDID: edid},
	}, connectors)
	got := getOutputUuid("DP-3", stdNames["DP-3"], edid)

	if got != legacyUuid {
		t.Fatalf("single monitor UUID changed: got %q, legacy %q", got, legacyUuid)
	}
	want := "@DP-2|" + edidFingerprint(edid) + "|v1"
	if got != want {
		t.Fatalf("single monitor UUID = %q, want legacy first-candidate UUID %q", got, want)
	}
}

// 多个输出共享同一 EDID 指纹时无法判断端口归属，直接全部回退（空 stdName）。
func TestAssignStdNamesSharedStdNameFallsBack(t *testing.T) {
	edid := bytes.Repeat([]byte{0xcc}, 128)
	connectors := []drmConnector{
		{name: "DP-3", edid: bytes.Repeat([]byte{0xcc}, 256)},
		{name: "DP-4", edid: bytes.Repeat([]byte{0xcc}, 256)},
	}

	got := assignStdNames([]edidOwner{
		{Name: "DP-0", Connected: true, EDID: edid},
		{Name: "DP-2", Connected: true, EDID: edid},
	}, connectors)

	for _, name := range []string{"DP-0", "DP-2"} {
		if stdName, ok := got[name]; ok && stdName != "" {
			t.Fatalf("assignStdNames[%q] = %q, want empty fallback", name, stdName)
		}
	}
}

func TestAssignStdNamesSkipsDisconnectedAndShortEdid(t *testing.T) {
	connectors := []drmConnector{
		{name: "std-DP-0", edid: bytes.Repeat([]byte{0x01}, 128)},
		{name: "std-DP-2", edid: bytes.Repeat([]byte{0x02}, 128)},
		{name: "std-DP-3", edid: bytes.Repeat([]byte{0x03}, 128)},
		{name: "std-DP-4", edid: bytes.Repeat([]byte{0x04}, 128)},
	}

	got := assignStdNames([]edidOwner{
		{Name: "DP-0", Connected: true, EDID: bytes.Repeat([]byte{0x01}, 128)},
		{Name: "DP-2", Connected: true, EDID: bytes.Repeat([]byte{0x02}, 128)},
		{Name: "DP-3", Connected: false, EDID: bytes.Repeat([]byte{0x03}, 128)},
		{Name: "DP-4", Connected: true, EDID: bytes.Repeat([]byte{0x04}, 100)},
	}, connectors)

	if got["DP-0"] != "std-DP-0" || got["DP-2"] != "std-DP-2" {
		t.Fatalf("unique EDID stdNames = %+v, want std-DP-0 / std-DP-2", got)
	}
	if _, ok := got["DP-3"]; ok {
		t.Fatalf("disconnected output got stdName %q", got["DP-3"])
	}
	if _, ok := got["DP-4"]; ok {
		t.Fatalf("short-EDID output got stdName %q", got["DP-4"])
	}
}

func TestGetOutputUuidIdenticalEdidUsesDistinctStdNames(t *testing.T) {
	edid := bytes.Repeat([]byte{0x78}, 128)
	// 固定 X 输出名，只改变 stdName：若 getOutputUuid 忽略 stdName，
	// 所有结果都会相同，该用例必然失败。
	const xName = "DP-0"
	seen := make(map[string]string)
	for _, stdName := range []string{"DP-1", "DP-2", "DP-3", "DP-4"} {
		uuid := getOutputUuid(xName, stdName, edid)
		want := "@" + stdName + "|" + edidFingerprint(edid) + "|v1"
		if uuid != want {
			t.Fatalf("stdName %s UUID = %q, want %q", stdName, uuid, want)
		}
		if other, ok := seen[uuid]; ok {
			t.Fatalf("stdName %s and %s got the same UUID %s", other, stdName, uuid)
		}
		seen[uuid] = stdName
	}
}

func TestSysMonitorConfigsGetByUuidAndNameWithMonitor(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	cfgs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-4", X: 0},
		{UUID: uuid, Name: "DP-1", X: 3840},
		{UUID: uuid, Name: "DP-2", X: 7680},
		{UUID: uuid, Name: "DP-3", X: 11520},
	}

	want := map[string]int16{
		"DP-1": 3840,
		"DP-2": 7680,
		"DP-3": 11520,
		"DP-4": 0,
	}
	for name, wantX := range want {
		cfg := cfgs.getByUuidAndNameWithMonitor(uuid, name, nil)
		if cfg == nil {
			t.Fatalf("getByUuidAndNameWithMonitor(%q) returned nil", name)
		}
		if cfg.X != wantX {
			t.Fatalf("getByUuidAndNameWithMonitor(%q).X = %d, want %d", name, cfg.X, wantX)
		}
	}

	if cfg := cfgs.getByUuidAndNameWithMonitor(uuid, "DP-9", nil); cfg != nil {
		t.Fatalf("getByUuidAndNameWithMonitor should not pick the first of an ambiguous duplicate UUID, got %+v", cfg)
	}

	// 有当前显示器信息时，只有位置和分辨率完全一致的唯一配置才会被采用。
	monitor := &Monitor{Name: "DP-9", uuid: uuid, X: 7680, Y: 0}
	if cfg := cfgs.getByUuidAndNameWithMonitor(uuid, "DP-9", monitor); cfg == nil || cfg.Name != "DP-2" {
		t.Fatalf("geometry fallback returned %+v, want DP-2", cfg)
	}

	cfgs[0].Primary = true
	cfgs.setPrimaryByUuidAndName(uuid, "DP-2")
	primaryCount := 0
	for _, cfg := range cfgs {
		if cfg.Primary {
			primaryCount++
			if cfg.Name != "DP-2" {
				t.Fatalf("unexpected primary config: %+v", cfg)
			}
		}
	}
	if primaryCount != 1 {
		t.Fatalf("primary count = %d, want 1", primaryCount)
	}
}

func TestSysMonitorConfigsGetByUuidAndNameWithMonitorUniqueFallback(t *testing.T) {
	cfgs := SysMonitorConfigs{
		{UUID: "unique-uuid", Name: "DP-1", X: 3840},
	}

	cfg := cfgs.getByUuidAndNameWithMonitor("unique-uuid", "DP-9", nil)
	if cfg == nil {
		t.Fatal("getByUuidAndNameWithMonitor should fall back to unique UUID")
	}
	if cfg.X != 3840 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestMonitorsGetByUuidAndNameOrUuid(t *testing.T) {
	monitors := Monitors{
		&Monitor{Name: "DP-1", uuid: "duplicate-uuid"},
		&Monitor{Name: "DP-2", uuid: "duplicate-uuid"},
	}

	if got := monitors.GetByUuidAndNameOrUuid("duplicate-uuid", "DP-2"); got == nil || got.Name != "DP-2" {
		t.Fatalf("GetByUuidAndNameOrUuid returned %+v, want DP-2", got)
	}
	if got := monitors.GetByUuidAndNameOrUuid("duplicate-uuid", "DP-9"); got != monitors.GetByUuid("duplicate-uuid") {
		t.Fatalf("GetByUuidAndNameOrUuid unknown-name fallback returned %+v, want same monitor as GetByUuid", got)
	}

	unique := Monitors{&Monitor{Name: "DP-1", uuid: "unique-uuid"}}
	if got := unique.GetByUuidAndNameOrUuid("unique-uuid", "DP-9"); got == nil || got.Name != "DP-1" {
		t.Fatalf("GetByUuidAndNameOrUuid unique fallback returned %+v, want DP-1", got)
	}
}

// updateSysMonitorConfigsName 不能在 UUID 有歧义时用同一个输出名覆盖多条
// 配置的 Name，否则 (UUID, Name) 这第二道防线会被破坏。
func TestUpdateSysMonitorConfigsNameKeepsDuplicateUuidNames(t *testing.T) {
	const uuid = "@DP-3|hash|v1"
	configs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-0", X: 0},
		{UUID: uuid, Name: "DP-2", X: 3840},
	}
	monitorMap := map[uint32]*Monitor{
		1: {Name: "DP-2", uuid: uuid},
		2: {Name: "DP-2", uuid: uuid},
	}

	updateSysMonitorConfigsName(configs, monitorMap)

	if configs[0].Name != "DP-0" || configs[1].Name != "DP-2" {
		t.Fatalf("duplicate UUID configs were collapsed to %q / %q, want DP-0 / DP-2",
			configs[0].Name, configs[1].Name)
	}
}

// 没有歧义时仍按 UUID 回填 Name，保持原有行为。
func TestUpdateSysMonitorConfigsNameFillsUniqueUuid(t *testing.T) {
	configs := SysMonitorConfigs{
		{UUID: "uuid-1", Name: "", X: 0},
		{UUID: "uuid-2", Name: "", X: 3840},
	}
	monitorMap := map[uint32]*Monitor{
		1: {Name: "DP-0", uuid: "uuid-1"},
		2: {Name: "DP-2", uuid: "uuid-2"},
	}

	updateSysMonitorConfigsName(configs, monitorMap)

	if configs[0].Name != "DP-0" || configs[1].Name != "DP-2" {
		t.Fatalf("unique UUID names = %q / %q, want DP-0 / DP-2",
			configs[0].Name, configs[1].Name)
	}
}

func TestUpdateSysMonitorConfigsNameDoesNotGuessDuplicateEmptyName(t *testing.T) {
	const uuid = "@DP-3|hash|v1"
	configs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-0"},
		{UUID: uuid, Name: ""},
	}
	monitorMap := map[uint32]*Monitor{
		1: {Name: "DP-2", uuid: uuid},
		2: {Name: "DP-0", uuid: uuid},
	}

	updateSysMonitorConfigsName(configs, monitorMap)
	if configs[0].Name != "DP-0" || configs[1].Name != "" {
		t.Fatalf("duplicate UUID names were guessed: %q / %q", configs[0].Name, configs[1].Name)
	}
}

func TestAssignStdNamesOnlyDuplicateResolutionFallsBack(t *testing.T) {
	got := assignStdNames([]edidOwner{
		{Name: "DP-0", Connected: true, EDID: bytes.Repeat([]byte{0x01}, 128)},
		{Name: "DP-2", Connected: true, EDID: bytes.Repeat([]byte{0x01}, 128)},
		{Name: "DP-4", Connected: true, EDID: bytes.Repeat([]byte{0x02}, 128)},
	}, []drmConnector{
		{name: "DP-3", edid: bytes.Repeat([]byte{0x01}, 128)},
		{name: "DP-4", edid: bytes.Repeat([]byte{0x02}, 128)},
	})

	if _, ok := got["DP-0"]; ok {
		t.Fatalf("duplicate stdName was retained for DP-0: %+v", got)
	}
	if _, ok := got["DP-2"]; ok {
		t.Fatalf("duplicate stdName was retained for DP-2: %+v", got)
	}
	if got["DP-4"] != "DP-4" {
		t.Fatalf("unique resolved stdName changed: %+v", got)
	}
}

// 标准名判定不得依赖历史：先单屏后热插第二台，与直接双屏冷启动（daemon
// 重启）必须得到完全相同的 UUID，否则热插时保存的布局会在重启后失效。
func TestUuidsStableAcrossHotplugAndRestart(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x11}, 128)
	edidSys := bytes.Repeat([]byte{0x11}, 256)
	writeTestEdid(t, dir, "card1", "DP-3", edidSys)

	// 阶段 1：只接 A，sysfs 只有 DP-3 完成探测，此时 A 独占候选，保留旧 UUID。
	single := testOutputUuids(t, dir, []testOutput{{name: "DP-0", edid: edidX}})
	wantSingle := "@DP-3|" + edidFingerprint(edidX) + "|v1"
	if single["DP-0"] != wantSingle {
		t.Fatalf("single monitor UUID = %q, want %q", single["DP-0"], wantSingle)
	}

	// 阶段 2：热插同型号 B，DP-4 也探测完成。
	writeTestEdid(t, dir, "card1", "DP-4", edidSys)
	outputs := []testOutput{{name: "DP-0", edid: edidX}, {name: "DP-2", edid: edidX}}
	hot := testOutputUuids(t, dir, outputs)
	assertDistinctUuids(t, hot)

	// 阶段 3：daemon 重启后冷启动，同一拓扑必须得到同一组 UUID。
	cold := testOutputUuids(t, dir, outputs)
	for name, uuid := range hot {
		if cold[name] != uuid {
			t.Fatalf("output %s UUID drifted across restart: %q -> %q", name, uuid, cold[name])
		}
	}
}

// 两台同 EDID 输出时，connector EDID 是逐步探测出来的。旧算法会在
// 同名端口稍后才可读时，把该输出从回退 UUID 改成 @connector UUID，导致同一
// 拓扑的 UUID 漂移。多输出直接回退后，探测进度不应再影响结果。
func TestUuidsStableWhileConnectorEdidProbeCompletes(t *testing.T) {
	dir := t.TempDir()
	edidX := bytes.Repeat([]byte{0x6b}, 128)
	edidSys := bytes.Repeat([]byte{0x6b}, 256)
	// 先只有 DP-3 的 EDID 可读，DP-4 尚未探测完成。
	writeTestEdid(t, dir, "card0", "DP-3", edidSys)
	writeTestEdid(t, dir, "card0", "DP-4", nil)

	outputs := []testOutput{
		{name: "DP-3", edid: edidX},
		{name: "DP-4", edid: edidX},
	}
	partial := testOutputUuids(t, dir, outputs)
	assertDistinctUuids(t, partial)

	// 探测完成，DP-4 也能读到同一 EDID。
	writeTestEdid(t, dir, "card0", "DP-4", edidSys)
	complete := testOutputUuids(t, dir, outputs)
	assertDistinctUuids(t, complete)

	for name, uuid := range partial {
		if complete[name] != uuid {
			t.Fatalf("output %s UUID drifted while connector EDID probe completed: %q -> %q",
				name, uuid, complete[name])
		}
	}
	for name, uuid := range partial {
		// 多输出同 EDID 一律回退到 X output 名。
		assertXFallbackUuid(t, name, uuid, edidX)
	}
}

// 多输出同 EDID 时端口归属无法判定，结果不应依赖 connector 的枚举顺序。
func TestAssignStdNamesMultiOutputIndependentOfConnectorOrder(t *testing.T) {
	edid := bytes.Repeat([]byte{0x6c}, 128)
	connectors := []drmConnector{
		{name: "DP-1", edid: edid},
		{name: "DP-2", edid: edid},
		{name: "DP-3", edid: edid},
		{name: "DP-4", edid: edid},
	}
	reversed := make([]drmConnector, len(connectors))
	for i, connector := range connectors {
		reversed[len(connectors)-1-i] = connector
	}

	owners := []edidOwner{
		{Name: "DP-0", Connected: true, EDID: edid},
		{Name: "DP-2", Connected: true, EDID: edid},
	}
	forward := assignStdNames(owners, connectors)
	backward := assignStdNames(owners, reversed)

	if len(forward) != 0 || len(backward) != 0 {
		t.Fatalf("multi-output stdNames depend on connector order: %+v vs %+v", forward, backward)
	}
	for _, owner := range owners {
		forwardUuid := getOutputUuid(owner.Name, forward[owner.Name], edid)
		backwardUuid := getOutputUuid(owner.Name, backward[owner.Name], edid)
		if forwardUuid != backwardUuid {
			t.Fatalf("output %s UUID depends on connector order: %q vs %q",
				owner.Name, forwardUuid, backwardUuid)
		}
	}
}

// 换接不同 EDID 的显示器后，同一 X 输出必须得到新 UUID，不能复用旧标准名。
func TestUuidsChangeWhenMonitorReplaced(t *testing.T) {
	dir := t.TempDir()
	edidA := bytes.Repeat([]byte{0xa1}, 128)
	edidB := bytes.Repeat([]byte{0xb2}, 128)
	writeTestEdid(t, dir, "card1", "DP-3", bytes.Repeat([]byte{0xa1}, 256))

	before := testOutputUuids(t, dir, []testOutput{{name: "DP-0", edid: edidA}})

	writeTestEdid(t, dir, "card1", "DP-3", bytes.Repeat([]byte{0xb2}, 256))
	after := testOutputUuids(t, dir, []testOutput{{name: "DP-0", edid: edidB}})

	if before["DP-0"] == after["DP-0"] {
		t.Fatalf("UUID did not change after replacing the monitor: %q", before["DP-0"])
	}
	if after["DP-0"] != "@DP-3|"+edidFingerprint(edidB)+"|v1" {
		t.Fatalf("unexpected UUID after replacement: %q", after["DP-0"])
	}
}

func TestAssignStdNamesSameNameDifferentEdidKeepsLegacyUuid(t *testing.T) {
	// card0-DP-2 与 card2-DP-2 可以让不同 EDID 的输出都解析为 DP-2。
	// 由于最终 UUID 还含有不同的 EDID 指纹，它们本来就不冲突，不能回退。
	got := assignStdNames([]edidOwner{
		{Name: "DP-0", Connected: true, EDID: bytes.Repeat([]byte{0x01}, 128)},
		{Name: "DP-1", Connected: true, EDID: bytes.Repeat([]byte{0x02}, 128)},
	}, []drmConnector{
		{name: "DP-2", edid: bytes.Repeat([]byte{0x01}, 128)},
		{name: "DP-2", edid: bytes.Repeat([]byte{0x02}, 128)},
	})
	if got["DP-0"] != "DP-2" || got["DP-1"] != "DP-2" {
		t.Fatalf("non-conflicting UUID inputs were changed: %+v", got)
	}
}

func TestSetPrimaryByUuidAndNameFallsBackToUuid(t *testing.T) {
	cfgs := SysMonitorConfigs{
		{UUID: "uuid-1", Name: "old-name"},
		{UUID: "uuid-2", Name: "other", Primary: true},
	}
	cfgs.setPrimaryByUuidAndName("uuid-1", "new-name")
	if !cfgs[0].Primary || cfgs[1].Primary {
		t.Fatalf("UUID fallback did not preserve exactly one primary: %+v", cfgs)
	}
}

// 重复 UUID + Name 过期时，setPrimaryByUuidAndName 不能退化成按 UUID 匹配，
// 否则同一 UUID 的多条配置会全部变成 Primary。
func TestSetPrimaryByUuidAndNameDuplicateUuidStaleNameKeepsSinglePrimary(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	cfgs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-0"},
		{UUID: uuid, Name: "DP-2", Primary: true},
	}
	cfgs.setPrimaryByUuidAndName(uuid, "stale-name")
	primaryCount := 0
	for _, cfg := range cfgs {
		if cfg.Primary {
			primaryCount++
		}
	}
	if primaryCount != 1 {
		t.Fatalf("primary count = %d, want 1: %+v", primaryCount, cfgs)
	}
	if !cfgs[1].Primary {
		t.Fatalf("existing primary was cleared: %+v", cfgs)
	}
}

// B1：重复 UUID 且 Name 完全不匹配时，不能无脑取第一条配置。
func TestGetByUuidAndNameWithMonitorDuplicateUuidAmbiguousReturnsNil(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	cfgs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-0", X: 0},
		{UUID: uuid, Name: "DP-2", X: 3840},
	}

	if cfg := cfgs.getByUuidAndNameWithMonitor(uuid, "DP-9", nil); cfg != nil {
		t.Fatalf("getByUuidAndNameWithMonitor returned the first duplicate config: %+v", cfg)
	}

	// 几何信息本身有歧义时也必须放弃，不能返回任意一条。
	sameGeometry := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-0", X: 0, Y: 0},
		{UUID: uuid, Name: "DP-2", X: 0, Y: 0},
	}
	ambiguous := &Monitor{Name: "DP-9", uuid: uuid, X: 0, Y: 0}
	if cfg := sameGeometry.getByUuidAndNameWithMonitor(uuid, "DP-9", ambiguous); cfg != nil {
		t.Fatalf("ambiguous geometry fallback returned %+v", cfg)
	}

	// 几何唯一时可以用作兜底。
	unique := &Monitor{Name: "DP-9", uuid: uuid, X: 3840, Y: 0}
	if cfg := cfgs.getByUuidAndNameWithMonitor(uuid, "DP-9", unique); cfg == nil || cfg.Name != "DP-2" {
		t.Fatalf("unique geometry fallback returned %+v, want DP-2", cfg)
	}
}

// B1：旧重复 UUID 配置无法唯一匹配时，applySysMonitorConfigs 不得禁用物理已连接
// 的显示器，也不能把同一条配置的坐标写到多台显示器上。
func TestConfigureMonitorsKeepsAmbiguousDuplicateUuidMonitors(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: uuid, Enabled: true, realConnected: true, X: 100, Y: 0, Width: 1920, Height: 1080},
		2: {ID: 2, Name: "DP-2", uuid: uuid, Enabled: true, realConnected: true, X: 2020, Y: 0, Width: 1920, Height: 1080},
	}
	configs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-8", Enabled: true, X: 0, Y: 0, Width: 1920, Height: 1080},
		{UUID: uuid, Name: "DP-9", Enabled: true, X: 1920, Y: 0, Width: 1920, Height: 1080},
	}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeExtend, monitorMap, configs)
	if len(enabled) != 2 {
		t.Fatalf("enabled monitors = %d, want both retained", len(enabled))
	}
	if !monitorMap[1].Enabled || !monitorMap[2].Enabled {
		t.Fatalf("ambiguous duplicate uuid config disabled a monitor: %+v", monitorMap)
	}
	if monitorMap[1].X != 100 || monitorMap[2].X != 2020 {
		t.Fatalf("ambiguous duplicate uuid config rewrote coordinates: %d / %d",
			monitorMap[1].X, monitorMap[2].X)
	}
	if monitorMap[1].X == monitorMap[2].X {
		t.Fatalf("monitors ended up with identical coordinates: %+v", monitorMap)
	}
}

// 重复 UUID 且无法唯一匹配时，物理连接检查同样要先于 continue 生效：
// 未连接的显示器必须关闭，已连接但当前是关闭状态的显示器必须重新启用。
func TestConfigureMonitorsAmbiguousDuplicateUuidAppliesConnectionState(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: uuid, Enabled: false, realConnected: true, X: 100, Y: 0, Width: 1920, Height: 1080},
		2: {ID: 2, Name: "DP-2", uuid: uuid, Enabled: true, realConnected: false, X: 2020, Y: 0, Width: 1920, Height: 1080},
	}
	configs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-8", Enabled: true, X: 0, Y: 0, Width: 1920, Height: 1080},
		{UUID: uuid, Name: "DP-9", Enabled: true, X: 1920, Y: 0, Width: 1920, Height: 1080},
	}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeExtend, monitorMap, configs)
	if len(enabled) != 1 || enabled[0] != monitorMap[1] {
		t.Fatalf("enabled monitors = %+v, want only the connected DP-0", enabled)
	}
	if !monitorMap[1].Enabled {
		t.Fatal("connected monitor stayed disabled on ambiguous config")
	}
	if monitorMap[2].Enabled {
		t.Fatal("disconnected monitor stayed enabled on ambiguous config")
	}
}

// OnlyOne 模式下 ambiguous 配置也不能让未选中的显示器保持启用。
func TestConfigureMonitorsOnlyOneAmbiguousDuplicateUuidDisablesAll(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: uuid, Enabled: true, realConnected: true, X: 100, Y: 0},
		2: {ID: 2, Name: "DP-2", uuid: uuid, Enabled: true, realConnected: true, X: 2020, Y: 0},
	}
	configs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-8", Enabled: true, X: 0, Y: 0},
		{UUID: uuid, Name: "DP-9", Enabled: true, X: 1920, Y: 0},
	}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeOnlyOne, monitorMap, configs)
	if len(enabled) != 0 {
		t.Fatalf("enabled monitors = %+v, want none in only-one mode", enabled)
	}
	if monitorMap[1].Enabled || monitorMap[2].Enabled {
		t.Fatalf("ambiguous only-one config left monitors enabled: %+v", monitorMap)
	}
}

// B1 兼容性：UUID 唯一时 Name 不匹配仍回退到该 UUID 的唯一配置并正常应用。
func TestConfigureMonitorsUniqueUuidFallbackStillApplies(t *testing.T) {
	monitorMap := map[uint32]*Monitor{
		1: {ID: 1, Name: "DP-0", uuid: "unique-uuid", Enabled: true, realConnected: true, X: 50, Y: 0},
	}
	configs := SysMonitorConfigs{
		{UUID: "unique-uuid", Name: "stale-name", Enabled: true, X: 1920, Y: 0},
	}

	m := &Manager{}
	_, enabled := m.configureMonitorsFromConfigs(DisplayModeExtend, monitorMap, configs)
	if len(enabled) != 1 {
		t.Fatalf("enabled monitors = %d, want 1", len(enabled))
	}
	if got := monitorMap[1].X; got != 1920 {
		t.Fatalf("unique UUID fallback was not applied: X = %d, want 1920", got)
	}
}

// 重复 UUID 且 Name 全部过期时，setPrimaryConfig 只能把几何唯一命中的那条
// 配置设为主屏，不能退化成按 UUID 匹配导致多条 Primary。
func TestSetPrimaryConfigUsesMatchedPointerOnly(t *testing.T) {
	const uuid = "@DP-1|hash|v1"
	cfgs := SysMonitorConfigs{
		{UUID: uuid, Name: "DP-8", X: 0, Y: 0, Width: 1920, Height: 1080},
		{UUID: uuid, Name: "DP-9", X: 1920, Y: 0, Width: 1920, Height: 1080},
	}
	// 原有主屏是错误的那一条，验证会被清理。
	cfgs[0].Primary = true

	monitor := &Monitor{Name: "DP-2", uuid: uuid, X: 1920, Y: 0, Width: 1920, Height: 1080}
	target := cfgs.getByUuidAndNameWithMonitor(uuid, monitor.Name, monitor)
	if target == nil {
		t.Fatal("geometry disambiguation did not match any config")
	}
	if target.Name != "DP-9" {
		t.Fatalf("matched config = %q, want DP-9", target.Name)
	}

	cfgs.setPrimaryConfig(target)

	primaryCount := 0
	var primary *SysMonitorConfig
	for _, cfg := range cfgs {
		if cfg.Primary {
			primaryCount++
			primary = cfg
		}
	}
	if primaryCount != 1 {
		t.Fatalf("primary count = %d, want exactly 1: %+v", primaryCount, cfgs)
	}
	if primary != target {
		t.Fatalf("primary config = %+v, want matched %+v", primary, target)
	}

	// nil target 不能 panic，也不能改变现有 Primary 状态。
	cfgs.setPrimaryConfig(nil)
	if !cfgs[1].Primary || cfgs[0].Primary {
		t.Fatalf("setPrimaryConfig(nil) changed primary state: %+v", cfgs)
	}
}
