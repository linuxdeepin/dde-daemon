// SPDX-FileCopyrightText: 2022 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
	hostname1 "github.com/linuxdeepin/go-dbus-factory/system/org.freedesktop.hostname1"
	"github.com/linuxdeepin/go-gir/gudev-1.0"
	"github.com/linuxdeepin/go-lib/utils"
	"github.com/linuxdeepin/go-x11-client/ext/randr"
)

func getRotations(origin uint16) []uint16 {
	var ret []uint16

	if origin&randr.RotationRotate0 == randr.RotationRotate0 {
		ret = append(ret, randr.RotationRotate0)
	}
	if origin&randr.RotationRotate90 == randr.RotationRotate90 {
		ret = append(ret, randr.RotationRotate90)
	}
	if origin&randr.RotationRotate180 == randr.RotationRotate180 {
		ret = append(ret, randr.RotationRotate180)
	}
	if origin&randr.RotationRotate270 == randr.RotationRotate270 {
		ret = append(ret, randr.RotationRotate270)
	}
	return ret
}

func getReflects(origin uint16) []uint16 {
	var ret = []uint16{0}

	if origin&randr.RotationReflectX == randr.RotationReflectX {
		ret = append(ret, randr.RotationReflectX)
	}
	if origin&randr.RotationReflectY == randr.RotationReflectY {
		ret = append(ret, randr.RotationReflectY)
	}
	if len(ret) == 3 {
		ret = append(ret, randr.RotationReflectX|randr.RotationReflectY)
	}
	return ret
}

func parseCrtcRotation(origin uint16) (rotation, reflect uint16) {
	rotation = origin & 0xf
	reflect = origin & 0xf0

	switch rotation {
	case 1, 2, 4, 8:
		break
	default:
		//Invalid rotation value
		rotation = 1
	}

	switch reflect {
	case 0, 16, 32, 48:
		break
	default:
		// Invalid reflect value
		reflect = 0
	}

	return
}

func formatRate(v float64) string {
	return strconv.FormatFloat(v, 'f', 2, 64)
}

func isDigit(b byte) bool {
	return '0' <= b && b <= '9'
}

func uint16SliceEqual(v1, v2 []uint16) bool {
	if len(v1) != len(v2) {
		return false
	}
	for i, e1 := range v1 {
		if e1 != v2[i] {
			return false
		}
	}
	return true
}

func objPathsEqual(v1, v2 []dbus.ObjectPath) bool {
	if len(v1) != len(v2) {
		return false
	}
	for i, e1 := range v1 {
		if e1 != v2[i] {
			return false
		}
	}
	return true
}

func outputSliceEqual(v1, v2 []randr.Output) bool {
	if len(v1) != len(v2) {
		return false
	}
	for i, e1 := range v1 {
		if e1 != v2[i] {
			return false
		}
	}
	return true
}

func outputSliceContains(outputs []randr.Output, output randr.Output) bool {
	for _, o := range outputs {
		if o == output {
			return true
		}
	}
	return false
}

func getMonitorsCommonSizes(monitors []*Monitor) []Size {
	var notUseBestMode bool
	count := make(map[Size]int)
	bestMode := monitors[0].BestMode
	for _, monitor := range monitors {
		if bestMode != monitor.BestMode {
			notUseBestMode = true
		}
		smm := getSizeModeMap(monitor.Modes)
		for size := range smm {
			count[size]++
		}
	}

	var commonSizes []Size
	if !notUseBestMode {
		return []Size{{bestMode.Width, bestMode.Height}}
	}

	for size, value := range count {
		if value == len(monitors) {
			commonSizes = append(commonSizes, size)
		}
	}
	return commonSizes
}

func getMaxAreaSize(sizes []Size) Size {
	if len(sizes) == 0 {
		return Size{}
	}
	maxS := sizes[0]
	for _, s := range sizes[1:] {
		if (int(maxS.width) * int(maxS.height)) < (int(s.width) * int(s.height)) {
			maxS = s
		}
	}
	return maxS
}

