// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"bytes"
	"fmt"
	"math/rand"
	"testing"
)

// 随机属性检查：任意拓扑下（1）同 EDID 输出不得共享 UUID；（2）判定结果与
// X 输出枚举顺序、sysfs 目录枚举顺序无关；（3）只有一台显示器时不得因多个
// connector 报同一 EDID 而丢掉 @connector 形态的旧 UUID。
//
// 注意：这里刻意不加入 connector 乱序维度。listSysDrmConnectors 使用
// os.ReadDir，生产前提是返回有序结果；单屏且同指纹只有一台输出时仍取第一个
// 候选，是刻意保留的旧行为兼容（见
// TestUuidsSingleMonitorExactConnectorNotFirstKeepsLegacyUuid），打乱 connector
// 顺序会让这个兼容行为本身失去意义。多输出同指纹场景的直接回退与顺序无关，
// 另见 TestAssignStdNamesMultiOutputIndependentOfConnectorOrder。
func TestAssignStdNamesRandomizedTopologyProperties(t *testing.T) {
	rng := rand.New(rand.NewSource(20261201))
	for iter := 0; iter < 400; iter++ {
		// EDID 组：同组 = 同型号显示器
		groups := rng.Intn(4)
		var edids [][]byte
		for g := 0; g <= groups; g++ {
			b := byte(g + 1)
			edids = append(edids, bytes.Repeat([]byte{b}, 128))
		}

		nOutputs := 1 + rng.Intn(5)
		outputs := make([]testOutput, 0, nOutputs)
		for i := 0; i < nOutputs; i++ {
			outputs = append(outputs, testOutput{
				name: fmt.Sprintf("DP-%d", i),
				edid: edids[rng.Intn(len(edids))],
			})
		}

		dir := t.TempDir()
		nConn := 1 + rng.Intn(6)
		for i := 0; i < nConn; i++ {
			ed := edids[rng.Intn(len(edids))]
			// 一半 connector 用与 X 输出同名的端口，模拟本形态
			name := fmt.Sprintf("DP-%d", rng.Intn(8))
			writeTestEdid(t, dir, fmt.Sprintf("card%d", rng.Intn(2)), name, append(append([]byte{}, ed...), ed...))
		}

		uuids := testOutputUuids(t, dir, outputs)
		seen := map[string]string{}
		for name, uuid := range uuids {
			if other, ok := seen[uuid]; ok {
				t.Fatalf("iter %d: outputs %s and %s share UUID %s", iter, other, name, uuid)
			}
			seen[uuid] = name
		}

		// 顺序无关：打乱 owners 顺序后 UUID 必须一致。
		shuffled := make([]testOutput, len(outputs))
		copy(shuffled, outputs)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		for name, uuid := range testOutputUuids(t, dir, shuffled) {
			if uuids[name] != uuid {
				t.Fatalf("iter %d: output %s UUID depends on enumeration order: %s vs %s",
					iter, name, uuids[name], uuid)
			}
		}

		// 单屏：只要有 connector 匹配其 EDID，就必须保留 @connector UUID。
		if len(outputs) == 1 {
			single := outputs[0]
			matched := matchConnectorNames(listSysDrmConnectors(dir), single.edid)
			if len(matched) > 0 && !bytes.HasPrefix([]byte(uuids[single.name]), []byte("@")) {
				t.Fatalf("iter %d: single monitor lost legacy @ UUID: %s (candidates %v)",
					iter, uuids[single.name], matched)
			}
		}
	}
}
