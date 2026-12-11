// SPDX-FileCopyrightText: 2022 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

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

	type connectorTask struct {
		dirName string
		name    string
	}
	var tasks []connectorTask
	seen := make(map[string]struct{}, len(fileInfos))
	for _, info := range fileInfos {
		dirName := info.Name()
		if !regCardOutput.MatchString(dirName) {
			continue
		}

		nameParts := strings.SplitN(dirName, "-", 2)
		if len(nameParts) != 2 || nameParts[1] == "" {
			continue
		}

		key := filepath.Join(dir, dirName)
		seen[key] = struct{}{}
		sysDrmEdidKnown.Store(key, struct{}{})

		// 只探测物理已连接的 connector：未连接的端口读 edid 必然为空，
		// 却同样会触发一次内核 DDC 事务，白白拖慢每轮刷新。
		if !connectorConnected(dir, dirName) {
			// 断连后不能再沿用旧显示器的 EDID，否则重插新显示器时
			// 一旦读取超时会把 UUID 指向旧设备。
			forgetSysDrmEdid(key)
			continue
		}

		tasks = append(tasks, connectorTask{dirName: dirName, name: nameParts[1]})
	}
	forgetMissingSysDrmEdids(seen)
	if len(tasks) == 0 {
		return nil
	}

	// 并发读取：单个 connector 的 DDC 事务可能卡满超时，串行读取会让多个
	// 超时累加，而本函数在持有 mm.mu 时被调用。所有待探测 connector 同时
	// 开始，单轮总等待时间不会超过一次超时；结果按下标回填，保持目录枚举
	// 顺序和旧的候选偏好。
	results := make([]drmConnector, len(tasks))
	ok := make([]bool, len(tasks))
	jobs := make(chan int)
	var wg sync.WaitGroup
	for i := 0; i < len(tasks); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for index := range jobs {
				task := tasks[index]
				sysEdid, err := readSysDrmEdidTimeout(dir, task.dirName)
				if err != nil || len(sysEdid) == 0 {
					continue
				}
				results[index] = drmConnector{name: task.name, edid: sysEdid}
				ok[index] = true
			}
		}()
	}
	for index := range tasks {
		jobs <- index
	}
	close(jobs)
	wg.Wait()

	connectors := make([]drmConnector, 0, len(tasks))
	for index := range results {
		if ok[index] {
			connectors = append(connectors, results[index])
		}
	}
	return connectors
}

// connectorConnected 判断 connector 是否物理连接。
// status 为 unknown 时仍可能是可读的显示器（例如 DDC 链路尚未稳定），
// 不能按未连接处理，否则 UUID 会退化成 X 输出名、已保存布局丢失；
// 只有明确 disconnected 才跳过。没有 status 文件时返回 true，保持对
// 测试用伪目录的兼容。
func connectorConnected(dir, name string) bool {
	content, err := os.ReadFile(filepath.Join(dir, name, "status"))
	if err != nil {
		return true
	}
	return strings.TrimSpace(string(content)) != "disconnected"
}

const (
	// sysDrmEdidDefaultReadTimeout 是读取单个 connector EDID 的默认超时时间。
	sysDrmEdidDefaultReadTimeout = 800 * time.Millisecond
	// sysDrmEdidMaxAttempts 限制同一个 connector 因读取阻塞而遗留的后台
	// goroutine 数量。sysfs 的 read 无法取消，超过次数后只使用缓存。
	sysDrmEdidMaxAttempts = 2
	// sysDrmEdidDefaultRetryInterval 是读取超时后允许再次尝试的默认间隔。
	sysDrmEdidDefaultRetryInterval = 30 * time.Second
)

type sysDrmEdidReadResult struct {
	content []byte
	err     error
}

// sysDrmEdidReadState 记录单个 connector 的读取状态。inFlight 为 true 时
// 可能已超时但后台 read 仍未返回；timedOut 允许在冷却后做有界重试。
type sysDrmEdidReadState struct {
	mu          sync.Mutex
	inFlight    bool
	timedOut    bool
	attempt     int
	outstanding int
	generation  uint64
	started     time.Time
}

var (
	// sysDrmEdidStates 记录每个 connector 的读取状态，避免同一 connector
	// 上无限堆积阻塞的 goroutine。
	sysDrmEdidStates sync.Map
	// sysDrmEdidKnown 记录上一轮扫描到的 connector 路径，用于发现目录消失后
	// 清掉旧显示器的缓存。
	sysDrmEdidKnown sync.Map
	// sysDrmEdidCache 保存最近一次成功读取的 EDID。读取超时或仍在进行中
	// 时用它维持显示器身份，避免 UUID 漂移导致布局丢失。
	sysDrmEdidCache sync.Map
	// readSysDrmEdidFunc 便于测试注入读取器；生产环境就是 sysfs 读取。
	readSysDrmEdidFunc = readSysDrmEdid
	// 以下两个变量便于测试缩短等待；生产环境不要修改。
	sysDrmEdidTimeout       = sysDrmEdidDefaultReadTimeout
	sysDrmEdidRetryInterval = sysDrmEdidDefaultRetryInterval
)

var (
	errSysDrmEdidInFlight = errors.New("edid read still in flight")
	errSysDrmEdidTimeout  = errors.New("read edid timeout")
)