func parseEdid(edid []byte) (string, string) {
	if len(edid) < 16 {
		return "DEFAULT", ""
	}
	var brandInf = edid[8:12]
	var bInf = uint64(brandInf[0])<<8 + uint64(brandInf[1])
	var maInf []byte
	var k uint
	for k = 1; k <= 3; k++ {
		m := byte(((bInf >> (15 - 5*k)) & 31) + 'A' - 1)
		if m >= 'A' && m <= 'Z' {
			maInf = append(maInf, m)
		} else {
			return "DEFAULT", ""
		}
	}

	// 截取显示器型号信息
	if len(edid) < 128 {
		return string(maInf), ""
	}
	modelInf := edid[88:112]
	var moInf []byte
	var isHaveInf = false
	for _, m := range modelInf {
		if m >= '!' && m <= '~' {
			moInf = append(moInf, m)
			isHaveInf = true
		}
		if isHaveInf && (m < '!' || m > '~') { // 截取型号信息终止
			break
		}
	}
	if !isHaveInf { // 如果没有型号信息，则解析厂家内部小版本号作为类型信息
		for i := 2; i <= 3; i++ {
			strInf := []byte(strconv.Itoa(int(brandInf[i])))
			for j := 0; j < len(strInf); j++ {
				moInf = append(moInf, strInf[j])
			}
		}
	}
	return string(maInf), string(moInf)
}

// edidFingerprint 返回用于识别显示器的 EDID 指纹，与 getOutputUuid 中的哈希保持一致。
// 只有前 128 字节参与计算：既兼容既有配置，也避免扩展块差异改变已有 UUID。
func edidFingerprint(edid []byte) string {
	if len(edid) < 128 {
		return ""
	}
	id, _ := utils.SumStrMd5(string(edid[:128]))
	return id
}

func getOutputUuid(name, stdName string, edid []byte) string {
	id := edidFingerprint(edid)
	if id == "" {
		return name + "||v1"
	}

	if stdName != "" {
		name = "@" + stdName
	}

	return name + "|" + id + "|v1"
}

func getOutputUuidV0(name string, edid []byte) string {
	if len(edid) < 128 {
		return name
	}

	id, _ := utils.SumStrMd5(string(edid[:128]))
	if id == "" {
		return name
	}

	return name + id
}

func sortMonitorsByPrimaryAndId(monitors []*Monitor, primary *Monitor) {
	sort.Slice(monitors, func(i, j int) bool {
		if primary == nil {
			return monitors[i].ID < monitors[j].ID
		}
		if monitors[i].Name == primary.Name {
			return true
		} else if monitors[j].Name == primary.Name {
			return false
		}
		return monitors[i].ID < monitors[j].ID
	})
}

func getMinIdMonitor(monitors []*Monitor) *Monitor {
	if len(monitors) == 0 {
		return nil
	}

	minMonitor := monitors[0]
	for _, monitor := range monitors[1:] {
		if minMonitor.ID > monitor.ID {
			minMonitor = monitor
		}
	}
	return minMonitor
}

func jsonMarshal(v interface{}) string {
	data, _ := json.Marshal(v)
	return string(data)
}

func jsonUnmarshal(data string, ret interface{}) error {
	return json.Unmarshal([]byte(data), ret)
}

func needSwapWidthHeight(rotation uint16) bool {
	return rotation&randr.RotationRotate90 != 0 ||
		rotation&randr.RotationRotate270 != 0
}

func swapWidthHeightWithRotation(rotation uint16, pWidth, pHeight *uint16) {
	if needSwapWidthHeight(rotation) {
		*pWidth, *pHeight = *pHeight, *pWidth
	}
}

func swapWidthHeightWithRotationInt32(rotation uint16, pWidth, pHeight *int32) {
	if needSwapWidthHeight(rotation) {
		*pWidth, *pHeight = *pHeight, *pWidth
	}
}

func getConfigVersion(filename string) (string, error) {
	content, err := os.ReadFile(filename)
	if err != nil {
		return "", err
	}
	return string(bytes.TrimSpace(content)), nil
}

var (
	dmiBoardNameOnce    sync.Once
	dmiBoardNameValue   string
	dmiProductNameOnce  sync.Once
	dmiProductNameValue string
)

// getDmiBoardName 获取设备主板名称（DMI board_name）
func getDmiBoardName() string {
	const boardNamePath = "/sys/class/dmi/id/board_name"
	dmiBoardNameOnce.Do(func() {
		content, err := os.ReadFile(boardNamePath)
		if err != nil {
			logger.Warning("failed to read dmi board name:", err)
			return
		}
		dmiBoardNameValue = strings.TrimSpace(string(content))
	})
	return dmiBoardNameValue
}

// getDmiProductName 获取设备产品名称（DMI product_name）
func getDmiProductName() string {
	const productNamePath = "/sys/class/dmi/id/product_name"
	dmiProductNameOnce.Do(func() {
		content, err := os.ReadFile(productNamePath)
		if err != nil {
			logger.Warning("failed to read dmi product name:", err)
			return
		}
		dmiProductNameValue = strings.TrimSpace(string(content))
	})
	return dmiProductNameValue
}

func getComputeChassis() (string, error) {
	const chassisTypeFilePath = "/sys/class/dmi/id/chassis_type"
	systemBus, err := dbus.SystemBus()
	if err != nil {
		return "", err
	}
	hostnameObj := hostname1.NewHostname(systemBus)
	chassis, err := hostnameObj.Chassis().Get(0)
	if err != nil {
		return "", err
	}
	if chassis == "" || chassis == "desktop" {
		chassisNum, err := os.ReadFile(chassisTypeFilePath)
		if err != nil {
			logger.Warning(err)
			return "", err
		}
		switch string(bytes.TrimSpace(chassisNum)) {
		case "13":
			chassis = "all-in-one"
		}
	}
	return chassis, nil
}

func getGraphicsCardPciId() string {
	var pciId string
	subsystems := []string{"drm"}
	gudevClient := gudev.NewClient(subsystems)
	if gudevClient == nil {
		return ""
	}
	defer gudevClient.Unref()

	devices := gudevClient.QueryBySubsystem("drm")
	defer func() {
		for _, dev := range devices {
			dev.Unref()
		}
	}()

	for _, dev := range devices {
		name := dev.GetName()
		if strings.HasPrefix(name, "card") && strings.Contains(name, "-") {
			if dev.GetSysfsAttr("status") == "connected" {
				cardDevice := dev.GetParent()
				parentDevice := cardDevice.GetParent()
				pciId = parentDevice.GetProperty("PCI_ID")
				cardDevice.Unref()
				parentDevice.Unref()
				break
			}
		}
	}

	return pciId
}

func hasRate(rates []float64, rate float64) bool {
	for _, r := range rates {
		if math.Abs(r-rate) < 0.005 {
			return true
		}
	}

	return false
}

var regCardOutput = regexp.MustCompile(`^card\d+-.+`)

const sysDrmDir = "/sys/class/drm"

// drmConnector 是 /sys/class/drm 下一个已经报告 EDID 的 connector。
type drmConnector struct {
	// name 是 connector 名，例如 card1-DP-3 中的 DP-3。
	name string
	edid []byte
}

// listSysDrmConnectors 读取 dir 下所有 connector 的 EDID，目录参数便于测试。
//
// 每轮显示器刷新只调用一次：标准名的歧义判定依赖当前所有 connector 的状态，
// 不能跨轮缓存判定结论，否则同一拓扑在热插和 daemon 重启后会得到不同 UUID。
func listSysDrmConnectors(dir string) []drmConnector {
	// /sys/class/drm/card0-HDMI-A-1
	fileInfos, err := os.ReadDir(dir)
	if err != nil {
		logger.Warningf("read %s failed: %v", dir, err)
		return nil
	}

	var connectors []drmConnector
	for _, info := range fileInfos {
		name := info.Name()
		if !regCardOutput.MatchString(name) {
			continue
		}

		nameParts := strings.SplitN(name, "-", 2)
		if len(nameParts) != 2 || nameParts[1] == "" {
			continue
		}

		sysEdid, err := readSysDrmEdid(dir, name)
		if err != nil || len(sysEdid) == 0 {
			continue
		}
		connectors = append(connectors, drmConnector{name: nameParts[1], edid: sysEdid})
	}
	return connectors
}

// matchConnectorNames 返回 EDID 匹配的 connector 名，保持目录枚举顺序，
// 与旧实现“取第一个匹配项”的偏好一致。跨显卡的同名 connector 只保留一次：
// 它们对应的标准名相同，不应被当成两个不同的候选。
func matchConnectorNames(connectors []drmConnector, edid []byte) []string {
	var names []string
	seen := make(map[string]struct{})
	for _, connector := range connectors {
		if _, ok := seen[connector.name]; ok {
			continue
		}
		if !edidEqual(edid, connector.edid) {
			continue
		}
		seen[connector.name] = struct{}{}
		names = append(names, connector.name)
	}
	return names
}

func edidEqual(edid1, edid2 []byte) bool {
	// 比如 edid1  是从 x or wayland 获取的，
	// 而 edid2 是从 /sys/class/drm/XXX/edid 获取的。
	if len(edid1) == len(edid2) {
		return bytes.Equal(edid1, edid2)
	}
	if len(edid2) > 128 && len(edid1) == 128 {
		return bytes.Equal(edid1, edid2[:128])
	}
	return false
}

func readSysDrmEdid(dir, name string) ([]byte, error) {
	content, err := os.ReadFile(filepath.Join(dir, name, "edid"))
	return content, err
}