func getCachedSysDrmEdid(key string) []byte {
	content, ok := sysDrmEdidCache.Load(key)
	if !ok {
		return nil
	}
	return content.([]byte)
}

// forgetSysDrmEdid 在 connector 断连时丢弃缓存并递增 generation，
// 让断连前启动、断连后才返回的读取结果无法再写回缓存。
// outstanding 不能清零：已经卡在内核 read 里的 goroutine 仍然存在，
// 反复热插不能绕过 sysDrmEdidMaxAttempts 的限制。
func forgetSysDrmEdid(key string) {
	if value, ok := sysDrmEdidStates.Load(key); ok {
		state := value.(*sysDrmEdidReadState)
		state.mu.Lock()
		state.generation++
		state.inFlight = false
		state.timedOut = false
		state.attempt = 0
		state.started = time.Time{}
		state.mu.Unlock()
	}
	sysDrmEdidCache.Delete(key)
}

// forgetMissingSysDrmEdids 清理不在本轮目录列表里的 connector 缓存。
// 例如 connector 目录消失后又在同一路径接入另一台显示器。
func forgetMissingSysDrmEdids(seen map[string]struct{}) {
	sysDrmEdidKnown.Range(func(key, _ interface{}) bool {
		path := key.(string)
		if _, ok := seen[path]; !ok {
			forgetSysDrmEdid(path)
			sysDrmEdidKnown.Delete(key)
		}
		return true
	})
}

// readSysDrmEdidTimeout 读取 connector 的 EDID，带超时、缓存和有界重试。
//
// sysfs 的 edid 读取会触发内核 DDC 事务，慢速或异常设备（拼接器、DP MST、
// 待机显示器）可能阻塞很久。refreshMonitorsCache 在持有 mm.mu 时调用本函数，
// 而 apply 会先 GrabServer 再等 mm.mu，一旦阻塞就会把 X 卡死（登录卡住、
// 任务栏不出现、远程黑屏）。超时后返回缓存值（如果有），宁可让 UUID 退化
// 成 X 输出名或沿用上次身份，也不要卡住 X。
//
// sysfs read 无法取消，因此超时后后台 goroutine 可能仍在运行；这里限制每个
// connector 最多遗留 sysDrmEdidMaxAttempts 个读取，并在冷却后允许一次重试，
// 避免永久跳过该 connector，同时不会无限累积阻塞读。
func readSysDrmEdidTimeout(dir, name string) ([]byte, error) {
	key := filepath.Join(dir, name)
	stateValue, _ := sysDrmEdidStates.LoadOrStore(key, &sysDrmEdidReadState{})
	state := stateValue.(*sysDrmEdidReadState)

	state.mu.Lock()
	if state.inFlight {
		canRetry := state.timedOut &&
			state.attempt < sysDrmEdidMaxAttempts &&
			time.Since(state.started) >= sysDrmEdidRetryInterval
		if !canRetry {
			state.mu.Unlock()
			if cached := getCachedSysDrmEdid(key); len(cached) > 0 {
				return cached, nil
			}
			return nil, errSysDrmEdidInFlight
		}
	}
	// outstanding 跨断连保留，避免同一 connector 反复热插时无限启动
	// 卡在内核里的读取 goroutine。
	if state.outstanding >= sysDrmEdidMaxAttempts {
		state.mu.Unlock()
		if cached := getCachedSysDrmEdid(key); len(cached) > 0 {
			return cached, nil
		}
		return nil, errSysDrmEdidInFlight
	}
	state.attempt++
	attempt := state.attempt
	generation := state.generation
	state.inFlight = true
	state.timedOut = false
	state.started = time.Now()
	state.outstanding++
	state.mu.Unlock()

	ch := make(chan sysDrmEdidReadResult, 1)
	go func() {
		content, err := readSysDrmEdidFunc(dir, name)

		state.mu.Lock()
		if state.outstanding > 0 {
			state.outstanding--
		}
		if state.attempt == attempt && state.generation == generation {
			state.inFlight = false
			state.timedOut = false
			// 成功/失败都已结束，重置重试计数；否则多次成功读取后
			// attempt 会累积到上限，让后续超时无法再重试。
			state.attempt = 0
			if err == nil && len(content) > 0 {
				sysDrmEdidCache.Store(key, content)
			}
		}
		state.mu.Unlock()
		ch <- sysDrmEdidReadResult{content: content, err: err}
	}()

	timer := time.NewTimer(sysDrmEdidTimeout)
	defer timer.Stop()
	select {
	case result := <-ch:
		if result.err != nil || len(result.content) == 0 {
			if cached := getCachedSysDrmEdid(key); len(cached) > 0 {
				return cached, nil
			}
		}
		return result.content, result.err
	case <-timer.C:
		state.mu.Lock()
		if state.attempt == attempt && state.generation == generation {
			state.timedOut = true
		}
		state.mu.Unlock()

		if cached := getCachedSysDrmEdid(key); len(cached) > 0 {
			logger.Warningf("read %s edid timeout after %v, use cached edid", key, sysDrmEdidTimeout)
			return cached, nil
		}
		logger.Warningf("read %s edid timeout after %v, skip this connector", key, sysDrmEdidTimeout)
		return nil, errSysDrmEdidTimeout
	}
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
