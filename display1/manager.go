// SPDX-FileCopyrightText: 2022 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package display1

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	configManager "github.com/linuxdeepin/go-dbus-factory/org.desktopspec.ConfigManager"

	"github.com/davecgh/go-spew/spew"
	"github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/dde-api/dxinput"
	dxutil "github.com/linuxdeepin/dde-api/dxinput/utils"
	"github.com/linuxdeepin/dde-daemon/common/scale"
	"github.com/linuxdeepin/dde-daemon/display1/brightness"
	ambientbrightness1 "github.com/linuxdeepin/go-dbus-factory/session/org.deepin.dde.ambientbrightness1"
	xs "github.com/linuxdeepin/go-dbus-factory/session/org.deepin.dde.xsettings1"
	sysdisplay "github.com/linuxdeepin/go-dbus-factory/system/org.deepin.dde.display1"
	dgesture "github.com/linuxdeepin/go-dbus-factory/system/org.deepin.dde.gesture1"
	inputdevices "github.com/linuxdeepin/go-dbus-factory/system/org.deepin.dde.inputdevices1"
	syspower "github.com/linuxdeepin/go-dbus-factory/system/org.deepin.dde.power1"
	ofdbus "github.com/linuxdeepin/go-dbus-factory/system/org.freedesktop.dbus"
	login1 "github.com/linuxdeepin/go-dbus-factory/system/org.freedesktop.login1"
	timedate1 "github.com/linuxdeepin/go-dbus-factory/system/org.freedesktop.timedate1"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/log"
	"github.com/linuxdeepin/go-lib/xdg/basedir"
	x "github.com/linuxdeepin/go-x11-client"
	"github.com/linuxdeepin/go-x11-client/ext/randr"
	"golang.org/x/xerrors"
)

const (
	DisplayModeCustom uint8 = iota
	DisplayModeMirror
	DisplayModeExtend
	DisplayModeOnlyOne
	DisplayModeUnknown
)

// DisplayModeInvalid 无效的模式
const DisplayModeInvalid uint8 = 0

const (
	// 1：自动旋转；即未主动调用 SetRotation() 接口（由内部触发）发生的旋转操作，如根据重力传感器自动设定旋转方向
	RotationFinishModeAuto uint8 = iota + 1
	// 2：手动旋转；即主动调用 SetRotation() 接口完成旋转，如控制中心下拉框方式旋转屏幕
	RotationFinishModeManual
)

const (
	// "com.deepin.SensorProxy" 内核提供的服务
	sensorProxyInterface       = "com.deepin.SensorProxy"
	sensorProxyPath            = "/com/deepin/SensorProxy"
	sensorProxySignalName      = "RotationValueChanged"
	sensorProxySignal          = "com.deepin.SensorProxy.RotationValueChanged"
	sensorProxyGetScreenStatus = "com.deepin.SensorProxy.GetScreenStatus"
)

const (
	DSettingsAppID                       = "org.deepin.dde.daemon"
	DSettingsDisplayName                 = "org.deepin.Display"
	DSettingsKeyAutoColorTemperature     = "autoColorTemperature"
	DSettingsKeyDefaultTemperatureManual = "defaultTemperatureManual"
	DSettingsKeyCustomModeTime           = "customModeTime"
	DSettingKeyColorTemperatureModeOn    = "colorTemperatureModeOn"
	DSettingsKeyBrightnessSetter         = "brightnessSetter"
	DSettingsKeyDisplayMode              = "displayMode"
	DSettingsKeyBrightness               = "brightness"
	DSettingsKeyMapOutput                = "mapOutput"
	DSettingsKeyRateFilter               = "rateFilter"
	DSettingsKeyPrimary                  = "primary"
	DSettingsKeyCurrentCustomMode        = "currentCustomMode"
	DSettingsKeyBlacklist                = "blacklist"
	DSettingsKeyPriority                 = "priority"
	DSettingsKeyColorTemperatureMode     = "colorTemperatureMode"
	DSettingsKeyColorTemperatureManual   = "colorTemperatureManual"
	DSettingsKeyRotateScreenTimeDelay    = "rotateScreenTimeDelay"
	DSettingsKeyCustomDisplayMode        = "customDisplayMode"
	DSettingsAutoChangeScaleEnabled      = "autoChangeScaleEnabled"
	DSettingsKeyCanSetBrightnessDelay    = "can-set-brightness-delay-interval"

	// 应用显示配置时触发 KWin 黑屏,掩盖 CRTC 切换闪烁
	DSettingsKeyKWinBlackScreenOnApply      = "kwin-black-screen-on-apply"
	DSettingsKeyKWinBlackScreenOnApplyDelay = "kwin-black-screen-on-apply-delay"

	// 统一亮度过渡配置
	DSettingsKeyTransitionEnabled         = "transition-enabled"
	DSettingsKeyTransitionDuration        = "transition-duration"
	DSettingsKeyTransitionStepPercent     = "transition-step-percent"
	DSettingsKeyTransitionMinStepInterval = "transition-min-step-interval"

	// 背光曲线配置
	DSettingsKeyBackLightMaxBrightnessChooseBigConfig = "backLight-max-brightness-choose-big"
	DSettingsKeyBrightnessPercentage                  = "brightness-percentage"
	DSettingsKeyCustomBrightnessCurves                = "custom-brightness-curves"
	DSettingsKeyDefaultBrightnessCurve                = "default-brightness-curve"
	DSettingsKeyMaxBrightnessUnlimited                = "max-brightness-unlimited"

	customModeDelim              = "+"
	monitorsIdDelimiter          = ","
	defaultTemperatureMode       = ColorTemperatureModeNone
	defaultTemperatureManual     = 6500 // 默认色温.主要用于配置缺失、不开启色温、配置的值超出范围的默认值
	defaultRotateScreenTimeDelay = 500
	maxKWinBlackScreenDelayMs    = 60000

	touchscreenDialogCooldownSeconds = 5 // Seconds to wait for window manager ready
	cmdTouchscreenDialogBin          = "/usr/lib/deepin-daemon/dde-touchscreen-dialog"
)

const (
	priorityEDP = iota
	priorityDP
	priorityHDMI
	priorityDVI
	priorityVGA
	priorityOther
)

var (
	_monitorTypePriority = map[string]int{
		"edp":  priorityEDP,
		"dp":   priorityDP,
		"hdmi": priorityHDMI,
		"dvi":  priorityDVI,
		"vga":  priorityVGA,
	}
)

var (
	startBuildInScreenRotationMutex sync.Mutex
	rotationScreenValue             = map[string]uint16{
		"normal": randr.RotationRotate0,
		"left":   randr.RotationRotate270, // 屏幕重力旋转左转90
		"right":  randr.RotationRotate90,  // 屏幕重力旋转右转90
	}
)

type touchscreenMapValue struct {
	OutputName string
	Auto       bool
}

//go:generate dbusutil-gen -output display_dbusutil.go -import github.com/godbus/dbus/v5,github.com/linuxdeepin/go-x11-client,github.com/linuxdeepin/go-lib/strv -type Manager,Monitor manager.go monitor.go
//go:generate dbusutil-gen em -type Manager,Monitor

type Manager struct {
	service        *dbusutil.Service
	sysBus         *dbus.Conn
	sysSigLoop     *dbusutil.SignalLoop
	sessionSigLoop *dbusutil.SignalLoop
	// 系统级 dbus-daemon 服务
	dbusDaemon   ofdbus.DBus
	sensorProxy  dbus.BusObject
	inputDevices inputdevices.InputDevices
	// 系统级 display 服务
	sysDisplay sysdisplay.Display
	xConn      *x.Conn
	PropsMu    sync.RWMutex
	sysConfig  SysRootConfig
	userConfig UserConfig
	userCfgMu  sync.Mutex

	recommendScaleFactor     float64
	builtinMonitor           *Monitor
	builtinMonitorMu         sync.Mutex
	candidateBuiltinMonitors []*Monitor // 候补的

	lidScaleMu      sync.Mutex
	lidScalePending bool

	monitorMap     map[uint32]*Monitor
	monitorMapMu   sync.Mutex
	mm             monitorManager
	debugOpts      debugOptions
	redshiftRunner *redshiftRunner

	sessionActive      bool
	sessionActiveMu    sync.RWMutex
	pendingApplyConfig bool
	newSysCfg          *SysRootConfig
	cursorShowed       bool

	// dconfig com.deepin.Display
	displayConfigMgr         configManager.Manager
	monitorsId               monitorsId
	monitorsIdMu             sync.Mutex
	hasBuiltinMonitor        bool
	rotateScreenTimeDelay    int32
	setFillModeMu            sync.Mutex
	delayApplyTimer          *time.Timer
	delayApplyOptions        applyOptions
	prevCurrentNumMonitors   int
	prevNumMonitors          int
	prevNumMonitorsUpdatedAt time.Time
	delaySwitchMode          *delaySwitchMode
	applyMu                  sync.Mutex
	applySaveMu              sync.Mutex
	inApply                  bool
	futureConfig             monitorsFutureConfig

	kwinBlackScreenOnApplyMu      sync.RWMutex
	kwinBlackScreenOnApply        bool
	kwinBlackScreenOnApplyDelayMs uint32

	// dbusutil-gen: equal=objPathsEqual
	Monitors []dbus.ObjectPath
	// dbusutil-gen: equal=nil
	CustomIdList        []string
	HasChanged          bool
	DisplayMode         byte
	ConcatScreenEnabled bool
	// dbusutil-gen: equal=nil
	Brightness          map[string]float64
	CanSetBrightnessMap map[string]bool
	brightnessMapMu     sync.RWMutex
	brightnessWriteMu   sync.Mutex
	brightnessScale     float64 // 节能模式亮度缩放系数，1.0=不缩放；由 Power1 派生，不持久化
	brightnessScaleMu   sync.RWMutex
	// dbusutil-gen: equal=nil
	Touchscreens dxTouchscreens
	// dbusutil-gen: equal=nil
	TouchscreensV2 dxTouchscreens
	// dbusutil-gen: equal=nil
	TouchMap       map[string]string
	touchscreenMap map[string]touchscreenMapValue
	// touch.uuid -> touchScreenDialog cmd
	touchScreenDialogMap        map[string]*exec.Cmd
	touchScreenDialogMutex      sync.RWMutex
	touchScreenDialogDelayTimer *time.Timer
	touchScreenDialogReady      bool

	CurrentCustomId        string
	Primary                string
	PrimaryRect            x.Rectangle
	ScreenWidth            uint16
	ScreenHeight           uint16
	MaxBacklightBrightness uint32

	// 背光曲线相关属性
	CurveMaxScale          int32 `prop:"access:r"`
	MaxBrightnessUnlimited bool  `prop:"access:rw"`

	// TODO 删除下面 2 个色温相关字段
	// 存在gsetting中的色温模式
	gsColorTemperatureMode int32
	// 存在gsetting中的色温值
	gsColorTemperatureManual    int32
	dsgCanSetBrightnessInterval int32

	// 不支持调节色温的显卡型号
	unsupportGammaDrmList []string
	gammaSupportUpdates   chan struct{}
	gammaSupportCtx       context.Context
	gammaSupportCancel    context.CancelFunc

	customColorTempTimer    *time.Timer
	customColorTempFlag     bool
	ColorTemperatureEnabled bool `prop:"access:rw"`
	SupportColorTemperature bool
	// 用户设置的模式，用于使能开关时恢复设置
	colorTemperatureModeOn int32
	ColorTemperatureMode   int32
	// adjust color temperature by manual adjustment
	ColorTemperatureManual    int32
	CustomColorTempTimePeriod string

	xsManager xs.XSettings

	isVM bool

	// 自动亮度相关属性
	AutoBrightnessEnabled   bool `prop:"access:rw"`
	AutoBrightnessSupported bool `prop:"access:r"`

	// 自动亮度管理器
	autoBrightnessManager *AutoBrightnessManager

	// 缓存 system Power1 客户端，用于监听节能属性
	sysPower syspower.Power

	dsAutoChangeScaleEnabled bool

	// 背光曲线相关配置
	dsgBrightnessPercentage int32
	chooseBigProductNames   []string
}

type monitorSizeInfo struct {
	width, height     uint16
	mmWidth, mmHeight uint32
}

var _ monitorManagerHooks = (*Manager)(nil)
var _timeZone string
var _dsConfigManager configManager.Manager
var _dsDefaultTemperatureManual int32 // 开启色温时，手动调节色温的默认值

func newManager(service *dbusutil.Service) *Manager {
	isVM, _ := isInVM()
	gammaSupportCtx, gammaSupportCancel := context.WithCancel(context.Background())
	m := &Manager{
		service:             service,
		monitorMap:          make(map[uint32]*Monitor),
		Brightness:          make(map[string]float64),
		CanSetBrightnessMap: make(map[string]bool),
		brightnessScale:     1.0,
		redshiftRunner:      newRedshiftRunner(),
		unsupportGammaDrmList: []string{
			"Loongson",
		},
		gammaSupportUpdates:     make(chan struct{}, 1),
		gammaSupportCtx:         gammaSupportCtx,
		gammaSupportCancel:      gammaSupportCancel,
		isVM:                    isVM,
		dsgBrightnessPercentage: 100,
	}
	if !_greeterMode {
		m.xsManager = xs.NewXSettings(m.service.Conn())
	}
	m.redshiftRunner.cb = func(value int) {
		m.setColorTempOneShot()
	}

	chassis, err := getComputeChassis()
	if err != nil {
		logger.Warning(err)
	}
	if chassis == "laptop" || chassis == "all-in-one" {
		m.hasBuiltinMonitor = true
	}

	m.ColorTemperatureMode = defaultTemperatureMode

	m.xConn = _xConn

	screen := m.xConn.GetDefaultScreen()
	m.ScreenWidth = screen.WidthInPixels
	m.ScreenHeight = screen.HeightInPixels

	sessionSigLoop := dbusutil.NewSignalLoop(m.service.Conn(), 10)
	m.sessionSigLoop = sessionSigLoop
	sessionSigLoop.Start()

	if _useWayland {
		logger.Warning("display unsupport wayland")
		return m
	} else {
		m.mm = newXMonitorManager(m.xConn, _hasRandr1d2)
	}

	m.mm.setHooks(m)

	m.setPropMaxBacklightBrightness(uint32(brightness.GetMaxBacklightBrightness()))

	m.sysBus, err = dbus.SystemBus()
	if err != nil {
		logger.Warning(err)
	}

	sysSigLoop := dbusutil.NewSignalLoop(m.sysBus, 10)
	m.sysSigLoop = sysSigLoop
	sysSigLoop.Start()

	m.initDConfig(m.sysBus)

	m.dbusDaemon = ofdbus.NewDBus(m.sysBus)
	m.dbusDaemon.InitSignalExt(sysSigLoop, true)

	m.inputDevices = inputdevices.NewInputDevices(m.sysBus)
	m.inputDevices.InitSignalExt(sysSigLoop, true)

	m.sysDisplay = sysdisplay.NewDisplay(m.sysBus)
	td := timedate1.NewTimedate(m.sysBus)
	_timeZone, err = td.Timezone().Get(0)
	if err != nil {
		logger.Warning(err)
		_timeZone = "Asia/Beijing"
	}
	go func() {
		m.listenTimezone()
	}()

	loginManager := login1.NewManager(m.sysBus)
	loginManager.InitSignalExt(sysSigLoop, true)
	/* 当系统从待机或者休眠状态唤醒时，需要重新获取当前屏幕的状态 */
	_, err = loginManager.ConnectPrepareForSleep(func(isSleep bool) {
		if isSleep {
			m.holdAutoBrightness()
		} else {
			logger.Info("system Wakeup, need reacquire screen status", isSleep)
			m.initScreenRotation()

			logger.Info("Cancel wm blackscreen effect")
			cmd := exec.Command("dbus-send", "--print-reply", "--dest=org.kde.KWin", "/BlackScreen", "org.kde.kwin.BlackScreen.setActive", "boolean:false")
			error := cmd.Run()
			if error != nil {
				logger.Warning("Cancel wm blackscreen failed", error)
			}
			m.resumeAutoBrightness()
		}
	})

	if err != nil {
		logger.Warning("failed to connect signal PrepareForSleep:", err)
	}

	userPath, err := loginManager.GetUser(0, uint32(os.Getuid()))
	if err != nil {
		logger.Warning(err)
		return m
	}

	userDBus, err := login1.NewUser(m.sysBus, userPath)
	if err != nil {
		logger.Warningf("new user failed: %v", err)
		return m
	}

	sessionPath, err := userDBus.Display().Get(0)
	if err != nil {
		logger.Warningf("fail to get display session info: %v", err)
		return m
	}

	logger.Debug("self session path:", sessionPath)
	selfSession, err := login1.NewSession(m.sysBus, sessionPath.Path)
	if err != nil {
		logger.Warning(err)
		return m
	}

	selfSession.InitSignalExt(sysSigLoop, true)
	err = selfSession.Active().ConnectChanged(func(hasValue, active bool) {
		if !hasValue {
			return
		}
		logger.Debug("session active changed", active)

		if !active {
			m.setSessionActive(false)
			m.holdAutoBrightness()
			return
		}
		if m.syncLidState() {
			m.updateMonitorsId(nil)
		}
		// Publish the queued system configuration before any deferred output
		// change is allowed to apply a layout in the foreground session.
		newSysConfig := m.newSysCfg
		if newSysConfig != nil {
			m.handleSysConfigUpdated(newSysConfig)
			m.newSysCfg = nil
		}
		pendingApply := m.setSessionActive(true)
		m.resumeAutoBrightness()
		if pendingApply || (newSysConfig == nil && m.needsDisplayModeRestore(m.configuredDisplayMode())) {
			go m.delayApplyConfig()
		}

		m.handleTouchscreenChanged()
		m.showTouchscreenDialogs()

		// 监听用户的session Active属性改变信号，当切换到当前已经登录的用户时
		// 需要从内核重新获取当前屏幕的状态，将锁屏界面旋转到对应方向
		if m.builtinMonitor != nil {
			m.initScreenRotation()
		}
	})
	if err != nil {
		logger.Warningf("prop active ConnectChanged failed! %v", err)
	}

	m.sessionActiveMu.Lock()
	m.sessionActive, err = selfSession.Active().Get(0)
	m.sessionActiveMu.Unlock()
	if err != nil {
		logger.Warning(err)
	}

	return m
}

func (m *Manager) makeDConfigManager(bus *dbus.Conn, dsManager configManager.ConfigManager, appID string, id string) (configManager.Manager, error) {
	if bus == nil {
		return nil, errors.New("bus cannot be nil")
	}
	if dsManager == nil {
		return nil, errors.New("dsManager cannot be nil")
	}
	if appID == "" || id == "" {
		return nil, errors.New("appID and id cannot be empty")
	}

	dsPath, err := dsManager.AcquireManager(0, appID, id, "")
	if err != nil {
		logger.Warning(err)
		return nil, err
	}

	mgr, err := configManager.NewManager(bus, dsPath)
	if err != nil {
		logger.Warning(err)
		return nil, err
	}

	return mgr, nil
}

func (m *Manager) initDConfig(sysBus *dbus.Conn) {
	ds := configManager.NewConfigManager(sysBus)

	var err error
	m.displayConfigMgr, err = m.makeDConfigManager(sysBus, ds, DSettingsAppID, DSettingsDisplayName)
	if err != nil {
		logger.Warning("Failed to create display config manager:", err)
		return
	}

	// Initialize color temperature related configs first for compatibility
	_dsConfigManager = m.displayConfigMgr

	// Load initial values
	m.loadInitialConfigValues()

	// Setup change listeners
	m.displayConfigMgr.InitSignalExt(m.sysSigLoop, true)
	_, err = m.displayConfigMgr.ConnectValueChanged(func(key string) {
		switch key {
		case DSettingsKeyCustomModeTime:
			m.getCustomTemperatureTime()
		case DSettingKeyColorTemperatureModeOn:
			m.getColorTemperatureModeOn()
		case DSettingsKeyCurrentCustomMode:
			m.getCurrentCustomId()
		case DSettingsKeyRotateScreenTimeDelay:
			m.getRotateScreenTimeDelay()
		case DSettingsKeyKWinBlackScreenOnApply:
			m.getKWinBlackScreenOnApply()
		case DSettingsKeyKWinBlackScreenOnApplyDelay:
			m.getKWinBlackScreenOnApplyDelay()
		case DSettingsAutoChangeScaleEnabled:
			m.getAutoChangeScaleEnabled()
		case DSettingsKeyCanSetBrightnessDelay:
			m.getBrightnessDelaySet()
		case DSettingsKeyBrightnessPercentage:
			m.getDsgBrightnessPercentage()
		case DSettingsKeyCustomBrightnessCurves:
			m.getCustomBrightnessCurves()
		case DSettingsKeyDefaultBrightnessCurve:
			m.getDefaultBrightnessCurve()
		case DSettingsKeyMaxBrightnessUnlimited:
			m.getMaxBrightnessUnlimited()
		case DSettingsKeyBackLightMaxBrightnessChooseBigConfig:
			m.getBackLightMaxBrightnessChooseBigConfig()
			m.refreshMaxBacklightBrightness()
		default:
			break
		}
	})
	if err != nil {
		logger.Warning(err)
	}
}

func (m *Manager) loadInitialConfigValues() {
	m.getDefaultTemperatureManual()
	m.getCustomTemperatureTime()
	m.getColorTemperatureModeOn()
	m.getCurrentCustomId()
	m.getRotateScreenTimeDelay()
	m.getBrightnessDelaySet()
	m.getKWinBlackScreenOnApply()
	m.getKWinBlackScreenOnApplyDelay()
	// ColorTemperatureManual will be loaded from user config via applyColorTempConfig()
	m.getAutoChangeScaleEnabled()
	m.initBacklightCurve()
}

func (m *Manager) getDefaultTemperatureManual() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyDefaultTemperatureManual)
	if err != nil {
		logger.Warning(err)
		return
	}
	switch vv := v.Value().(type) {
	case float64:
		_dsDefaultTemperatureManual = int32(vv)
	case int64:
		_dsDefaultTemperatureManual = int32(vv)
	default:
		logger.Warning("type is wrong!")
	}
	logger.Info("Default temperature manual:", _dsDefaultTemperatureManual)
	m.ColorTemperatureManual = _dsDefaultTemperatureManual

}

func (m *Manager) getCustomTemperatureTime() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyCustomModeTime)
	if err != nil {
		logger.Warning(err)
		return
	}
	m.CustomColorTempTimePeriod = v.Value().(string)
	logger.Info("Custom Mode Time:", m.CustomColorTempTimePeriod)
}

func (m *Manager) getColorTemperatureModeOn() {
	v, err := m.displayConfigMgr.Value(0, DSettingKeyColorTemperatureModeOn)
	if err != nil {
		logger.Warning(err)
		return
	}
	m.colorTemperatureModeOn = int32(v.Value().(int64))
	logger.Info("Custom Mode on:", m.colorTemperatureModeOn)
}

func (m *Manager) getCurrentCustomId() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyCurrentCustomMode)
	if err != nil {
		logger.Warning(err)
		return
	}
	m.CurrentCustomId = v.Value().(string)
	logger.Info("Current Custom Id:", m.CurrentCustomId)
}

func (m *Manager) getRotateScreenTimeDelay() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyRotateScreenTimeDelay)
	if err != nil {
		logger.Warning(err)
		return
	}
	m.rotateScreenTimeDelay = int32(v.Value().(int64))
	logger.Info("Rotate Screen Time Delay:", m.rotateScreenTimeDelay)
}

func (m *Manager) getKWinBlackScreenOnApply() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyKWinBlackScreenOnApply)
	if err != nil {
		logger.Warning(err)
		return
	}
	enabled, ok := v.Value().(bool)
	if !ok {
		logger.Warning("kwin-black-screen-on-apply is not bool type")
		return
	}
	m.setKWinBlackScreenOnApply(enabled)
	logger.Info("KWin black screen on apply:", enabled)
}

func (m *Manager) getKWinBlackScreenOnApplyDelay() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyKWinBlackScreenOnApplyDelay)
	if err != nil {
		logger.Warning(err)
		return
	}
	delayMs, ok := parseKWinBlackScreenDelay(v.Value())
	if !ok {
		return
	}
	m.setKWinBlackScreenOnApplyDelay(uint32(delayMs))
	logger.Info("KWin black screen on apply delay:", delayMs)
}

func parseKWinBlackScreenDelay(value interface{}) (int64, bool) {
	var delayMs int64
	switch value := value.(type) {
	case float64:
		if math.IsNaN(value) || math.IsInf(value, 0) || math.Trunc(value) != value {
			logger.Warning("kwin-black-screen-on-apply-delay is not a valid number:", value)
			return 0, false
		}
		delayMs = int64(value)
	case int64:
		delayMs = value
	default:
		logger.Warning("kwin-black-screen-on-apply-delay is not a number")
		return 0, false
	}
	if delayMs < 0 || delayMs > int64(maxKWinBlackScreenDelayMs) {
		logger.Warning("kwin-black-screen-on-apply-delay is out of range:", delayMs)
		return 0, false
	}
	return delayMs, true
}

func (m *Manager) getDisplayMode() uint8 {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyDisplayMode)
	if err != nil {
		logger.Warning(err)
		return 2 // default extend mode
	}
	return uint8(v.Value().(int64))
}

func (m *Manager) getColorTemperatureMode() int32 {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyColorTemperatureMode)
	if err != nil {
		logger.Warning(err)
		return 0 // default normal mode
	}
	return int32(v.Value().(int64))
}

func (m *Manager) getColorTemperatureManual() int32 {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyColorTemperatureManual)
	if err != nil {
		logger.Warning(err)
		return 0 // default normal mode
	}
	return int32(v.Value().(int64))
}

func (m *Manager) getMapOutput() string {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyMapOutput)
	if err != nil {
		logger.Warning(err)
		return ""
	}
	return v.Value().(string)
}

func (m *Manager) setMapOutput(value string) error {
	return m.displayConfigMgr.SetValue(0, DSettingsKeyMapOutput, dbus.MakeVariant(value))
}

func (m *Manager) getRateFilter() string {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyRateFilter)
	if err != nil {
		logger.Warning(err)
		return ""
	}
	return v.Value().(string)
}

func (m *Manager) getBrightness() string {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyBrightness)
	if err != nil {
		logger.Warning(err)
		return ""
	}
	return v.Value().(string)
}

func (m *Manager) getAutoChangeScaleEnabled() {
	v, err := m.displayConfigMgr.Value(0, DSettingsAutoChangeScaleEnabled)
	if err != nil {
		logger.Warning(err)
		return
	}
	enabled, ok := v.Value().(bool)
	if !ok {
		logger.Warning("autoChangeScaleEnabled configuration is not a bool")
		return
	}
	m.dsAutoChangeScaleEnabled = enabled
	logger.Info("auto change scale enabled:", m.dsAutoChangeScaleEnabled)
}

func (m *Manager) getBrightnessDelaySet() {
	v, err := m.displayConfigMgr.Value(0, DSettingsKeyCanSetBrightnessDelay)
	if err != nil {
		logger.Warning(err)
		return
	}
	switch vType := v.Value().(type) {
	case float64:
		m.dsgCanSetBrightnessInterval = int32(vType)
	case int64:
		m.dsgCanSetBrightnessInterval = int32(vType)
	default:
		logger.Warning("type is wrong!")
		m.dsgCanSetBrightnessInterval = 0
	}

	logger.Info("Get Can Set Brightness Delay Interval: ", m.dsgCanSetBrightnessInterval)
}

// 初始化系统级 display 服务的信号处理
func (m *Manager) initSysDisplay() {
	m.sysDisplay.InitSignalExt(m.sysSigLoop, true)
	_, err := m.sysDisplay.ConnectConfigUpdated(func(updateAt string) {
		logger.Debug("sys display ConfigUpdated", updateAt)
		if updateAt == m.sysConfig.UpdateAt {
			return
		}

		newSysConfig, err := m.getSysConfig()
		if err != nil {
			// 获取出错，忽略这一次更新信号
			logger.Warning("getSysConfig err:", err)
			return
		}
		if logger.GetLogLevel() == log.LevelDebug {
			logger.Debug("get new sysConfig:", spew.Sdump(newSysConfig))
		}

		m.sessionActiveMu.RLock()
		sessionActive := m.sessionActive
		m.sessionActiveMu.RUnlock()
		if !sessionActive {
			m.newSysCfg = newSysConfig
			return
		}

		m.handleSysConfigUpdated(newSysConfig)
	})
	if err != nil {
		logger.Warning(err)
	}
	go func() {
		supported := m.detectDrmSupportGamma()
		if m.gammaSupportCtx.Err() != nil {
			return
		}
		if supported {
			logger.Debug("setColorTempModeReal")
			m.setColorTempModeReal(ColorTemperatureModeNone)
		}
		m.updateGammaSupport(supported)
		m.watchGammaSupport(m.detectDrmSupportGamma)
	}()
}

// 处理系统级别的配置更新
func (m *Manager) handleSysConfigUpdated(newSysConfig *SysRootConfig) {
	logger.Debug("handleSysConfigUpdated")
	setCfg := func() {
		m.sysConfig.copyFrom(newSysConfig)
	}

	currentCfg := &m.sysConfig.Config
	newCfg := &newSysConfig.Config
	cfgEq := reflect.DeepEqual(currentCfg, newCfg)
	if cfgEq {
		// 具体配置没有任何改变
		logger.Debug("cfg eq")
		setCfg()
		if m.needsDisplayModeRestore(newCfg.DisplayMode) {
			go m.restoreDisplayMode()
		}
		return
	}

	monitorMap := m.cloneMonitorMap()
	monitors := getConnectedMonitors(monitorMap)
	newCfg.updateUuid(monitors)

	fillModesEq := reflect.DeepEqual(currentCfg.FillModes, newCfg.FillModes)
	displayModeEq := currentCfg.DisplayMode == newCfg.DisplayMode
	single := len(monitors) == 1
	monitorsId := monitors.getMonitorsId()
	currentMonitorCfgs := currentCfg.getMonitorConfigs(monitorsId, currentCfg.DisplayMode, single)
	currentMonitorCfgs.sort()
	newMonitorCfgs := newCfg.getMonitorConfigs(monitorsId, currentCfg.DisplayMode, single)
	newMonitorCfgs.sort()
	monitorCfgsEq := reflect.DeepEqual(currentMonitorCfgs, newMonitorCfgs)
	logger.Debugf("fillModeEq: %v, displayModeEq: %v,  monitorCfgsEq: %v, monitorsId: %v, single: %v",
		fillModesEq, displayModeEq, monitorCfgsEq, monitorsId, single)
	if logger.GetLogLevel() == log.LevelDebug {
		logger.Debugf("currentMonitorCfgs: %s", spew.Sdump(currentMonitorCfgs))
		logger.Debugf("newMonitorCfgs: %s", spew.Sdump(newMonitorCfgs))
	}

	setCfg()

	if !displayModeEq || m.needsDisplayModeRestore(newCfg.DisplayMode) {
		logger.Debug("restore configured display mode")
		go m.restoreDisplayMode()
		return
	}

	// 以下都是 displayMode 没变

	doApply := false
	if !monitorCfgsEq {
		if currentMonitorCfgs.onlyBrNotEq(newMonitorCfgs) {
			// 仅亮度改变
			logger.Debug("monitorCfgs not eq, but only brightness changed")
			go func() {
				for _, config := range newMonitorCfgs {
					if config.Enabled {
						// 如果开启了自动亮度且当前处理的是内置显示器，则跳过应用旧的手动亮度
						builtin := m.getBuiltinMonitor()
						if builtin != nil && builtin.Name == config.Name && m.AutoBrightnessEnabled && m.autoBrightnessManager != nil {
							logger.Debugf("Auto brightness enabled, skip manual brightness setup for %s and apply current recommendation", config.Name)
							m.autoBrightnessManager.applyRecommendedBrightness()
							continue
						}

						// 配置中保存的即屏幕实际显示值，直接恢复
						err := m.setBrightness(config.Name, config.Brightness)
						if err != nil {
							logger.Warning(err)
						}
					}
				}
				m.syncPropBrightness()
			}()
		} else {
			// 不光是亮度改变，还有其他屏幕配置，比如位置pos，分辨率等改变。
			logger.Debug("monitor configs changed")
			doApply = true
			go func() {
				err := m.applySysMonitorConfigs(newCfg.DisplayMode, monitorsId, monitorMap, newMonitorCfgs, nil)
				if err != nil {
					logger.Warning(err)
					return
				}
			}()
		}
	}

	if !fillModesEq {
		// fillModes 改变了
		if !doApply {
			// applySysMonitorConfigs 会在内部设置 fillMode
			logger.Debug("fillModes changed, set fill mode for monitors")
			monitors := m.getConnectedMonitors()
			var primaryScreenFillMode = fillModeDefault
			for _, config := range newMonitorCfgs {
				if config.Primary {
					primaryScreenFillMode = newCfg.FillModes[monitors.GetByName(config.Name).generateFillModeKey()]
					break
				}
			}

			go func() {
				// 设置 fillModes
				for _, monitor := range monitors {
					var monitorFillMode = fillModeDefault
					if newCfg.DisplayMode == DisplayModeMirror {
						monitorFillMode = primaryScreenFillMode
					} else {
						monitorFillMode = newCfg.FillModes[monitor.generateFillModeKey()]
					}

					err := m.mm.setMonitorFillMode(monitor, monitorFillMode)
					if err != nil {
						logger.Warning("set monitor fill mode failed:", monitor, err)
					}
				}
			}()
		}
	}
}

// initBuiltinMonitor 初始化内置显示器。
func (m *Manager) initBuiltinMonitor() {
	if !m.hasBuiltinMonitor {
		return
	}
	// 从系统级配置中获取内置显示器名称
	builtinMonitorName := m.sysConfig.Config.Cache.BuiltinMonitor

	monitors := m.getConnectedMonitors()
	if builtinMonitorName != "" {
		for _, monitor := range monitors {
			if monitor.Name == builtinMonitorName {
				m.builtinMonitor = monitor
			}
		}
	}

	// 从配置文件获取的内置显示器还存在，信任配置文件，可以返回了
	if m.builtinMonitor != nil {
		return
	}
	builtinMonitorName = ""

	var rest []*Monitor
	for _, monitor := range monitors {
		name := strings.ToLower(monitor.Name)
		if strings.HasPrefix(name, "vga") {
			// 忽略 vga 开头的
		} else if strings.HasPrefix(name, "edp") {
			// 如果是 edp 开头，直接成为 builtinMonitor
			rest = []*Monitor{monitor}
			break
		} else {
			rest = append(rest, monitor)
		}
	}

	if len(rest) == 1 {
		m.builtinMonitor = rest[0]
		builtinMonitorName = m.builtinMonitor.Name
	} else if len(rest) > 1 {
		// 选择 id 最小的显示器作为内置显示器，这个结果不太准确，但却无可奈何。
		// 不保存 builtinMonitor 到配置文件中，由于 builtinMonitorName 为空，就会清空配置文件。
		m.builtinMonitor = getMinIdMonitor(rest)
		// 把剩余显示器列表 rest 设置到候选内置显示器列表。
		m.candidateBuiltinMonitors = rest
	}

	// 保存内置显示器配置文件
	err := m.saveBuiltinMonitorConfig(builtinMonitorName)
	if err != nil {
		logger.Warning("failed to save builtin monitor config:", err)
	}
}

// updateBuiltinMonitorOnDisconnected 在发现显示器断开连接时，更新内置显示器，因为断开的不可能是内置显示器。
// 参数 id 是断开的显示器的 id。
func (m *Manager) updateBuiltinMonitorOnDisconnected(id uint32) {
	m.builtinMonitorMu.Lock()
	defer m.builtinMonitorMu.Unlock()

	if len(m.candidateBuiltinMonitors) < 2 {
		return
	}
	m.candidateBuiltinMonitors = monitorsRemove(m.candidateBuiltinMonitors, id)
	if len(m.candidateBuiltinMonitors) == 1 {
		// 当只剩下一个候补时能自动成为真的 builtin monitor
		m.builtinMonitor = m.candidateBuiltinMonitors[0]
		m.candidateBuiltinMonitors = nil
		// 保存内置显示器配置文件
		err := m.saveBuiltinMonitorConfig(m.builtinMonitor.Name)
		if err != nil {
			logger.Warning("failed to save builtin monitor config:", err)
		}
	}
}

// monitorsRemove 删除 monitors 列表中显示器 id 为参数 id 的显示器，返回新列表
func monitorsRemove(monitors []*Monitor, id uint32) []*Monitor {
	var result []*Monitor
	for _, m := range monitors {
		if m.ID != id {
			result = append(result, m)
		}
	}
	return result
}

func (m *Manager) buildConfigForSingle(monitor *Monitor) SysMonitorConfigs {
	if !m.lidDisplayResetPending() {
		if cfg := m.getLidClosedSingleConfig(monitor); cfg != nil {
			return SysMonitorConfigs{cfg}
		}
	}
	cfg := monitor.toBasicSysConfig()
	cfg.Enabled = true
	cfg.Primary = true
	mode := monitor.BestMode
	cfg.Width = mode.Width
	cfg.Height = mode.Height
	cfg.RefreshRate = mode.Rate
	// cfg.X = 0
	// cfg.Y = 0
	cfg.Brightness = 1
	cfg.Rotation = randr.RotationRotate0
	//cfg.Reflect = 0
	return SysMonitorConfigs{cfg}
}

func (m *Manager) getLidClosedSingleConfig(monitor *Monitor) *SysMonitorConfig {
	builtin := m.getBuiltinMonitor()
	if builtin == nil || builtin.ID == monitor.ID {
		return nil
	}
	builtin.PropsMu.RLock()
	closed := builtin.lidClosed
	builtin.PropsMu.RUnlock()
	if !closed {
		return nil
	}

	var physicalMonitors Monitors
	for _, item := range m.cloneMonitorMap() {
		if item.realConnected {
			physicalMonitors = append(physicalMonitors, item)
		}
	}
	screenCfg := m.getSysScreenConfig(physicalMonitors.getMonitorsId())
	m.sysConfig.mu.Lock()
	mode := m.sysConfig.Config.DisplayMode
	m.sysConfig.mu.Unlock()
	cfg := screenCfg.getMonitorConfigs(mode, screenCfg.OnlyOneUuid).getByUuid(monitor.uuid)
	if cfg == nil || !cfg.Enabled {
		return nil
	}

	width, height := cfg.Width, cfg.Height
	swapWidthHeightWithRotation(cfg.Rotation, &width, &height)
	selected := monitor.selectMode(width, height, cfg.RefreshRate)
	if selected.isZero() {
		return nil
	}
	width, height = selected.Width, selected.Height
	swapWidthHeightWithRotation(cfg.Rotation, &width, &height)
	cfg.Width, cfg.Height, cfg.RefreshRate = width, height, selected.Rate
	cfg.Name, cfg.X, cfg.Y, cfg.Primary = monitor.Name, 0, 0, true
	return cfg
}

func (m *Manager) applyDisplayConfig(mode byte, monitorsId monitorsId, monitorMap map[uint32]*Monitor, setColorTemp bool, options applyOptions) error {
	if monitorsId.v1 == "" {
		return errors.New("monitorsId is empty")
	}
	// X 环境下，如果 randr 版本低于 1.2 时，不做操作
	if !_useWayland && !_hasRandr1d2 {
		return nil
	}
	monitors := getConnectedMonitors(monitorMap)
	if len(monitors) == 0 {
		// 拔掉所有显示器
		logger.Debug("applyDisplayConfig not found any connected monitor，return")
		return nil
	}
	m.updateConfigUuid(monitors)

	if setColorTemp {
		m.applyColorTempConfig(mode)
	}

	defer func() {
		if _useWayland {
			m.updateScreenSize()
		}
	}()
	var err error
	if len(monitors) == 1 {
		// 单屏情况
		screenCfg := m.getSysScreenConfig(monitorsId)

		monitorConfigs := screenCfg.getSingleMonitorConfigs()
		needSaveCfg := len(monitorConfigs) == 0
		resetForLid := m.lidDisplayResetPending() && (needSaveCfg || !screenCfg.LidClosedConfigured)
		if needSaveCfg && resetForLid {
			// 显示方案已被清空时，不能继续恢复该外屏上一轮的缩放缓存。
			m.userCfgMu.Lock()
			if state := m.userConfig.LidScale; state != nil {
				delete(state.Factors, monitors[0].uuid)
				if state.ExternalUUID == monitors[0].uuid {
					state.ExternalUUID = ""
				}
			}
			m.userCfgMu.Unlock()
		}
		if needSaveCfg || resetForLid {
			// 合盖只临时使用默认显示参数，不覆盖已有 Single 方案及亮度。
			previous := monitorConfigs.getByUuid(monitors[0].uuid)
			monitorConfigs = m.buildConfigForSingle(monitors[0])
			if resetForLid {
				monitorConfigs[0].Brightness = monitors[0].Brightness
				if previous != nil {
					monitorConfigs[0].Brightness = previous.Brightness
				}
			}
		}

		// 应用配置
		err = m.applySysMonitorConfigs(DisplayModeInvalid, monitorsId, monitorMap, monitorConfigs, options)
		if err != nil {
			logger.Warning("failed to apply configs:", err)
			return err
		}
		if needSaveCfg {
			screenCfg.setSingleMonitorConfigs(monitorConfigs)
			screenCfg.LidClosedConfigured = false
			m.setSysScreenConfig(monitorsId, screenCfg)
			err = m.saveSysConfig("single")
			if err != nil {
				logger.Warning(err)
			}
		}
		return nil
	}
	// 多屏情况
	switch mode {
	case DisplayModeMirror:
		err = m.applyModeMirror(monitorsId, monitorMap, options)
	case DisplayModeExtend:
		err = m.applyModeExtend(monitorsId, monitorMap, options)
	case DisplayModeOnlyOne:
		err = m.applyModeOnlyOne(monitorsId, monitorMap, options)
	}

	if err != nil {
		logger.Warning(err)
		return err
	}
	return nil
}

// 在显示器断开或连接时，monitorsId 会改变，重新应用与之相符合的显示配置。
func (m *Manager) updateMonitorsId(options applyOptions) (changed bool) {
	m.monitorsIdMu.Lock()
	defer m.monitorsIdMu.Unlock()
	// NOTE: 加锁为了保护 monitorsId 和 delayApplyTimer

	oldMonitorsId := m.monitorsId
	monitorMap := m.cloneMonitorMap()
	newMonitorsId := getConnectedMonitors(monitorMap).getMonitorsId()
	if newMonitorsId != oldMonitorsId && newMonitorsId.v1 != "" {
		m.monitorsId = newMonitorsId
		logger.Debugf("monitors id changed, old monitors id: %v, new monitors id: %v", oldMonitorsId.v1, newMonitorsId.v1)
		m.markClean()

		delayApplyDuration := 10 * time.Millisecond
		if strings.Contains(oldMonitorsId.v1, newMonitorsId.v1) {
			// 提高延迟时间，避免毛刺（断开-重连现象）导致的问题。
			delayApplyDuration = 1 * time.Second
		}
		if m.delayApplyTimer == nil {
			m.delayApplyTimer = time.AfterFunc(delayApplyDuration, m.delayApplyConfig)
		}
		m.setDelayApplyOptions(options)
		m.delayApplyTimer.Stop()
		// timer Reset 之前需要 Stop
		m.delayApplyTimer.Reset(delayApplyDuration)
	}
	return false
}

func (m *Manager) setSessionActive(active bool) bool {
	m.sessionActiveMu.Lock()
	defer m.sessionActiveMu.Unlock()

	m.sessionActive = active
	if !active {
		return false
	}
	pending := m.pendingApplyConfig
	m.pendingApplyConfig = false
	return pending
}

func (m *Manager) deferApplyConfig() bool {
	if _greeterMode {
		return false
	}
	m.sessionActiveMu.Lock()
	defer m.sessionActiveMu.Unlock()
	if m.sessionActive {
		return false
	}
	m.pendingApplyConfig = true
	return true
}

func (m *Manager) delayApplyConfig() {
	m.applySaveMu.Lock()
	defer m.applySaveMu.Unlock()

	if m.deferApplyConfig() {
		logger.Debug("defer display config until session is active")
		return
	}
	options := m.getDelayApplyOptions()
	// NOTE: applyConfig 应在非 X 事件处理的另外一个 goroutine 中进行。

	monitorMap := m.cloneMonitorMap()
	monitors := getConnectedMonitors(monitorMap)
	monitorsId := monitors.getMonitorsId()

	m.PropsMu.Lock()
	delay := m.delaySwitchMode
	m.PropsMu.Unlock()

	var paths []dbus.ObjectPath
	if delay != nil && len(monitors) > 1 && time.Since(delay.time) < 4*time.Second {
		logger.Debug("delay != nil and len(monitors) > 1")
		logger.Debug("since delay.time:", time.Since(delay.time))
		// 这个 time.Since(delay.time) 一般是 1.5s 左右。
		opts := getSwitchModeOptions(delay.mode, delay.name)
		logger.Debugf("delay call switchModeAux, delaySwitchMode: %+v", delay)
		err := m.switchModeAux(delay.mode, monitorsId, monitorMap, true, opts)
		if err != nil {
			logger.Warning("switch mode failed:", err)
		}

		paths = monitors.getPaths()

		m.PropsMu.Lock()
		m.delaySwitchMode = nil
		m.PropsMu.Unlock()

	} else {
		logger.Debugf("delay call applyConfig, monitorsId: %v, options: %v", monitorsId, options)

		paths = m.applyConfig(true, options)
	}

	logger.Debug("update prop Monitors:", paths)
	m.PropsMu.Lock()
	m.setPropMonitors(paths)
	m.PropsMu.Unlock()
}

func (m *Manager) getDelayApplyOptions() applyOptions {
	m.PropsMu.Lock()
	options := m.delayApplyOptions
	m.PropsMu.Unlock()
	return options
}

func (m *Manager) setDelayApplyOptions(options applyOptions) {
	m.PropsMu.Lock()
	m.delayApplyOptions = options
	m.PropsMu.Unlock()
}

func (m *Manager) configuredDisplayMode() byte {
	m.sysConfig.mu.Lock()
	defer m.sysConfig.mu.Unlock()
	return m.sysConfig.Config.DisplayMode
}

func (m *Manager) displayModeForApply(connectedCount int) byte {
	if connectedCount > 1 {
		// An output change must reapply the requested mode. The session mode
		// can still be the last mode applied before a temporary single screen.
		mode := m.configuredDisplayMode()
		switch mode {
		case DisplayModeMirror, DisplayModeExtend, DisplayModeOnlyOne:
			return mode
		}
	}

	// Preserve the previous mode selection for single-screen settings such as
	// color temperature, and when no supported system mode is available.
	m.PropsMu.RLock()
	defer m.PropsMu.RUnlock()
	return m.DisplayMode
}

func (m *Manager) needsDisplayModeRestore(configuredMode byte) bool {
	m.PropsMu.RLock()
	modeChanged := m.DisplayMode != configuredMode
	m.PropsMu.RUnlock()
	return modeChanged && len(m.getConnectedMonitors()) > 1
}

func (m *Manager) restoreDisplayMode() {
	m.applySaveMu.Lock()
	defer m.applySaveMu.Unlock()

	if !m.deferApplyConfig() {
		m.applyConfig(false, nil)
	}
}

// applyConfig 应用显示配置，允许根据实际情况自动切换模式。
func (m *Manager) applyConfig(setColorTemp bool, options applyOptions) (paths []dbus.ObjectPath) {
	monitorMap := m.cloneMonitorMap()
	monitors := getConnectedMonitors(monitorMap)
	monitorsId := monitors.getMonitorsId()
	displayMode := m.displayModeForApply(len(monitors))
	logger.Debugf("applyConfig monitorsId: %v, display mode: %d, options: %v", monitorsId, displayMode, options)

	err := m.applyDisplayConfig(displayMode, monitorsId, monitorMap, setColorTemp, options)
	if err != nil {
		logger.Warning(err)
	}

	// 热插拔/配置重应用时自动退出跨屏拼接
	m.PropsMu.RLock()
	concatEnabled := m.ConcatScreenEnabled
	m.PropsMu.RUnlock()
	if concatEnabled {
		if err := m.removeConcatScreen(); err != nil {
			logger.Warning("applyConfig: failed to remove concat screen:", err)
		}
	}

	return monitors.getPaths()
}

func (m *Manager) migrateOldConfig() {
	if _greeterMode {
		// greeter 模式无法读取gsetting值，在没有显示系统级配置文件时，默认多屏模式为扩展
		m.sysConfig.mu.Lock()
		m.sysConfig.Config.DisplayMode = DisplayModeExtend
		m.DisplayMode = m.sysConfig.Config.DisplayMode
		m.sysConfig.mu.Unlock()
		return
	}
	logger.Debug("migrateOldConfig")

	// 当系统级配置文件不存在时，此时的display Mode取dconfig中的值，确保升级前后一致
	m.sysConfig.mu.Lock()
	m.sysConfig.Config.DisplayMode = m.getDisplayMode()
	m.DisplayMode = m.sysConfig.Config.DisplayMode
	m.sysConfig.mu.Unlock()
	// NOTE: 在设置 m.DisplayMode, m.Brightness, m.gsColorTemperatureMode, m.gsColorTemperatureManual 之后
	// 再加载配置文件并迁移，主要原因是 loadOldConfig 中的 ConfigV3D3.toConfig 和 ConfigV4.toConfig 需要。
	m.gsColorTemperatureMode = m.getColorTemperatureMode()
	m.gsColorTemperatureManual = m.getColorTemperatureManual()
	m.initBrightness()
	configV6, err := loadOldConfig(m)
	if err != nil {
		// 旧配置加载失败
		if !os.IsNotExist(err) {
			logger.Warning(err)
		}
	} else {
		// 旧配置加载成功
		if logger.GetLogLevel() == log.LevelDebug {
			logger.Debug("migrateOldConfig configV6:", spew.Sdump(configV6))
		}
		sysCfg := configV6.toSysConfigV1()
		sysCfg.DisplayMode = m.DisplayMode
		m.sysConfig.Config = sysCfg
		m.userConfig = configV6.toUserConfigV1()
		m.userConfig.fix()
		if err := m.saveUserConfig(); err != nil {
			logger.Warning(err)
		}
	}

	cfgDir := getCfgDir()
	// 内置显示器配置文件 ~/.config/deepin/startdde/builtin-monitor
	builtinMonitorConfigFile := filepath.Join(cfgDir, "builtin-monitor")
	builtinMonitor, err := loadBuiltinMonitorConfig(builtinMonitorConfigFile)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warning(err)
		}
	} else {
		m.sysConfig.Config.Cache.BuiltinMonitor = builtinMonitor
	}

	// NOTE: 这里的 cache 文件路径就是错的 ~/.cache/deepin/startdded/connectifno.cache
	connectCacheFile := filepath.Join(basedir.GetUserCacheDir(),
		"deepin/startdded/connectifno.cache")
	connectInfo, err := readConnectInfoCache(connectCacheFile)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warning(err)
		}
	} else {
		connectTime := make(map[string]time.Time)
		for name, connected := range connectInfo.Connects {
			if connected {
				if t, ok := connectInfo.LastConnectedTimes[name]; ok {
					connectTime[name] = t
				}
			}
		}
		m.sysConfig.Config.Cache.ConnectTime = connectTime
	}

	m.sysConfig.fix()
	if err := m.saveSysConfigNoLock("migrate old config"); err != nil {
		logger.Warning(err)
	}
}

func (m *Manager) init() {
	brightness.InitBacklightHelper()
	brightness.SetUseWayland(_useWayland)
	m.initDebugOptions()
	m.loadSysConfig()
	if m.sysConfig.Version == "" {
		// 系统配置为空，需要迁移旧配置
		m.migrateOldConfig()
	}

	if _hasRandr1d2 || _useWayland {
		monitors := m.mm.getMonitors()
		logger.Debug("len monitors", len(monitors))
		err := m.recordMonitorsConnected(monitors)
		if err != nil {
			logger.Warning(err)
		}

		for _, monitor := range monitors {
			err := m.addMonitor(monitor)
			if err != nil {
				logger.Warning(err)
			}
		}

		m.initBuiltinMonitor()
		m.initLidSwitch()
		m.monitorsId = m.getMonitorsId()
		m.updatePropMonitors()

	} else {
		// randr 版本低于 1.2
		screen := m.xConn.GetDefaultScreen()
		screenInfo, err := randr.GetScreenInfo(m.xConn, screen.Root).Reply(m.xConn)
		if err == nil {
			monitor, err := m.addMonitorFallback(screenInfo)
			if err == nil {
				m.updatePropMonitors()
				m.setPropPrimary("Default")
				m.setPropPrimaryRect(x.Rectangle{
					X:      monitor.X,
					Y:      monitor.Y,
					Width:  monitor.Width,
					Height: monitor.Height,
				})
			} else {
				logger.Warning(err)
			}
		} else {
			logger.Warning(err)
		}
	}

	m.DisplayMode = m.sysConfig.Config.DisplayMode

	err := m.loadUserConfig()
	if err != nil {
		logger.Warning("loadUserConfig err:", err)
	}

	// NOTE: m.listenXEvents 应该在 m.applyDisplayConfig 之前，否则会造成它里面的 m.apply 函数的等待超时。
	m.listenXEvents()

	// 此时不需要设置色温，在 StartPart2 中做。为性能考虑。
	m.applyConfig(false, nil)
	if m.builtinMonitor != nil {
		m.initScreenRotation() // 获取初始屏幕的状态（屏幕方向）
		m.listenRotateSignal() // 监听屏幕旋转信号
	} else {
		// 没有内建屏,不监听内核信号
		logger.Info("built-in screen does not exist")
	}

	// 埋点：启动时记录屏幕信息
	m.logDisplayScreenEvent()

	go func() {
		m.initBrightnessScale()
		m.initAutoBrightness()
	}()
}

// 过滤掉部分模式，尽量不过滤掉 saveMode。
func (m *Manager) filterModeInfos(modeInfos []ModeInfo, saveMode []ModeInfo) []ModeInfo {
	result := filterModeInfosByRefreshRate(filterModeInfos(modeInfos, saveMode), m.getRateFilterMap())
	return result
}

func getScreenInfoSize(screenInfo *randr.GetScreenInfoReply) (size randr.ScreenSize, err error) {
	sizeId := screenInfo.SizeID
	if int(sizeId) < len(screenInfo.Sizes) {
		size = screenInfo.Sizes[sizeId]
	} else {
		err = fmt.Errorf("size id out of range: %d %d", sizeId, len(screenInfo.Sizes))
	}
	return
}

func (m *Manager) addMonitorFallback(screenInfo *randr.GetScreenInfoReply) (*Monitor, error) {
	output := randr.Output(1)

	size, err := getScreenInfoSize(screenInfo)
	if err != nil {
		return nil, err
	}

	monitor := &Monitor{
		service:       m.service,
		m:             m,
		ID:            uint32(output),
		Name:          "Default",
		Connected:     true,
		realConnected: true,
		MmWidth:       uint32(size.MWidth),
		MmHeight:      uint32(size.MHeight),
		Enabled:       true,
		Width:         size.Width,
		Height:        size.Height,
	}

	err = m.service.Export(monitor.getPath(), monitor)
	if err != nil {
		return nil, err
	}
	m.monitorMapMu.Lock()
	m.monitorMap[uint32(output)] = monitor
	m.monitorMapMu.Unlock()
	m.updateCanSetBrightnessAsync(monitor)
	return monitor, nil
}

func (m *Manager) updateMonitorFallback(screenInfo *randr.GetScreenInfoReply) *Monitor {
	output := randr.Output(1)
	m.monitorMapMu.Lock()
	monitor, ok := m.monitorMap[uint32(output)]
	m.monitorMapMu.Unlock()
	if !ok {
		return nil
	}

	size, err := getScreenInfoSize(screenInfo)
	if err != nil {
		logger.Warning(err)
		return nil
	}

	monitor.setPropWidth(size.Width)
	monitor.setPropHeight(size.Height)
	monitor.setPropMmWidth(uint32(size.MWidth))
	monitor.setPropMmHeight(uint32(size.MHeight))
	return monitor
}

func (m *Manager) recordMonitorsConnected(monitors []*MonitorInfo) (err error) {
	t := time.Now()
	needSave := false
	for _, monitor := range monitors {
		ns := m.recordMonitorConnectedAux(monitor.Name, monitor.Connected, t)
		needSave = needSave || ns
	}
	if needSave {
		err = m.saveSysConfig("monitors connected changed")
	}
	return err
}

func (m *Manager) recordMonitorConnected(name string, connected bool, t time.Time) (err error) {
	logger.Debug("recordMonitorConnected", name, connected, t)
	needSave := m.recordMonitorConnectedAux(name, connected, t)
	if needSave {
		err = m.saveSysConfig("monitor connected changed")
	}
	return err
}

func (m *Manager) recordMonitorConnectedAux(name string, connected bool, t time.Time) (needSave bool) {
	m.sysConfig.mu.Lock()
	connectTime := m.sysConfig.Config.Cache.ConnectTime
	if connected {
		// 连接
		if _, ok := connectTime[name]; !ok {
			if connectTime == nil {
				connectTime = make(map[string]time.Time)
				m.sysConfig.Config.Cache.ConnectTime = connectTime
			}
			connectTime[name] = t
			needSave = true
		}
	} else {
		// 断开
		if _, ok := connectTime[name]; ok {
			delete(connectTime, name)
			needSave = true
		}
	}
	m.sysConfig.mu.Unlock()
	return needSave
}

// addMonitor 在 Manager.monitorMap 增加显示器，在 dbus 上导出显示器对象
func (m *Manager) addMonitor(monitorInfo *MonitorInfo) error {
	m.monitorMapMu.Lock()
	_, ok := m.monitorMap[monitorInfo.ID]
	m.monitorMapMu.Unlock()
	if ok {
		return nil
	}

	logger.Debug("addMonitor", monitorInfo.Name)

	monitor := &Monitor{
		service:            m.service,
		m:                  m,
		ID:                 monitorInfo.ID,
		Name:               monitorInfo.Name,
		Connected:          monitorInfo.VirtualConnected,
		realConnected:      monitorInfo.Connected,
		MmWidth:            monitorInfo.MmWidth,
		MmHeight:           monitorInfo.MmHeight,
		Enabled:            monitorInfo.Enabled,
		uuid:               monitorInfo.UUID,
		edid:               monitorInfo.EDID,
		uuidV0:             monitorInfo.UuidV0,
		Manufacturer:       monitorInfo.Manufacturer,
		Model:              monitorInfo.Model,
		AvailableFillModes: monitorInfo.AvailableFillModes,
	}
	preferredMode := monitorInfo.PreferredMode
	monitor.Modes = m.filterModeInfos(monitorInfo.Modes, []ModeInfo{
		preferredMode,
		monitorInfo.CurrentMode,
	})
	monitor.setPropModes(monitor.Modes)
	m.updateBestmodeRefreshRate(monitor, preferredMode)
	monitor.X = monitorInfo.X
	monitor.Y = monitorInfo.Y
	monitor.Width = monitorInfo.Width
	monitor.Height = monitorInfo.Height

	monitor.Reflects = getReflects(monitorInfo.Rotations)
	monitor.Rotations = getRotations(monitorInfo.Rotations)
	monitor.Rotation, monitor.Reflect = parseCrtcRotation(monitorInfo.Rotation)
	monitor.CurrentMode = monitorInfo.CurrentMode
	monitor.RefreshRate = monitorInfo.CurrentMode.Rate

	monitor.oldRotation = monitor.Rotation

	m.handleMonitorConnectedChanged(monitor, monitorInfo.Connected)

	err := m.service.Export(monitor.getPath(), monitor)
	if err != nil {
		return err
	}
	m.monitorMapMu.Lock()
	m.monitorMap[monitorInfo.ID] = monitor
	m.monitorMapMu.Unlock()

	monitorObj := m.service.GetServerObject(monitor)
	err = monitorObj.SetWriteCallback(monitor, "CurrentFillMode",
		monitor.setCurrentFillMode)
	if err != nil {
		logger.Warning("call SetWriteCallback err:", err)
		return err
	}

	m.updateCanSetBrightnessAsync(monitor)

	return nil
}

func (m *Manager) updateBestmodeRefreshRate(monitor *Monitor, preferredMode ModeInfo) (bestMode ModeInfo) {
	logger.Infof("updateBestmodeRefreshRate monitor name: %s, preferredMode: %v", monitor.Name, preferredMode)
	var preferredModes []ModeInfo
	for _, mode := range monitor.Modes {
		if mode.Width == preferredMode.Width && mode.Height == preferredMode.Height {
			preferredModes = append(preferredModes, mode)
		}
	}

	// 如果没有匹配到与 preferredMode 同分辨率的模式，则使用 monitor.Modes 中的第一个模式
	if len(preferredModes) == 0 {
		if len(monitor.Modes) == 0 {
			logger.Warning("updateBestmodeRefreshRate: monitor.Modes is empty, return preferredMode")
			bestMode = preferredMode
			monitor.BestMode = bestMode
			return bestMode
		}
		bestMode = monitor.Modes[0]
		monitor.BestMode = bestMode
		logger.Warningf("updateBestmodeRefreshRate: no mode found with preferred resolution %dx%d, fallback to first mode %v", preferredMode.Width, preferredMode.Height, bestMode)
		return bestMode
	}

	// 使用preferredModes中Rate最大的值
	for _, mode := range preferredModes {
		if bestMode.Id == 0 || mode.Rate > bestMode.Rate {
			bestMode = mode
		}
	}
	monitor.BestMode = bestMode
	logger.Info("updateBestmodeRefreshRate bestMode : ", bestMode)
	return bestMode
}

// updateMonitor 根据 outputInfo 中的信息更新 dbus 上的 Monitor 对象的属性
func (m *Manager) updateMonitor(monitorInfo *MonitorInfo) {
	m.monitorMapMu.Lock()
	monitor, ok := m.monitorMap[monitorInfo.ID]
	m.monitorMapMu.Unlock()
	if !ok {
		err := m.addMonitor(monitorInfo)
		if err != nil {
			logger.Warning(err)
			return
		}

		return
	}
	logger.Debugf("updateMonitor %v", monitorInfo.Name)
	monitorInfo.dumpForDebug()

	m.handleMonitorConnectedChanged(monitor, monitorInfo.Connected)
	monitor.PropsMu.Lock()

	if monitor.uuid != monitorInfo.UUID {
		logger.Debugf("%v uuid changed, old:%q, new %q", monitor, monitor.uuid, monitorInfo.UUID)
	}
	monitor.uuid = monitorInfo.UUID
	monitor.edid = monitorInfo.EDID
	monitor.uuidV0 = monitorInfo.UuidV0
	monitor.realConnected = monitorInfo.Connected
	monitor.setPropAvailableFillModes(monitorInfo.AvailableFillModes)
	monitor.setPropManufacturer(monitorInfo.Manufacturer)
	monitor.setPropModel(monitorInfo.Model)
	preferredMode := monitorInfo.PreferredMode
	monitor.Modes = m.filterModeInfos(monitorInfo.Modes, []ModeInfo{
		preferredMode,
		monitorInfo.CurrentMode,
	})
	monitor.setPropModes(monitor.Modes)
	bestMode := m.updateBestmodeRefreshRate(monitor, preferredMode)
	monitor.setPropBestMode(bestMode)
	var preferredModes []ModeInfo
	if !bestMode.isZero() {
		preferredModes = []ModeInfo{bestMode}
	}
	monitor.setPropPreferredModes(preferredModes)
	monitor.setPropMmWidth(monitorInfo.MmWidth)
	monitor.setPropMmHeight(monitorInfo.MmHeight)
	monitor.setPropX(monitorInfo.X)
	monitor.setPropY(monitorInfo.Y)
	monitor.setPropWidth(monitorInfo.Width)
	monitor.setPropHeight(monitorInfo.Height)
	// NOTE: 前端 dcc 要求在设置了 Width 和 Height 之后，再设置 Connected 和 Enabled。
	connectionChanged := monitor.setPropConnected(monitorInfo.VirtualConnected)
	if connectionChanged {
		if monitorInfo.VirtualConnected {
			// 连接
			m.updateCanSetBrightnessAsync(monitor)
		} else {
			// 断开
			m.removeCanSetBrightness(monitor.Name)
		}
	}
	monitor.setPropEnabled(monitorInfo.Enabled)

	monitor.setPropReflects(getReflects(monitorInfo.Rotations))
	monitor.setPropRotations(getRotations(monitorInfo.Rotations))
	rotation, reflectProp := parseCrtcRotation(monitorInfo.Rotation)
	monitor.setPropRotation(rotation)
	monitor.setPropReflect(reflectProp)

	monitor.setPropCurrentMode(monitorInfo.CurrentMode)
	monitor.setPropRefreshRate(monitorInfo.CurrentMode.Rate)
	monitor.PropsMu.Unlock()

	m.updateScreenSize()
}

func (m *Manager) removeMonitor(id uint32) *Monitor {
	m.monitorMapMu.Lock()

	monitor, ok := m.monitorMap[id]
	if !ok {
		m.monitorMapMu.Unlock()
		return nil
	}
	delete(m.monitorMap, id)
	m.monitorMapMu.Unlock()

	err := m.service.StopExport(monitor)
	if err != nil {
		logger.Warning(err)
	}
	return monitor
}

func (m *Manager) handleMonitorConnectedChanged(monitor *Monitor, connected bool) {
	err := m.recordMonitorConnected(monitor.Name, connected, time.Now())
	if err != nil {
		logger.Warning(err)
	}
	if connected {
		// 连接
	} else {
		// 断开
		m.updateBuiltinMonitorOnDisconnected(monitor.ID)
	}

	// 埋点：屏幕接入或拔出时记录
	m.logDisplayScreenEvent()
}

func (m *Manager) buildConfigForModeMirror(monitorsId monitorsId, monitors Monitors) (monitorCfgs SysMonitorConfigs, err error) {
	logger.Debug("switch mode mirror")
	commonSizes := getMonitorsCommonSizes(monitors)
	if len(commonSizes) == 0 {
		err = errors.New("not found common size")
		return
	}
	maxSize := getMaxAreaSize(commonSizes)
	// 优先沿用进入复制模式前的主屏（通常是扩展模式当时的主屏），拿不到再用默认规则。
	primaryMonitor := m.getInheritedPrimaryMonitor(monitorsId, monitors)
	if primaryMonitor == nil {
		primaryMonitor = m.getDefaultPrimaryMonitor(monitors)
	}
	for _, monitor := range monitors {
		cfg := monitor.toBasicSysConfig()
		cfg.Enabled = true
		if monitor.ID == primaryMonitor.ID {
			cfg.Primary = true
		}
		mode := getFirstModeBySize(monitor.Modes, maxSize.width, maxSize.height)
		cfg.Width = mode.Width
		cfg.Height = mode.Height
		cfg.RefreshRate = mode.Rate
		cfg.X = 0
		cfg.Y = 0
		cfg.Rotation = randr.RotationRotate0
		cfg.Reflect = 0
		cfg.Brightness = 1
		monitorCfgs = append(monitorCfgs, cfg)
	}
	return
}

// getMirrorConfigs 获取本次复制模式要应用的显示器配置。
// 已保存的复制配置会被一直复用，其主屏标记要按当前主屏刷新，否则会冻结在首次生成时的值上。
// needSaveCfg 表示配置发生了变化，需要存盘。
func (m *Manager) getMirrorConfigs(monitorsId monitorsId, monitors Monitors) (configs SysMonitorConfigs, needSaveCfg bool, err error) {
	configs = m.getSysScreenConfig(monitorsId).getMonitorConfigs(DisplayModeMirror, "")
	if len(configs) == 0 {
		configs, err = m.buildConfigForModeMirror(monitorsId, monitors)
		return configs, err == nil, err
	}

	primaryMonitor := m.getInheritedPrimaryMonitor(monitorsId, monitors)
	if primaryMonitor == nil {
		logger.Debug("keep the saved mirror primary, no primary to inherit")
		return configs, false, nil
	}

	if config := configs.getByUuid(primaryMonitor.uuid); config != nil && config.Enabled && !config.Primary {
		configs.setPrimary(primaryMonitor.uuid)
		return configs, true, nil
	}
	return configs, false, nil
}

func (m *Manager) applyModeMirror(monitorsId monitorsId, monitorMap map[uint32]*Monitor, options applyOptions) (err error) {
	logger.Debug("apply mode mirror")
	monitors := getConnectedMonitors(monitorMap)

	configs, needSaveCfg, err := m.getMirrorConfigs(monitorsId, monitors)
	if err != nil {
		return
	}

	err = m.applySysMonitorConfigs(DisplayModeMirror, monitorsId, monitorMap, configs, options)
	if err != nil {
		return
	}

	if needSaveCfg {
		screenCfg := m.getSysScreenConfig(monitorsId)
		screenCfg.setMonitorConfigs(DisplayModeMirror, "", configs)
		m.setSysScreenConfig(monitorsId, screenCfg)
		return m.saveSysConfig("mode mirror")
	}

	return
}

func (m *Manager) getSuitableSysMonitorConfigs(displayMode byte, monitorsId monitorsId, monitors Monitors) SysMonitorConfigs {
	screenCfg := m.getSysScreenConfig(monitorsId)
	if len(monitors) == 0 {
		return nil
	} else if len(monitors) == 1 {
		return screenCfg.getSingleMonitorConfigs()
	}
	uuid := getOnlyOneMonitorUuid(displayMode, monitors)
	return screenCfg.getMonitorConfigs(displayMode, uuid)
}

func (m *Manager) getSuitableUserMonitorModeConfig(displayMode byte) *UserMonitorModeConfig {
	monitors := m.getConnectedMonitors()
	screenCfg := m.getUserScreenConfig(monitors.getMonitorsId())
	if len(monitors) == 0 {
		return nil
	} else if len(monitors) == 1 {
		return screenCfg[KeySingle]
	}
	uuid := getOnlyOneMonitorUuid(displayMode, monitors)
	return screenCfg.getMonitorModeConfig(displayMode, uuid)
}

func (m *Manager) modifySuitableSysMonitorConfigs(fn func(configs SysMonitorConfigs) SysMonitorConfigs) {
	monitors := m.getConnectedMonitors()
	monitorsId := monitors.getMonitorsId()
	screenCfg := m.getSysScreenConfig(monitorsId)
	if len(monitors) == 0 {
		return
	} else if len(monitors) == 1 {
		configs := screenCfg.getSingleMonitorConfigs()
		configs = fn(configs)
		screenCfg.setSingleMonitorConfigs(configs)
	} else {
		displayMode := m.DisplayMode
		uuid := getOnlyOneMonitorUuid(displayMode, monitors)
		configs := screenCfg.getMonitorConfigs(displayMode, uuid)
		configs = fn(configs)
		screenCfg.setMonitorConfigs(displayMode, uuid, configs)
	}
	m.setSysScreenConfig(monitorsId, screenCfg)
}

// 获取 OnlyOne 显示模式下启用显示器的 UUID，其他显示模式下返回空。
func getOnlyOneMonitorUuid(displayMode byte, monitors Monitors) (uuid string) {
	if displayMode == DisplayModeOnlyOne {
		for _, monitor := range monitors {
			if monitor.Enabled {
				return monitor.uuid
			}
		}
	}
	return ""
}

func (m *Manager) modifySuitableUserMonitorModeConfig(fn func(cfg *UserMonitorModeConfig)) {
	monitors := m.getConnectedMonitors()
	monitorsId := monitors.getMonitorsId()
	screenCfg := m.getUserScreenConfig(monitorsId)

	if len(monitors) == 0 {
		return
	} else if len(monitors) == 1 {
		cfg := screenCfg[KeySingle]
		if cfg == nil {
			cfg = getDefaultUserMonitorModeConfig()
		}
		fn(cfg)
		screenCfg[KeySingle] = cfg
		m.setUserScreenConfig(monitorsId, screenCfg)
		return
	}
	displayMode := m.DisplayMode
	uuid := getOnlyOneMonitorUuid(displayMode, monitors)
	cfg := screenCfg.getMonitorModeConfig(displayMode, uuid)
	if cfg == nil {
		cfg = getDefaultUserMonitorModeConfig()
	}
	fn(cfg)
	screenCfg.setMonitorModeConfig(displayMode, uuid, cfg)
	m.setUserScreenConfig(monitorsId, screenCfg)
}

type screenSize struct {
	width    uint16
	height   uint16
	mmWidth  uint32
	mmHeight uint32
}

func (m *Manager) apply(monitorsId monitorsId, monitorMap map[uint32]*Monitor, options applyOptions, primaryMonitorID uint32, displayMode byte) error {
	// 当前的屏幕大小
	m.PropsMu.RLock()
	prevScreenSize := screenSize{width: m.ScreenWidth, height: m.ScreenHeight}
	m.PropsMu.RUnlock()
	m.setInApply(true)

	// NOTE: 应该限制只有 Manager.apply 才能调用 mm.apply
	m.applyMu.Lock()
	kwinBlackScreenOnApply, kwinBlackScreenDelay := m.getKWinBlackScreenOnApplyConfig()
	if kwinBlackScreenOnApply {
		m.startKWinBlackScreen(kwinBlackScreenDelay)
	}
	err := m.mm.apply(monitorsId, monitorMap, prevScreenSize, options, m.sysConfig.Config.FillModes, primaryMonitorID, displayMode)
	if err != nil && kwinBlackScreenOnApply {
		m.stopKWinBlackScreen()
	}
	m.applyMu.Unlock()

	m.setInApply(false)

	// Since we skip mapping events during the 'inApply' phase to prevent deadlocks,
	// we must explicitly trigger a touchscreen remap after the display configuration has been securely applied and the X server ungrabbed.
	go m.handleTouchscreenChanged()

	return err
}

func (m *Manager) getInApply() bool {
	m.PropsMu.Lock()
	defer m.PropsMu.Unlock()
	return m.inApply
}

func (m *Manager) setInApply(value bool) {
	m.PropsMu.Lock()
	m.inApply = value
	m.PropsMu.Unlock()
}

func (m *Manager) getKWinBlackScreenOnApplyConfig() (bool, uint32) {
	m.kwinBlackScreenOnApplyMu.RLock()
	defer m.kwinBlackScreenOnApplyMu.RUnlock()
	return m.kwinBlackScreenOnApply, m.kwinBlackScreenOnApplyDelayMs
}

func (m *Manager) setKWinBlackScreenOnApply(value bool) {
	m.kwinBlackScreenOnApplyMu.Lock()
	m.kwinBlackScreenOnApply = value
	m.kwinBlackScreenOnApplyMu.Unlock()
}

func (m *Manager) setKWinBlackScreenOnApplyDelay(delay uint32) {
	m.kwinBlackScreenOnApplyMu.Lock()
	m.kwinBlackScreenOnApplyDelayMs = delay
	m.kwinBlackScreenOnApplyMu.Unlock()
}

func (m *Manager) startKWinBlackScreen(delay uint32) {
	if delay == 0 {
		return
	}
	logger.Debug("startKWinBlackScreen delay : ", delay)
	inters := m.service.Conn().Object("org.kde.KWin", "/BlackScreen")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := inters.CallWithContext(ctx, "org.kde.kwin.BlackScreen.start", 0, uint(delay)).Err; err != nil {
		logger.Warningf("failed to start KWin black screen for %d ms: %v", delay, err)
	}
}

func (m *Manager) stopKWinBlackScreen() {
	logger.Debug("stopKWinBlackScreen")
	inters := m.service.Conn().Object("org.kde.KWin", "/BlackScreen")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := inters.CallWithContext(ctx, "org.kde.kwin.BlackScreen.setActive", 0, false).Err; err != nil {
		logger.Warning("failed to stop KWin black screen, err : ", err)
	}
}

func (m *Manager) handlePrimaryRectChanged(pmi primaryMonitorInfo) {
	logger.Debug("handlePrimaryRectChanged", pmi)
	m.PropsMu.Lock()
	defer m.PropsMu.Unlock()

	m.setPropPrimary(pmi.Name)
	if !pmi.IsRectEmpty() {
		m.setPropPrimaryRect(pmi.Rect)
	}
}

func (m *Manager) setPrimary(name string) error {
	switch m.DisplayMode {
	case DisplayModeMirror:
		return errors.New("not allow set primary in mirror mode")

	case DisplayModeOnlyOne:
		options := applyOptions{
			optionOnlyOne: name,
		}
		monitorMap := m.cloneMonitorMap()
		monitorsId := getConnectedMonitors(monitorMap).getMonitorsId()
		return m.applyModeOnlyOne(monitorsId, monitorMap, options)

	case DisplayModeExtend:
		monitorMap := m.cloneMonitorMap()
		monitors := getConnectedMonitors(monitorMap)
		monitorsId := monitors.getMonitorsId()
		screenCfg := m.getSysScreenConfig(monitorsId)
		configs := screenCfg.getMonitorConfigs(DisplayModeExtend, "")

		var primaryMonitor *Monitor
		for _, monitor := range monitorMap {
			if monitor.Name != name {
				continue
			}

			if !monitor.realConnected && monitor.lidClosed {
				return errors.New("monitor is not connected")
			}

			primaryMonitor = monitor
			break
		}

		if primaryMonitor == nil {
			return errors.New("not found primary monitor")
		}

		if len(configs) == 0 {
			configs = toSysMonitorConfigs(monitors, primaryMonitor.Name)
		} else {
			// modify configs
			// TODO 这里为什么需要更新 Name？
			updateSysMonitorConfigsName(configs, m.monitorMap)
			configs.setPrimary(primaryMonitor.uuid)
		}

		err := m.mm.setMonitorPrimary(primaryMonitor.ID)
		if err != nil {
			return err
		}

		screenCfg.setMonitorConfigs(DisplayModeExtend, "", configs)
		m.setSysScreenConfig(monitorsId, screenCfg)
		err = m.saveSysConfig("primary changed")
		if err != nil {
			return err
		}

	default:
		return fmt.Errorf("invalid display mode %v", m.DisplayMode)
	}
	return nil
}

func (m *Manager) buildConfigForModeExtend(monitors Monitors) (monitorCfgs SysMonitorConfigs, err error) {
	// 先获取主屏
	var primaryMonitor *Monitor
	primaryMonitor = m.getDefaultPrimaryMonitor(monitors)

	sortMonitorsByPrimaryAndId(monitors, primaryMonitor)
	var xOffset int

	for _, monitor := range monitors {
		cfg := monitor.toBasicSysConfig()
		cfg.Enabled = true
		if monitor.ID == primaryMonitor.ID {
			cfg.Primary = true
		}
		mode := monitor.BestMode
		// 不用考虑旋转，默认不旋转
		cfg.Width = mode.Width
		cfg.Height = mode.Height
		cfg.RefreshRate = mode.Rate

		if xOffset > math.MaxInt16 {
			xOffset = math.MaxInt16
		}
		cfg.X = int16(xOffset)
		//cfg.Y = 0
		cfg.Rotation = randr.RotationRotate0
		//cfg.Reflect = 0
		cfg.Brightness = 1
		xOffset += int(cfg.Width)
		monitorCfgs = append(monitorCfgs, cfg)
	}
	return
}

func (m *Manager) applyModeExtend(monitorsId monitorsId, monitorMap map[uint32]*Monitor, options applyOptions) (err error) {
	logger.Debug("apply mode extend")
	monitors := getConnectedMonitors(monitorMap)
	screenCfg := m.getSysScreenConfig(monitorsId)

	needSaveCfg := false

	configs := screenCfg.getMonitorConfigs(DisplayModeExtend, "")

	if len(configs) == 0 {
		needSaveCfg = true
		configs, err = m.buildConfigForModeExtend(monitors)
		if err != nil {
			return
		}
	}

	err = m.applySysMonitorConfigs(DisplayModeExtend, monitorsId, monitorMap, configs, options)
	if err != nil {
		return
	}

	if needSaveCfg {
		screenCfg.setMonitorConfigs(DisplayModeExtend, "", configs)
		m.setSysScreenConfig(monitorsId, screenCfg)
		return m.saveSysConfig("mode extend")
	}
	return
}

func (m *Manager) buildConfigForModeOnlyOne(monitors Monitors, uuid string) (monitorCfgs SysMonitorConfigs, err error) {
	for _, monitor := range monitors {
		mode := monitor.BestMode
		cfg := monitor.toBasicSysConfig()
		if monitor.uuid == uuid {
			cfg.Enabled = true
			cfg.Primary = true
			cfg.Width = mode.Width
			cfg.Height = mode.Height
			cfg.RefreshRate = mode.Rate
			//cfg.X = 0
			//cfg.Y = 0
			cfg.Rotation = randr.RotationRotate0
			//cfg.Reflect = 0
			cfg.Brightness = 1
			monitorCfgs = append(monitorCfgs, cfg)
			return
		}
	}
	return
}

func (m *Manager) applyModeOnlyOne(monitorsId monitorsId, monitorMap map[uint32]*Monitor, options applyOptions) (err error) {
	name, _ := options[optionOnlyOne].(string)
	logger.Debug("apply mode only one", name)

	monitors := getConnectedMonitors(monitorMap)
	screenCfg := m.getSysScreenConfig(monitorsId)

	needSaveCfg := false

	uuid := ""
	if name == "" {
		// 未指定名称
		monitor := monitors.GetByUuid(screenCfg.OnlyOneUuid)
		if monitor != nil {
			uuid = monitor.uuid
		} // else 用默认主屏作为替补

	} else {
		// 指定了名称
		monitor := monitors.GetByName(name)
		if monitor != nil {
			uuid = monitor.uuid
			needSaveCfg = true
		} else {
			// 名称指定错误
			return InvalidOutputNameError{Name: name}
		}
	}

	if uuid == "" {
		primaryMonitor := m.getDefaultPrimaryMonitor(monitors)
		if primaryMonitor == nil {
			return errors.New("not found primary monitor")
		}
		uuid = primaryMonitor.uuid
		needSaveCfg = true
	}
	// 必须要有 uuid
	if uuid == "" {
		return errors.New("uuid is empty")
	}

	configs := screenCfg.getMonitorConfigs(DisplayModeOnlyOne, uuid)
	if len(configs) == 0 {
		needSaveCfg = true
		logger.Debug("buildConfigForModeOnlyOne", uuid)
		configs, err = m.buildConfigForModeOnlyOne(monitors, uuid)
		if err != nil {
			return
		}
	}

	err = m.applySysMonitorConfigs(DisplayModeOnlyOne, monitorsId, monitorMap, configs, options)
	if err != nil {
		return
	}

	if needSaveCfg {
		screenCfg.setMonitorConfigs(DisplayModeOnlyOne, uuid, configs)
		screenCfg.OnlyOneUuid = uuid
		m.setSysScreenConfig(monitorsId, screenCfg)
		return m.saveSysConfig("mode only one")
	}

	return
}

func (m *Manager) switchModeAux(mode byte, monitorsId monitorsId, monitorMap map[uint32]*Monitor,
	setColorTemp bool, options applyOptions) (err error) {

	err = m.applyDisplayConfig(mode, monitorsId, monitorMap, setColorTemp, options)
	if err != nil {
		logger.Warning(err)
		return err
	}
	m.sysConfig.mu.Lock()
	if m.sysConfig.Config.DisplayMode != mode {
		// 保存设置
		m.sysConfig.Config.DisplayMode = mode
		err = m.saveSysConfigNoLock("switch mode")
	}
	m.sysConfig.mu.Unlock()
	if err != nil {
		logger.Warning(err)
		return err
	}

	// 埋点：设置显示模式时记录
	m.logDisplayScreenEvent()

	return nil
}

type delaySwitchMode struct {
	mode byte
	name string
	time time.Time
}

func (m *Manager) switchMode(mode byte, name string) (err error) {
	m.applySaveMu.Lock()
	defer m.applySaveMu.Unlock()

	monitorMap := m.cloneMonitorMap()
	monitors := getConnectedMonitors(monitorMap)

	setDelaySwitch := func() {
		m.PropsMu.Lock()
		defer m.PropsMu.Unlock()

		if m.prevNumMonitors >= 2 && time.Since(m.prevNumMonitorsUpdatedAt) < 1*time.Second {
			// 距离上次显示器数量改变发生时间小于 1s，表示突发显示器断开事件。
			m.delaySwitchMode = &delaySwitchMode{
				mode: mode,
				name: name,
				time: time.Now(),
			}
			logger.Debugf("switchMode set delaySwitchMode %+v, time: %v", m.delaySwitchMode, m.delaySwitchMode.time)
		}
	}

	if len(monitors) == 1 {
		setDelaySwitch()
		return nil
	}

	// 非扩展模式时自动清理拼接
	m.PropsMu.RLock()
	concatEnabled := m.ConcatScreenEnabled
	m.PropsMu.RUnlock()
	if mode != DisplayModeExtend && concatEnabled {
		if err := m.removeConcatScreen(); err != nil {
			logger.Warning("switchMode: failed to remove concat screen:", err)
		}
	}

	monitorsId := monitors.getMonitorsId()
	options := getSwitchModeOptions(mode, name)
	err = m.switchModeAux(mode, monitorsId, monitorMap, true, options)
	if err != nil {
		applyErr, ok := err.(*applyFailed)
		if ok && applyErr.reason == reasonNumChanged {
			if len(applyErr.monitors) == 1 {
				setDelaySwitch()
				return nil
			}
		}
	}

	return err
}

func getSwitchModeOptions(mode byte, name string) applyOptions {
	options := applyOptions{
		// 替代之前的 modeChanged
		optionDisableCrtc: true,
	}
	if mode == DisplayModeOnlyOne && name != "" {
		options[optionOnlyOne] = name
	}
	return options
}

func (m *Manager) setDisplayMode(mode byte) {
	m.setPropDisplayMode(mode)
	m.sysConfig.Config.DisplayMode = mode
}

func (m *Manager) applyConcatScreen() error {
	if _useWayland {
		return errors.New("concat screen not supported on wayland")
	}

	monitors := m.getConnectedMonitors()
	if len(monitors) < 2 {
		return errors.New("need at least 2 connected monitors for concat screen")
	}

	var outputNames []string
	for _, mon := range monitors {
		if mon.Enabled {
			outputNames = append(outputNames, mon.Name)
		}
	}
	if len(outputNames) < 2 {
		return errors.New("need at least 2 enabled monitors for concat screen")
	}

	if err := m.mm.setConcatScreen(outputNames); err != nil {
		return err
	}

	m.PropsMu.Lock()
	m.setConcatScreenEnabled(true)
	m.PropsMu.Unlock()
	return nil
}

func (m *Manager) removeConcatScreen() error {
	if _useWayland {
		return errors.New("concat screen not supported on wayland")
	}

	if err := m.mm.deleteConcatScreen(); err != nil {
		logger.Warning("deleteConcatScreen failed:", err)
		return err
	}

	m.PropsMu.Lock()
	m.setConcatScreenEnabled(false)
	m.PropsMu.Unlock()
	return nil
}

func (m *Manager) setConcatScreenEnabled(enabled bool) (changed bool) {
	if m.ConcatScreenEnabled != enabled {
		m.ConcatScreenEnabled = enabled
		_ = m.service.EmitPropertyChanged(m, "ConcatScreenEnabled", enabled)
		return true
	}
	return false
}

func (m *Manager) save() (err error) {
	if m.getInApply() {
		logger.Debug("no save, in apply")
		return nil
	}

	m.PropsMu.RLock()
	if !m.HasChanged {
		m.PropsMu.RUnlock()
		logger.Debug("no save, no changed")
		return nil
	}
	m.PropsMu.RUnlock()

	logger.Debug("save")
	monitorMap := m.cloneMonitorMap()
	monitors := getConnectedMonitors(monitorMap)
	if len(monitors) == 0 {
		err = errors.New("no monitor connected")
		return
	}
	monitorsId := monitors.getMonitorsId()

	screenCfg := m.getSysScreenConfig(monitorsId)

	configs := m.futureConfig.getConfigs(monitorsId)
	if len(configs) == 0 {
		logger.Debug("no save, no config")
		return
	}
	if len(monitors) == 1 {
		screenCfg.setSingleMonitorConfigs(configs)
		if builtin := m.getBuiltinMonitor(); builtin != nil && builtin.ID != monitors[0].ID {
			builtin.PropsMu.RLock()
			closed := builtin.lidClosed
			builtin.PropsMu.RUnlock()
			if closed {
				screenCfg.LidClosedConfigured = true
			}
		}
	} else {
		uuid := getOnlyOneMonitorUuid(m.DisplayMode, monitors)
		screenCfg.setMonitorConfigs(m.DisplayMode, uuid, configs)
	}
	m.setSysScreenConfig(monitorsId, screenCfg)

	err = m.saveSysConfig("save")
	if err != nil {
		return err
	}
	m.markClean()
	return nil
}

func (m *Manager) markClean() {
	logger.Debug("markClean")
	m.monitorMapMu.Lock()
	for _, monitor := range m.monitorMap {
		monitor.PropsMu.Lock()
		monitor.backup = nil
		monitor.changes = nil
		monitor.PropsMu.Unlock()
	}
	m.monitorMapMu.Unlock()

	m.PropsMu.Lock()
	m.setPropHasChanged(false)
	m.PropsMu.Unlock()

	m.futureConfig.clear()
}

type monitorsFutureConfig struct {
	mu         sync.Mutex
	monitorsId monitorsId
	configs    SysMonitorConfigs
}

func (mfc *monitorsFutureConfig) clear() {
	mfc.mu.Lock()
	defer mfc.mu.Unlock()

	mfc.monitorsId = monitorsId{}
	mfc.configs = nil
}

func (mfc *monitorsFutureConfig) setConfigs(monitorsId monitorsId, configs SysMonitorConfigs) {
	mfc.mu.Lock()
	defer mfc.mu.Unlock()

	mfc.monitorsId = monitorsId
	mfc.configs = configs.clone()
}

func (mfc *monitorsFutureConfig) getConfigs(monitorsId monitorsId) SysMonitorConfigs {
	mfc.mu.Lock()
	defer mfc.mu.Unlock()

	if mfc.monitorsId != monitorsId {
		return nil
	}

	return mfc.configs.clone()
}

func (m *Manager) applyChanges() error {
	if m.getInApply() {
		logger.Debug("no apply changes, in apply")
		return nil
	}

	m.PropsMu.RLock()
	if !m.HasChanged {
		m.PropsMu.RUnlock()
		logger.Debug("no apply changes, no changed")
		return nil
	}
	m.PropsMu.RUnlock()

	monitorMap := m.cloneMonitorMap()
	monitors := getConnectedMonitors(monitorMap)
	monitorsId := monitors.getMonitorsId()

	configs := m.getSuitableSysMonitorConfigs(m.DisplayMode, monitorsId, monitors)
	for _, config := range configs {
		monitor := monitors.GetByUuid(config.UUID)
		if monitor == nil {
			continue
		}
		config.modify(monitor.changes)
	}

	err := m.applySysMonitorConfigs(DisplayModeInvalid, monitorsId, monitorMap, configs, nil)
	if err != nil {
		logger.Warning("[applyChanges] apply sys monitor configs failed:", err)
		m.futureConfig.clear()
	} else {
		m.futureConfig.setConfigs(monitorsId, configs)
	}
	// 分辨率/位置变更时自动退出跨屏拼接
	m.PropsMu.RLock()
	concatEnabled := m.ConcatScreenEnabled
	m.PropsMu.RUnlock()
	if concatEnabled {
		if err := m.removeConcatScreen(); err != nil {
			logger.Warning("applyChanges: failed to remove concat screen:", err)
		}
	}

	return err
}

func (m *Manager) resetChangesWithoutApply() {
	m.PropsMu.Lock()
	if !m.HasChanged {
		m.PropsMu.Unlock()
		return
	}
	m.setPropHasChanged(false)
	m.PropsMu.Unlock()

	m.monitorMapMu.Lock()
	for _, monitor := range m.monitorMap {
		monitor.resetChanges()
	}
	m.monitorMapMu.Unlock()
}

func (m *Manager) getConnectedMonitors() Monitors {
	m.monitorMapMu.Lock()
	defer m.monitorMapMu.Unlock()
	return getConnectedMonitors(m.monitorMap)
}

func (m *Manager) getEffectiveOutputNames() ([]string, error) {
	if _useWayland {
		return nil, errors.New("not supported on wayland")
	}

	if m.xConn == nil {
		return nil, errors.New("x connection not available")
	}

	rootWindow := m.xConn.GetDefaultScreen().Root
	cookie := randr.GetMonitors(m.xConn, rootWindow, true)
	reply, err := cookie.Reply(m.xConn)
	if err != nil {
		return nil, fmt.Errorf("GetMonitors failed: %w", err)
	}
	var names []string
	for i := range reply.Monitors {
		atom := reply.Monitors[i].Name
		if atom == 0 {
			continue
		}
		name, err := m.xConn.GetAtomName(atom)
		if err != nil || name == "" {
			continue
		}
		names = append(names, name)
	}
	return names, nil
}

func (m *Manager) cloneMonitorMap() map[uint32]*Monitor {
	m.monitorMapMu.Lock()
	defer m.monitorMapMu.Unlock()

	return m.cloneMonitorMapNoLock()
}

func (m *Manager) cloneMonitorMapNoLock() map[uint32]*Monitor {
	result := make(map[uint32]*Monitor, len(m.monitorMap))
	for id, monitor := range m.monitorMap {
		result[id] = monitor.clone()
	}
	return result
}

func (m *Manager) applySysMonitorConfigs(mode byte, monitorsId monitorsId, monitorMap map[uint32]*Monitor, configs SysMonitorConfigs, options applyOptions) error {
	if logger.GetLogLevel() == log.LevelDebug {
		logger.Debugf("applySysMonitorConfigs configs: %s, options: %v", spew.Sdump(configs), options)
	}

	// 验证配置
	enabledCount := 0
	for _, config := range configs {
		if config.Enabled {
			enabledCount++
		}
	}
	if enabledCount == 0 {
		return errors.New("invalid configs: no enabled monitor")
	}

	var primaryMonitorID uint32
	var enabledMonitors []*Monitor
	for _, monitor := range monitorMap {
		monitorCfg := configs.getByUuid(monitor.uuid)
		if monitorCfg == nil {
			logger.Debug("disable monitor", monitor)
			monitor.Enabled = false
		} else {
			if monitorCfg.Enabled {
				logger.Debug("enable monitor", monitor)
				if monitorCfg.Primary {
					primaryMonitorID = monitor.ID
				}
				enabledMonitors = append(enabledMonitors, monitor)
				//所有可设置的值都设置为配置文件中的值
				monitor.X = monitorCfg.X
				monitor.Y = monitorCfg.Y
				monitor.Rotation = monitorCfg.Rotation
				monitor.Reflect = monitorCfg.Reflect

				// monitorCfg 中的宽和高是经过 rotation 调整的
				width := monitorCfg.Width
				height := monitorCfg.Height
				swapWidthHeightWithRotation(monitorCfg.Rotation, &width, &height)
				mode := monitor.selectMode(width, height, monitorCfg.RefreshRate)
				monitor.setModeNoEmitChanged(mode)
				monitor.Enabled = true
			} else {
				logger.Debug("disable monitor", monitor)
				monitor.Enabled = false
			}
		}
	}

	if primaryMonitorID == 0 {
		primaryMonitor := m.getDefaultPrimaryMonitor(enabledMonitors)
		if primaryMonitor != nil {
			primaryMonitorID = primaryMonitor.ID
		} else {
			logger.Warningf("failed to get default primary monitor, enabledMonitors: %v", enabledMonitors)
		}
	}

	// 对于 X 来说，这里是处理 crtc 设置
	err := m.apply(monitorsId, monitorMap, options, primaryMonitorID, mode)
	if err != nil {
		monitors := getConnectedMonitors(monitorMap)
		currentMonitorMap := m.cloneMonitorMap()
		currentMonitors := getConnectedMonitors(currentMonitorMap)
		if len(monitors) != len(currentMonitors) {
			return &applyFailed{reason: reasonNumChanged, monitors: currentMonitors}
		}
		return err
	}

	// NOTE: DisplayMode 属性改变信号应该在设置各个 Monitor 的属性之后，否则会引发前端 dcc 的 bug。
	if mode != DisplayModeInvalid {
		m.PropsMu.Lock()
		m.setPropDisplayMode(mode)
		m.PropsMu.Unlock()
	}

	// 不能放在线程中设置亮度，因为后续在设置色温的时候亮度可能还没有设置完成，这时亮度的属性值还没有真正的改变
	// cfg的值没有设置到monitorMap中，后面再设置色温的时候拿到的monitorMap中的亮度值就是错误的。
	// TODO：色温和设置亮度都调用了setBrightness的接口，逻辑重复了，需要优化。
	for _, config := range configs {
		if config.Enabled {
			// 如果开启了自动亮度且当前处理的是内置显示器，则直接查询 AmbientBrightness1 的当前状态：
			// - 推荐服务 Active 且推荐值有效 → 用推荐亮度，跳过旧配置亮度；
			// - 推荐服务暂不可用 → 用旧配置亮度，等光感恢复后自动切换。
			builtin := m.getBuiltinMonitor()
			if builtin != nil && builtin.Name == config.Name {
				ambientState := m.queryAmbientStateSync()
				if ambientState.Enabled && ambientState.State == ambientBrightnessStateActive &&
					ambientState.Supported && isValidRecommendedBrightness(ambientState.RecommendedBrightness) {
					logger.Debugf("[AutoBrightness] init: use recommended brightness %.3f for %s (ambient State=%q)",
						ambientState.RecommendedBrightness, config.Name, ambientState.State)
					err := m.setBrightness(config.Name, scaleBrightness(ambientState.RecommendedBrightness, m.getBrightnessScale()))
					if err != nil {
						logger.Warningf("[AutoBrightness] init: failed to set recommended brightness for %s: %v", config.Name, err)
					}
					continue
				}
				if ambientState.Enabled {
					logger.Debugf("[AutoBrightness] init: ambient enabled but not ready (state=%q supp=%v rec=%.3f), fallback to saved brightness for %s",
						ambientState.State, ambientState.Supported, ambientState.RecommendedBrightness, config.Name)
				} else {
					logger.Debugf("[AutoBrightness] init: ambient disabled, use saved brightness for %s", config.Name)
				}
			}

			// 配置中保存的即屏幕实际显示值，直接恢复
			err := m.setBrightness(config.Name, config.Brightness)
			if err != nil {
				logger.Warningf("call setBrightness err: %v, config.Name: %s", err, config.Name)
				monitors := m.getConnectedMonitors()
				monitor := monitors.GetByUuid(config.UUID)
				// 插拔过程中存在异常monitor空
				if monitor == nil {
					logger.Warning("call GetByUuid failed: ", config.UUID)
					continue
				}

				err := m.setBrightness(monitor.Name, config.Brightness)
				if err != nil {
					logger.Warningf("call setBrightness err: %v, monitor.Name: %s", err, monitor.Name)
				}
			}
		}
	}
	m.syncPropBrightness()

	// NOTE: Primary 和 PrimaryRect 属性改变信号应该在 DisplayMode 属性改变之后，否则会引发前端 dcc 的 bug。
	err = m.mm.setMonitorPrimary(primaryMonitorID)
	if err != nil {
		logger.Warning(err)
	}

	m.applyLidScale(monitorMap)

	return nil
}

type applyFailed struct {
	reason   string
	err      error
	monitors Monitors
}

const (
	reasonNumChanged = "number of connected monitors changed"
)

func (err *applyFailed) Error() string {
	return fmt.Sprintf("apply failed, reason: %v, original error: %v", err.reason, err.err)
}

// getInheritedPrimaryMonitor 返回复制模式要沿用的主屏，即扩展模式的主屏：
// 优先取该显示器组合在扩展模式下保存的主屏；其次取当前主屏，但仅显示模式下的当前主屏
// 是用户选中的那块唯一显示器，不代表扩展模式主屏，不能作为继承源。
// 都取不到时返回 nil，由调用方回落到默认规则或保留已保存的主屏。
func (m *Manager) getInheritedPrimaryMonitor(monitorsId monitorsId, monitors Monitors) *Monitor {
	for _, config := range m.getSysScreenConfig(monitorsId).getMonitorConfigs(DisplayModeExtend, "") {
		if !config.Primary {
			continue
		}
		if monitor := monitors.GetByUuid(config.UUID); monitor != nil {
			return monitor
		}
		break
	}

	m.PropsMu.RLock()
	mode, name := m.DisplayMode, m.Primary
	m.PropsMu.RUnlock()

	if mode == DisplayModeOnlyOne || name == "" {
		return nil
	}
	return monitors.GetByName(name)
}

func (m *Manager) getDefaultPrimaryMonitor(monitors []*Monitor) *Monitor {
	if len(monitors) == 0 {
		return nil
	}
	builtinMonitor := m.getBuiltinMonitor()
	if builtinMonitor != nil && Monitors(monitors).GetById(builtinMonitor.ID) != nil {
		return builtinMonitor
	}

	monitor := m.getPriorMonitor(monitors)
	return monitor
}

func (m *Manager) getMonitorConnectTime(name string) time.Time {
	m.sysConfig.mu.Lock()
	defer m.sysConfig.mu.Unlock()
	return m.sysConfig.Config.Cache.ConnectTime[name]
}

// getPriorMonitor 获取优先级最高的显示器，用于作为主屏。
func (m *Manager) getPriorMonitor(monitors []*Monitor) *Monitor {
	if len(monitors) == 0 {
		return nil
	}
	sort.Slice(monitors, func(i, j int) bool {
		mi := monitors[i]
		mj := monitors[j]

		pi := getPortPriority(mi.Name)
		pj := getPortPriority(mj.Name)

		// 多字段排序
		// 按优先级从小到大排序，如果优先级相同，按最后连接时间从早到晚排序。
		if pi == pj {
			ti := m.getMonitorConnectTime(mi.Name)
			tj := m.getMonitorConnectTime(mj.Name)
			return ti.Before(tj)
		}
		return pi < pj
	})
	return monitors[0]
}

// getPortType 根据显示器名称判断出端口类型，比如 vga，hdmi，edp 等。
func getPortType(name string) string {
	i := strings.IndexRune(name, '-')
	if i != -1 {
		name = name[0:i]
	}
	return strings.ToLower(name)
}

func getPortPriority(name string) int {
	portType := getPortType(name)
	p, ok := _monitorTypePriority[portType]
	if ok {
		return p
	}
	return priorityOther
}

func (m *Manager) getMonitorsId() monitorsId {
	return getConnectedMonitors(m.cloneMonitorMap()).getMonitorsId()
}

// updatePropMonitors 把所有已连接显示器的对象路径设置到 Manager 的 Monitors 属性。
func (m *Manager) updatePropMonitors() {
	monitors := m.getConnectedMonitors()
	paths := monitors.getPaths()
	logger.Debug("update prop Monitors:", paths)
	m.PropsMu.Lock()
	m.setPropMonitors(paths)
	m.PropsMu.Unlock()
}

func (m *Manager) newTouchscreen(path dbus.ObjectPath) (*Touchscreen, error) {
	t, err := inputdevices.NewTouchscreen(m.sysBus, path)
	if err != nil {
		return nil, err
	}

	touchscreen := &Touchscreen{
		path: path,
	}
	touchscreen.Name, _ = t.Name().Get(0)
	touchscreen.DeviceNode, _ = t.DevNode().Get(0)
	touchscreen.Serial, _ = t.Serial().Get(0)
	touchscreen.UUID, _ = t.UUID().Get(0)
	touchscreen.outputName, _ = t.OutputName().Get(0)
	touchscreen.width, _ = t.Width().Get(0)
	touchscreen.height, _ = t.Height().Get(0)

	touchscreen.busType = BusTypeUnknown
	busType, _ := t.BusType().Get(0)
	if strings.ToLower(busType) == "usb" {
		touchscreen.busType = BusTypeUSB
	}

	getXTouchscreenInfo(touchscreen)
	if touchscreen.Id == 0 {
		return nil, xerrors.New("no matched touchscreen ID")
	}

	return touchscreen, nil
}

func (m *Manager) removeTouchscreenByIdx(i int) {
	if len(m.Touchscreens) > i {
		// see https://github.com/golang/go/wiki/SliceTricks
		m.Touchscreens[i] = m.Touchscreens[len(m.Touchscreens)-1]
		m.Touchscreens[len(m.Touchscreens)-1] = nil
		m.Touchscreens = m.Touchscreens[:len(m.Touchscreens)-1]
	}

	m.TouchscreensV2 = m.Touchscreens
}

func (m *Manager) removeTouchscreenByPath(path dbus.ObjectPath) {
	touchScreenUUID := ""
	i := -1
	for index, v := range m.Touchscreens {
		if v.path == path {
			i = index
			touchScreenUUID = v.UUID
		}
	}

	if i == -1 {
		return
	}

	if touchScreenUUID != "" {
		m.touchScreenDialogMutex.RLock()
		existCmd, ok := m.touchScreenDialogMap[touchScreenUUID]
		m.touchScreenDialogMutex.RUnlock()
		if ok && existCmd != nil && existCmd.Process != nil {
			if existCmd.ProcessState == nil {
				logger.Debug("to kill process of touchScreenDialog.")
				err := existCmd.Process.Kill()
				if err != nil {
					logger.Warning("failed to kill process of touchScreenDialog, error:", err)
				}
			}
		}
	}

	m.removeTouchscreenByIdx(i)
}

func (m *Manager) removeTouchscreenByDeviceNode(deviceNode string) {
	i := -1
	for idx, v := range m.Touchscreens {
		if v.DeviceNode == deviceNode {
			i = idx
			break
		}
	}

	if i == -1 {
		return
	}

	m.removeTouchscreenByIdx(i)
}

func (m *Manager) initTouchscreens() {
	// Start cooldown timer for touchscreen dialog
	// Wait for window manager to be ready before showing dialogs
	logger.Debugf("initTouchscreens: start %ds cooldown for touchscreen dialog", touchscreenDialogCooldownSeconds)
	m.touchScreenDialogDelayTimer = time.AfterFunc(touchscreenDialogCooldownSeconds*time.Second, func() {
		m.touchScreenDialogMutex.Lock()
		m.touchScreenDialogReady = true
		m.touchScreenDialogMutex.Unlock()
		logger.Debug("initTouchscreens: cooldown ended, touchscreen dialog ready")
		// Show dialogs for touchscreens without config
		m.showTouchscreenDialogs()
	})

	_, err := m.dbusDaemon.ConnectNameOwnerChanged(func(name, oldOwner, newOwner string) {
		if name == m.inputDevices.ServiceName_() && newOwner == "" {
			m.setPropTouchscreens(nil)
			m.setPropTouchscreensV2(nil)
		}
	})
	if err != nil {
		logger.Warning(err)
	}

	_, err = m.inputDevices.ConnectTouchscreenAdded(func(path dbus.ObjectPath) {
		getDeviceInfos(true)

		// 通过 path 删除重复设备
		m.removeTouchscreenByPath(path)

		touchscreen, err := m.newTouchscreen(path)
		if err != nil {
			logger.Warning(err)
			return
		}

		// 若设备已存在，删除并重新添加
		m.removeTouchscreenByDeviceNode(touchscreen.DeviceNode)

		m.Touchscreens = append(m.Touchscreens, touchscreen)
		m.TouchscreensV2 = m.Touchscreens

		m.emitPropChangedTouchscreens(m.Touchscreens)
		m.emitPropChangedTouchscreensV2(m.Touchscreens)

		m.handleTouchscreenChanged()
		m.showTouchscreenDialogs()
	})
	if err != nil {
		logger.Warning(err)
	}

	_, err = m.inputDevices.ConnectTouchscreenRemoved(func(path dbus.ObjectPath) {
		m.removeTouchscreenByPath(path)
		m.emitPropChangedTouchscreens(m.Touchscreens)
		m.emitPropChangedTouchscreensV2(m.Touchscreens)
		m.handleTouchscreenChanged()
		m.showTouchscreenDialogs()
	})
	if err != nil {
		logger.Warning(err)
	}

	touchscreens, err := m.inputDevices.Touchscreens().Get(0)
	if err != nil {
		logger.Warning(err)
		return
	}

	getDeviceInfos(true)
	for _, p := range touchscreens {
		touchscreen, err := m.newTouchscreen(p)
		if err != nil {
			logger.Warning(err)
			continue
		}

		m.Touchscreens = append(m.Touchscreens, touchscreen)
	}
	m.TouchscreensV2 = m.Touchscreens

	m.emitPropChangedTouchscreens(m.Touchscreens)
	m.emitPropChangedTouchscreensV2(m.Touchscreens)

	m.initTouchMap()
	m.handleTouchscreenChanged()
	m.showTouchscreenDialogs()
}

func (m *Manager) initTouchMap() {
	m.touchscreenMap = make(map[string]touchscreenMapValue)
	m.TouchMap = make(map[string]string)
	m.touchScreenDialogMap = make(map[string]*exec.Cmd)

	value := m.getMapOutput()
	if len(value) == 0 {
		return
	}

	err := jsonUnmarshal(value, &m.touchscreenMap)
	if err != nil {
		logger.Warningf("[initTouchMap] unmarshal (%s) failed: %v",
			value, err)
		return
	}

	for touchUUID, v := range m.touchscreenMap {
		for _, t := range m.Touchscreens {
			if t.UUID == touchUUID {
				m.TouchMap[t.UUID] = v.OutputName
				break
			}
		}
	}
}

func (m *Manager) doSetTouchMap(monitor0 *Monitor, touchUUID string) error {
	touchIDs := make([]int32, 0)
	for _, touchscreen := range m.Touchscreens {
		if touchscreen.UUID != touchUUID {
			continue
		}

		touchIDs = append(touchIDs, touchscreen.Id)
	}
	if len(touchIDs) == 0 {
		return fmt.Errorf("invalid touchscreen: %s", touchUUID)
	}

	ignoreGestureFunc := func(id int32, ignore bool) {
		hasNode := dxutil.IsPropertyExist(id, "Device Node")
		if hasNode {
			data, item := dxutil.GetProperty(id, "Device Node")
			node := string(data[:item])

			gestureObj := dgesture.NewGesture(m.sysBus)
			gestureObj.SetInputIgnore(0, node, ignore)
		}
	}

	if monitor0.Enabled {
		matrix := genTransformationMatrix(monitor0.X, monitor0.Y, monitor0.Width, monitor0.Height, monitor0.Rotation|monitor0.Reflect)

		for _, touchID := range touchIDs {
			dxTouchscreen, err := dxinput.NewTouchscreen(touchID)
			if err != nil {
				logger.Warning(err)
				continue
			}
			logger.Debugf("matrix: %v, touchscreen: %s(%d)", matrix, touchUUID, touchID)

			err = dxTouchscreen.Enable(true)
			if err != nil {
				logger.Warning(err)
				continue
			}
			ignoreGestureFunc(dxTouchscreen.Id, false)

			err = dxTouchscreen.SetTransformationMatrix(matrix)
			if err != nil {
				logger.Warning(err)
				continue
			}
		}
	} else {
		for _, touchID := range touchIDs {
			dxTouchscreen, err := dxinput.NewTouchscreen(touchID)
			if err != nil {
				logger.Warning(err)
				continue
			}
			logger.Debugf("touchscreen %s(%d) disabled", touchUUID, touchID)
			ignoreGestureFunc(dxTouchscreen.Id, true)
			err = dxTouchscreen.Enable(false)
			if err != nil {
				logger.Warning(err)
				continue
			}
		}
	}

	return nil
}

func (m *Manager) updateTouchscreenMap(outputName string, touchUUID string, auto bool) {
	var err error

	m.touchscreenMap[touchUUID] = touchscreenMapValue{
		OutputName: outputName,
		Auto:       auto,
	}
	err = m.setMapOutput(jsonMarshal(m.touchscreenMap))
	if err != nil {
		logger.Warning(err)
	}

	logger.Debugf("updateTouchscreenMap: %s -> %s", touchUUID, outputName)
	m.TouchMap[touchUUID] = outputName
	err = m.emitPropChangedTouchMap(m.TouchMap)
	if err != nil {
		logger.Warning("failed to emit TouchMap PropChanged:", err)
	}
}

func (m *Manager) pureUpdateTouchMap(outputName string, touchUUID string) {
	logger.Debugf("pureUpdateTouchMap: %s -> %s", touchUUID, outputName)
	m.PropsMu.Lock()
	defer m.PropsMu.Unlock()

	m.TouchMap[touchUUID] = outputName
	m.emitPropChangedTouchMap(m.TouchMap)
}

func (m *Manager) associateTouch(monitor *Monitor, touchUUID string, auto bool) error {
	m.PropsMu.Lock()
	defer m.PropsMu.Unlock()

	if v, ok := m.touchscreenMap[touchUUID]; ok && v.OutputName == monitor.Name {
		return nil
	}

	err := m.doSetTouchMap(monitor, touchUUID)
	if err != nil {
		logger.Warning("[AssociateTouch] set failed:", err)
		return err
	}

	m.updateTouchscreenMap(monitor.Name, touchUUID, auto)

	return nil
}

func (m *Manager) loadUserConfig() error {
	content, err := os.ReadFile(userConfigFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var cfg UserConfig
	err = json.Unmarshal(content, &cfg)
	if err != nil {
		return err
	}
	cfg.fix()
	m.userConfig = cfg
	return nil
}

func (m *Manager) saveUserConfig() error {
	m.userCfgMu.Lock()
	defer m.userCfgMu.Unlock()
	return m.saveUserConfigNoLock()
}

func (m *Manager) saveUserConfigNoLock() error {
	if _greeterMode {
		return nil
	}

	m.userConfig.Version = userConfigVersion
	if logger.GetLogLevel() == log.LevelDebug {
		if m.debugOpts.printSaveCfgDetail {
			logger.Debug("saveUserConfig", spew.Sdump(m.userConfig))
		} else {
			logger.Debug("saveUserConfig")
		}
	}
	content, err := json.Marshal(m.userConfig)
	if err != nil {
		return err
	}
	dir := filepath.Dir(userConfigFile)
	err = os.MkdirAll(dir, 0755)
	if err != nil {
		return err
	}

	filename := userConfigFile + ".new"
	err = os.WriteFile(filename, content, 0644)
	if err != nil {
		return err
	}
	err = os.Rename(filename, userConfigFile)
	return err
}

func (m *Manager) loadSysConfig() {
	cfg, err := m.getSysConfig()
	if err != nil {
		logger.Warning(err)
		// 修正一下空配置
		m.sysConfig.fix()
	} else {
		m.sysConfig.copyFrom(cfg)
	}
}

func (c *SysRootConfig) fix() {
	cfg := &c.Config
	// 默认显示模式为复制模式
	if cfg.DisplayMode == DisplayModeUnknown || cfg.DisplayMode == DisplayModeCustom {
		cfg.DisplayMode = DisplayModeMirror
	}
	for _, screenConfig := range cfg.Screens {
		screenConfig.fix()
	}
}

// 无需对结果再次地调用 fix 方法
func (m *Manager) getSysConfig() (*SysRootConfig, error) {
	cfgJson, err := m.sysDisplay.GetConfig(0)
	if err != nil {
		return nil, err
	}
	var rootCfg SysRootConfig
	err = jsonUnmarshal(cfgJson, &rootCfg)
	if err != nil {
		return nil, err
	}
	rootCfg.fix()
	return &rootCfg, nil
}

// saveSysConfig 保存系统级配置
func (m *Manager) saveSysConfig(reason string) error {
	m.sysConfig.mu.Lock()
	defer m.sysConfig.mu.Unlock()

	err := m.saveSysConfigNoLock(reason)
	return err
}

type debugOptions struct {
	printSaveCfgDetail bool
}

func (m *Manager) initDebugOptions() {
	m.debugOpts.printSaveCfgDetail = os.Getenv("DISPLAY_PRINT_SAVE_CFG_DETAIL") == "1"
}

func (m *Manager) saveSysConfigNoLock(reason string) error {
	if _greeterMode {
		return nil
	}

	m.sysConfig.UpdateAt = time.Now().Format(time.RFC3339Nano)
	m.sysConfig.Version = sysConfigVersion

	if logger.GetLogLevel() == log.LevelDebug {
		if m.debugOpts.printSaveCfgDetail {
			logger.Debugf("saveSysConfig reason: %s, sysConfig: %s", reason, spew.Sdump(&m.sysConfig))
		} else {
			logger.Debugf("saveSysConfig reason: %s", reason)
		}
	}

	cfgJson := jsonMarshal(&m.sysConfig)
	err := m.sysDisplay.SetConfig(0, cfgJson)
	return err
}

func (m *Manager) setMonitorFillMode(monitor *Monitor, fillMode string) error {
	m.setFillModeMu.Lock()
	defer m.setFillModeMu.Unlock()

	if len(monitor.AvailableFillModes) == 0 {
		return errors.New("monitor do not support set fill mode")
	}

	m.sysConfig.mu.Lock()
	cfg := &m.sysConfig.Config
	fillModeKey := monitor.generateFillModeKey()
	if fillMode == "" {
		fillMode = cfg.FillModes[fillModeKey]
	}
	m.sysConfig.mu.Unlock()
	if fillMode == "" {
		fillMode = fillModeDefault
	}

	logger.Debugf("%v set fill mode %v", monitor, fillMode)

	err := m.mm.setMonitorFillMode(monitor, fillMode)
	if err != nil {
		return err
	}

	m.sysConfig.mu.Lock()
	if cfg.FillModes == nil {
		cfg.FillModes = make(map[string]string)
	}
	cfg.FillModes[fillModeKey] = fillMode
	err = m.saveSysConfigNoLock("fill mode changed")
	m.sysConfig.mu.Unlock()

	return err
}

func (m *Manager) showTouchscreenDialog(touchScreenUUID string) error {
	m.touchScreenDialogMutex.RLock()
	existCmd, ok := m.touchScreenDialogMap[touchScreenUUID]
	m.touchScreenDialogMutex.RUnlock()
	if ok && existCmd != nil {
		// 已经存在dialog，不重复打开dialog
		logger.Debug("showTouchscreenDialog failed, touchScreen is existed:", touchScreenUUID)
		return nil
	}

	cmd := exec.Command(cmdTouchscreenDialogBin, touchScreenUUID)

	err := cmd.Start()
	if err != nil {
		return err
	}

	m.touchScreenDialogMutex.Lock()
	m.touchScreenDialogMap[touchScreenUUID] = cmd
	m.touchScreenDialogMutex.Unlock()

	go func() {
		err = cmd.Wait()
		if err != nil {
			logger.Debug(err)
		}
		m.touchScreenDialogMutex.Lock()
		if _, ok := m.touchScreenDialogMap[touchScreenUUID]; ok {
			delete(m.touchScreenDialogMap, touchScreenUUID)
		}
		m.touchScreenDialogMutex.Unlock()
	}()
	return nil
}

func (m *Manager) handleTouchscreenChanged() {
	if m.getInApply() {
		logger.Debugf("handleTouchscreenChanged: skipped because Manager is in inApply state")
		return
	}

	logger.Debugf("touchscreens changed %#v", m.Touchscreens)

	monitors := m.getConnectedMonitors()

	if len(m.Touchscreens) == 1 && len(monitors) == 1 {
		m.associateTouch(monitors[0], m.Touchscreens[0].UUID, true)
	}

	for _, touch := range m.Touchscreens {
		// 有配置，直接使配置生效
		if v, ok := m.touchscreenMap[touch.UUID]; ok {
			monitor := monitors.GetByName(v.OutputName)
			if monitor != nil {
				logger.Debugf("assigned %s to %s, cfg", touch.UUID, v.OutputName)
				err := m.doSetTouchMap(monitor, touch.UUID)
				if err != nil {
					logger.Warning("failed to map touchscreen:", err)
				}
				m.pureUpdateTouchMap(monitor.Name, touch.UUID)
				continue
			}
		}

		if touch.outputName != "" {
			logger.Debugf("assigned %s to %s, WL_OUTPUT", touch.UUID, touch.outputName)
			monitor := monitors.GetByName(touch.outputName)
			if monitor == nil {
				logger.Warning("WL_OUTPUT not found")
				continue
			}
			err := m.associateTouch(monitor, touch.UUID, true)
			if err != nil {
				logger.Warning(err)
			}
			continue
		}

		// 物理大小匹配
		assigned := false
		for _, monitor := range monitors {
			logger.Debugf("monitor %s w %d h %d, touch %s w %d h %d",
				monitor.Name, monitor.MmWidth, monitor.MmHeight,
				touch.UUID, uint32(math.Round(touch.width)), uint32(math.Round(touch.height)))

			if monitor.MmWidth == uint32(math.Round(touch.width)) && monitor.MmHeight == uint32(math.Round(touch.height)) {
				logger.Debugf("assigned %s to %s, phy size", touch.UUID, monitor.Name)
				err := m.associateTouch(monitor, touch.UUID, true)
				if err != nil {
					logger.Warning(err)
				}
				assigned = true
				break
			}
		}
		if assigned {
			continue
		}

		// 有内置显示器，且触摸屏不是通过 USB 连接，关联内置显示器
		if m.builtinMonitor != nil {
			if touch.busType != BusTypeUSB {
				logger.Debugf("assigned %s to %s, builtin", touch.UUID, m.builtinMonitor.Name)
				err := m.associateTouch(m.builtinMonitor, touch.UUID, true)
				if err != nil {
					logger.Warning(err)
				}
				continue
			}
		}

		// 关联主显示器，不保存主显示器不保存配置，并显示配置 Dialog
		monitor := monitors.GetByName(m.Primary)
		if monitor == nil {
			logger.Warningf("primary output %s not found", m.Primary)
		} else {
			err := m.doSetTouchMap(monitor, touch.UUID)
			if err != nil {
				logger.Warning("failed to map touchscreen:", err)
			}
			m.pureUpdateTouchMap(monitor.Name, touch.UUID)
		}
	}

	m.cleanupStaleTouchMap()
}

// cleanupStaleTouchMap removes stale touchscreen mappings from TouchMap
func (m *Manager) cleanupStaleTouchMap() {
	m.PropsMu.Lock()
	defer m.PropsMu.Unlock()

	// Build set of currently existing touchscreen UUIDs
	existingUUIDs := make(map[string]bool)
	for _, touch := range m.Touchscreens {
		existingUUIDs[touch.UUID] = true
	}

	// Check and remove UUIDs that no longer exist in TouchMap
	updated := false
	for touchUUID := range m.TouchMap {
		if !existingUUIDs[touchUUID] {
			logger.Debugf("remove stale touchscreen UUID from TouchMap: %s", touchUUID)
			delete(m.TouchMap, touchUUID)
			updated = true
		}
	}

	// Emit property changed signal if any deletion occurred
	if updated {
		err := m.emitPropChangedTouchMap(m.TouchMap)
		if err != nil {
			logger.Warning("failed to emit TouchMap PropChanged:", err)
		}
	}
}

/* 根据从内核获取的屏幕的初始状态(屏幕的方向)，旋转桌面到对应的方向 */
func (m *Manager) initScreenRotation() {
	if m.sensorProxy == nil {
		m.sensorProxy = m.sysBus.Object(sensorProxyInterface, sensorProxyPath)
	}

	screenRatationStatus := "normal"
	if m.sensorProxy != nil {
		err := m.sensorProxy.Call(sensorProxyGetScreenStatus, 0).Store(&screenRatationStatus)
		if err != nil {
			logger.Warning("failed to get screen rotation status", err)
			return
		}

		startBuildInScreenRotationMutex.Lock()
		defer startBuildInScreenRotationMutex.Unlock()
		rotationRotate, ok := rotationScreenValue[strings.TrimSpace(screenRatationStatus)]
		if ok {
			m.startBuildInScreenRotation(rotationRotate)
		}
	}
}

// showTouchscreenDialogs checks all connected touchscreens, if no mapping config exists, show OSD dialog.
func (m *Manager) showTouchscreenDialogs() {
	m.touchScreenDialogMutex.RLock()
	ready := m.touchScreenDialogReady
	m.touchScreenDialogMutex.RUnlock()

	if !ready {
		logger.Debug("showTouchscreenDialogs: skip, still in cooldown period")
		return
	}

	m.doShowTouchscreenDialogs()
}

// doShowTouchscreenDialogs actually shows dialogs for touchscreens without config.
func (m *Manager) doShowTouchscreenDialogs() {
	// Collect touchscreens that need configuration
	m.PropsMu.RLock()
	var touchscreensNeedConfig []*Touchscreen
	for _, touch := range m.Touchscreens {
		if _, ok := m.touchscreenMap[touch.UUID]; !ok {
			touchscreensNeedConfig = append(touchscreensNeedConfig, touch)
		}
	}
	m.PropsMu.RUnlock()

	// Show dialogs for touchscreens without config
	for _, touch := range touchscreensNeedConfig {
		logger.Debugf("cannot find touchscreen %s configuration, show touchscreen dialog", touch.UUID)
		err := m.showTouchscreenDialog(touch.UUID)
		if err != nil {
			logger.Warning("failed to show touchscreen dialog", err)
		}
	}
}

// syncPropBrightness 将亮度从每个显示器 monitor.Brightness 同步到 Manager 的属性 Brightness 中。
func (m *Manager) syncPropBrightness() {
	monitors := m.getConnectedMonitors()
	newMap := make(map[string]float64)
	for _, monitor := range monitors {
		newMap[monitor.Name] = monitor.Brightness
	}
	m.PropsMu.Lock()
	m.setPropBrightness(newMap)
	m.PropsMu.Unlock()
}

func (m *Manager) getRateFilterMap() RateFilterMap {
	data := make(RateFilterMap)
	jsonStr := m.getRateFilter()
	err := json.Unmarshal([]byte(jsonStr), &data)
	if err != nil {
		logger.Warning(err)
		return data
	}

	return data
}

func (m *Manager) listenRotateSignal() {
	systemBus, err := dbus.SystemBus()
	if err != nil {
		logger.Fatal(err)
	}

	err = systemBus.BusObject().AddMatchSignal(sensorProxyInterface, sensorProxySignalName,
		dbus.WithMatchObjectPath(sensorProxyPath), dbus.WithMatchSender(sensorProxyInterface)).Err
	if err != nil {
		logger.Fatal(err)
	}

	signalCh := make(chan *dbus.Signal, 10)
	m.sysBus.Signal(signalCh)
	go func() {
		var rotationScreenTimer *time.Timer
		rotateScreenValue := "normal"

		for sig := range signalCh {
			if sig.Path != sensorProxyPath || sig.Name != sensorProxySignal {
				continue
			}

			err = dbus.Store(sig.Body, &rotateScreenValue)
			if err != nil {
				logger.Warning("call dbus.Store err:", err)
				continue
			}

			if rotationScreenTimer == nil {
				rotationScreenTimer = time.AfterFunc(time.Millisecond*time.Duration(m.rotateScreenTimeDelay), func() {
					startBuildInScreenRotationMutex.Lock()
					defer startBuildInScreenRotationMutex.Unlock()
					rotationRotate, ok := rotationScreenValue[strings.TrimSpace(rotateScreenValue)]
					if ok {
						m.startBuildInScreenRotation(rotationRotate)
					}
				})
			} else {
				rotationScreenTimer.Reset(time.Millisecond * time.Duration(m.rotateScreenTimeDelay))
			}
		}
	}()
}

func (m *Manager) startBuildInScreenRotation(latestRotationValue uint16) {
	// 判断旋转信号值是否符合要求
	if latestRotationValue != randr.RotationRotate0 &&
		latestRotationValue != randr.RotationRotate90 &&
		latestRotationValue != randr.RotationRotate270 {
		logger.Warningf("get Rotation screen value failed: %d", latestRotationValue)
		return
	}

	if m.builtinMonitor != nil {
		err := m.builtinMonitor.SetRotation(latestRotationValue)
		if err != nil {
			logger.Warning("call SetRotation failed:", err)
			return
		}

		// 使旋转后配置生效
		err = m.ApplyChanges()
		if err != nil {
			logger.Warning("call ApplyChanges failed:", err)
			return
		}

		err = m.Save()
		if err != nil {
			logger.Warning("call Save failed:", err)
			return
		}

		m.builtinMonitor.setPropCurrentRotateMode(RotationFinishModeAuto)
	}
}

// wayland 下专用，更新屏幕宽高属性
func (m *Manager) updateScreenSize() {
	var screenWidth uint16
	var screenHeight uint16

	m.monitorMapMu.Lock()
	for _, monitor := range m.monitorMap {
		monitor.PropsMu.RLock()

		if !monitor.Enabled {
			monitor.PropsMu.RUnlock()
			continue
		}
		if screenWidth < uint16(monitor.X)+monitor.Width {
			screenWidth = uint16(monitor.X) + monitor.Width
		}
		if screenHeight < uint16(monitor.Y)+monitor.Height {
			screenHeight = uint16(monitor.Y) + monitor.Height
		}

		monitor.PropsMu.RUnlock()
	}
	m.monitorMapMu.Unlock()

	m.PropsMu.Lock()
	m.setPropScreenWidth(screenWidth)
	m.setPropScreenHeight(screenHeight)
	m.PropsMu.Unlock()
}

func getLspci() (string, error) {
	out, err := exec.Command("lspci").Output()
	return string(out), err
}

func (m *Manager) detectDrmSupportGamma() bool {
	return detectGammaSupport(getLspci, m.unsupportGammaDrmList, m.probeGammaSupport)
}

func (m *Manager) updateGammaSupport(supported bool) {
	m.PropsMu.Lock()
	defer m.PropsMu.Unlock()
	m.setPropSupportColorTemperature(!m.isVM && supported)
}

// 合并积压的 RandR 通知，不阻塞显示事件处理。
func (m *Manager) queueGammaSupportUpdate() {
	select {
	case m.gammaSupportUpdates <- struct{}{}:
	default:
	}
}

// 同一个工作循环串行探测，避免旧结果覆盖新结果；刷新不改变用户的色温设置。
func (m *Manager) watchGammaSupport(detect func() bool) {
	for {
		select {
		case <-m.gammaSupportCtx.Done():
			return
		case <-m.gammaSupportUpdates:
			supported := detect()
			if m.gammaSupportCtx.Err() != nil {
				return
			}
			m.updateGammaSupport(supported)
		}
	}
}

func detectGammaSupport(scanPCI func() (string, error), blacklist []string, probe func() bool) bool {
	lspciOut, err := scanPCI()
	if err != nil {
		// 扫描失败不能视为空设备列表，否则平台 GPU 回退会绕过黑名单。
		logger.Warning("detectGammaSupport: scan PCI devices failed:", err)
		return false
	}
	foundBlacklisted := false
	for _, info := range strings.Split(lspciOut, "\n") {
		isVGA := strings.Contains(info, "VGA")
		if !isVGA && !isAccelDisplayDevice(info) {
			continue
		}
		if isBlacklistedDisplay(info, blacklist) {
			foundBlacklisted = true
			continue
		}
		if isVGA {
			// 保留未命中黑名单的 VGA 设备的原有行为。
			return true
		}
	}
	if foundBlacklisted {
		// 没有可用 VGA 时，全局 RandR 探测无法确认输出属于哪块 PCI 显卡，
		// 因此不能让其他加速卡或黑名单设备报告的 gamma 大小覆盖黑名单。
		return false
	}
	// 加速类设备和非 PCI GPU（如 ARM SoC）都需要验证输出的 gamma 能力。
	return probe()
}

// accelDisplayClasses 为 lspci 中可能表示无输出加速卡的设备类关键字，
// 如双显卡机器上的 "3D controller"（NVIDIA 独显/Tesla）和部分设备的
// "Display controller"。这类设备不能仅凭存在即判定支持 gamma。
var accelDisplayClasses = []string{"3D controller", "Display controller"}

func isAccelDisplayDevice(lspciLine string) bool {
	lowLine := strings.ToLower(lspciLine)
	for _, class := range accelDisplayClasses {
		if strings.Contains(lowLine, strings.ToLower(class)) {
			return true
		}
	}
	return false
}

func isBlacklistedDisplay(lspciLine string, blacklist []string) bool {
	lowInfo := strings.ToLower(lspciLine)
	for _, drm := range blacklist {
		if strings.Contains(lowInfo, strings.ToLower(drm)) {
			return true
		}
	}
	return false
}

// probeGammaSupport 查询 RandR 输出的 CRTC gamma 表大小，
// 与 brightness.setOutputCrtcGamma 的前置检查保持一致。
// 已知黑名单由 detectGammaSupport 处理，不能仅凭 gamma 表大小解除。
// 输出尚未启用时，只探测这些输出可使用的 CRTC，避免把无输出加速卡判为支持。
func (m *Manager) probeGammaSupport() bool {
	if _useWayland || m.xConn == nil || !_hasRandr1d2 {
		return false
	}
	xConn := m.xConn
	root := xConn.GetDefaultScreen().Root
	var resources *randr.GetScreenResourcesReply
	var err error
	if _hasRandr1d3 {
		// RandR 1.3 起读取当前配置，避免每次显示事件刷新都触发硬件轮询。
		var current *randr.GetScreenResourcesCurrentReply
		current, err = randr.GetScreenResourcesCurrent(xConn, root).Reply(xConn)
		resources = (*randr.GetScreenResourcesReply)(current)
	} else {
		resources, err = randr.GetScreenResources(xConn, root).Reply(xConn)
	}
	if err != nil {
		logger.Warning("probeGammaSupport: get screen resources failed:", err)
		return false
	}
	return probeRandrGammaSupport(resources,
		func(output randr.Output) (*randr.GetOutputInfoReply, error) {
			return randr.GetOutputInfo(xConn, output, resources.ConfigTimestamp).Reply(xConn)
		},
		func(crtc randr.Crtc) (uint16, error) {
			gamma, err := randr.GetCrtcGammaSize(xConn, crtc).Reply(xConn)
			if err != nil {
				logger.Warningf("probeGammaSupport: get gamma size for crtc %v failed: %v", crtc, err)
				return 0, err
			}
			return gamma.Size, nil
		})
}

func probeRandrGammaSupport(resources *randr.GetScreenResourcesReply,
	getOutputInfo func(randr.Output) (*randr.GetOutputInfoReply, error),
	getGammaSize func(randr.Crtc) (uint16, error)) bool {
	var inactiveCrtcs []randr.Crtc
	canProbeInactive := true
	for _, output := range resources.Outputs {
		outputInfo, err := getOutputInfo(output)
		if err != nil || outputInfo.Status != randr.StatusSuccess {
			canProbeInactive = false
			continue
		}
		if outputInfo.Connection != randr.ConnectionConnected || outputInfo.Crtc == 0 {
			inactiveCrtcs = append(inactiveCrtcs, outputInfo.Crtcs...)
			continue
		}
		canProbeInactive = false
		size, err := getGammaSize(outputInfo.Crtc)
		if err != nil {
			continue
		}
		if size > 0 {
			return true
		}
	}
	// 仅在所有输出均未启用时回退；活动输出探测失败不能由其他 CRTC 代替。
	if !canProbeInactive {
		return false
	}
	for _, crtc := range inactiveCrtcs {
		if crtc == 0 {
			continue
		}
		size, err := getGammaSize(crtc)
		if err != nil {
			continue
		}
		if size > 0 {
			return true
		}
	}
	return false
}

// 从控制中心迁移过来计算屏幕缩放范围。此函数返回屏幕最大的缩放值
func calcMaxScaleFactor(width, height uint16) float64 {
	scaleFactors := []float64{1.0, 1.25, 1.5, 1.75, 2.0, 2.25, 2.5, 2.75, 3.0}

	// 用长边/短边计算，使结果与屏幕方向无关。90°/270° 旋转会交换 CRTC 的宽高，
	// 若直接按当前宽高计算，外接屏（如 1920×1080 旋转后变为 1080×1920）的宽仅
	// 1080，1080/1024≈1.05，会把可支持的最大缩放错误压低到 1.0，进而触发
	// tryToChangeScaleFactor 把用户已设置的缩放重置回 1.0。屏幕的物理像素总数与
	// 方向无关，因此应基于长/短边（即原始分辨率）来判断。
	w, h := width, height
	if w < h {
		w, h = h, w
	}

	maxWScale := float64(w) / 1024.0
	maxHScale := float64(h) / 768.0

	maxValue := 0.0
	if maxWScale < maxHScale {
		maxValue = maxWScale
	} else {
		maxValue = maxHScale
	}

	if maxValue > 3.0 {
		maxValue = 3.0
	}

	maxScale := 0.0
	for idx := 0; (float64(idx)*0.25 + 1.0) <= maxValue; idx++ {
		maxScale = scaleFactors[idx]
	}

	return maxScale
}

func (m *Manager) tryToChangeScaleFactor(monitorWidth, monitorHeight uint16) {
	// x 下拔掉显示器会触发更新操作，高宽均为0
	if monitorWidth == 0 || monitorHeight == 0 || !m.dsAutoChangeScaleEnabled {
		return
	}
	// 合盖初始化期间由最终显示配置统一设置缩放，避免中间分辨率事件覆盖结果。
	if m.lidDisplayResetPending() {
		return
	}
	if builtin := m.getBuiltinMonitor(); builtin != nil {
		m.userCfgMu.Lock()
		hasExternalScale := m.userConfig.LidScale != nil && m.userConfig.LidScale.ExternalUUID != ""
		m.userCfgMu.Unlock()
		builtin.PropsMu.RLock()
		restoring := hasExternalScale && !builtin.lidClosed
		builtin.PropsMu.RUnlock()
		if restoring {
			return
		}
	}

	if m.xsManager == nil {
		return
	}

	curScale, err := m.xsManager.GetScaleFactor(0)
	if err != nil {
		logger.Warning("failed to get scale factor:", err)
		return
	}

	maxScale := calcMaxScaleFactor(monitorWidth, monitorHeight)
	if curScale > maxScale {
		recommendScaleFactor := scale.GetRecommendedScaleFactor(m.xConn)
		// 更新scale factor
		m.xsManager.SetScaleFactor(0, recommendScaleFactor)
	}
}

// logDisplayScreenEvent records display screen information for event logging
func (m *Manager) logDisplayScreenEvent() {
	monitors := m.getConnectedMonitors()
	screenCount := len(monitors)

	// 获取当前显示模式
	displayMode := m.DisplayMode
	// 如果只有一个屏幕，强制使用单屏模式
	if screenCount == 1 {
		displayMode = DisplayModeOnlyOne
	}

	// 获取主显示器名称
	primaryMonitor := m.Primary
	if primaryMonitor == "" && len(monitors) > 0 {
		primaryMonitor = monitors[0].Name
	}

	// 使用延迟日志确保事件系统就绪
	LogOnStartup(screenCount, displayMode, primaryMonitor)
}

// getMonitorBrightness 获取显示器当前亮度
func (m *Manager) getMonitorBrightness(name string) float64 {
	m.PropsMu.RLock()
	defer m.PropsMu.RUnlock()

	if v, ok := m.Brightness[name]; ok {
		return v
	}
	return -1 // 返回 -1 表示无法获取
}

// 手动添加自动亮度相关的属性设置方法
func (m *Manager) setPropAutoBrightnessEnabled(value bool) (changed bool) {
	if m.AutoBrightnessEnabled != value {
		m.AutoBrightnessEnabled = value
		m.emitPropChangedAutoBrightnessEnabled(value)
		return true
	}
	return false
}

func (m *Manager) emitPropChangedAutoBrightnessEnabled(value bool) error {
	return m.service.EmitPropertyChanged(m, "AutoBrightnessEnabled", value)
}

func (m *Manager) setPropAutoBrightnessSupported(value bool) (changed bool) {
	if m.AutoBrightnessSupported != value {
		m.AutoBrightnessSupported = value
		m.emitPropChangedAutoBrightnessSupported(value)
		return true
	}
	return false
}

func (m *Manager) emitPropChangedAutoBrightnessSupported(value bool) error {
	return m.service.EmitPropertyChanged(m, "AutoBrightnessSupported", value)
}

// 自动亮度管理器集成方法

// queryAmbientStateSync 同步查询 AmbientBrightness1 的当前状态。
// 用于 Display1 初始化时决定使用推荐亮度还是旧配置亮度。
// 任何属性读取失败都视为该条件不满足，不会阻塞初始化流程。
func (m *Manager) queryAmbientStateSync() RecommendationState {
	conn := m.service.Conn()
	if conn == nil {
		return RecommendationState{}
	}
	state, err := readAmbientStateFromBus(conn)
	if err != nil {
		logger.Debug("[AutoBrightness] queryAmbientStateSync failed:", err)
		return RecommendationState{}
	}
	logger.Infof("[AutoBrightness] init ambient state: enabled=%v state=%q supp=%v rec=%.3f",
		state.Enabled, state.State, state.Supported, state.RecommendedBrightness)
	return state
}

// readAmbientStateFromBus 通过 go-dbus-factory 客户端读取 AmbientBrightness1 的完整状态。
// 不创建信号订阅，用于 one-shot 查询。
func readAmbientStateFromBus(conn *dbus.Conn) (RecommendationState, error) {
	ambient := ambientbrightness1.NewAmbientBrightness(conn)
	return readAmbientState(ambient)
}

// initAutoBrightness 初始化自动亮度管理器
func (m *Manager) initAutoBrightness() {
	logger.Debug("Initializing auto brightness manager")

	m.autoBrightnessManager = NewAutoBrightnessManager()
	err := m.autoBrightnessManager.Initialize(m)
	if err != nil {
		logger.Info("Auto brightness not supported:", err)
		m.setPropAutoBrightnessSupported(false)
		m.setPropAutoBrightnessEnabled(false)
		return
	}

	m.setPropAutoBrightnessSupported(m.autoBrightnessManager.IsSupported())
	m.setPropAutoBrightnessEnabled(m.autoBrightnessManager.IsEnabled())

	logger.Info("Auto brightness manager initialized successfully")
}

// prepareManualBrightnessChange 让手动亮度事务抢占并关闭自动亮度。
func (m *Manager) prepareManualBrightnessChange() {
	if m.autoBrightnessManager == nil {
		return
	}
	if err := m.autoBrightnessManager.DisableForManualAdjustment(); err != nil {
		logger.Warning("Failed to disable automatic brightness for manual adjustment:", err)
	}
}

// holdAutoBrightness 通知系统休眠
func (m *Manager) holdAutoBrightness() {
	if m.autoBrightnessManager != nil {
		m.autoBrightnessManager.hold()
	}
}

// resumeAutoBrightness 通知系统唤醒
func (m *Manager) resumeAutoBrightness() {
	if m.autoBrightnessManager != nil {
		m.autoBrightnessManager.resume()
	}
}

// cleanupAutoBrightness 清理自动亮度资源
func (m *Manager) cleanupAutoBrightness() {

	if m.autoBrightnessManager != nil {
		err := m.autoBrightnessManager.Cleanup()
		if err != nil {
			logger.Warning("Failed to cleanup auto brightness manager:", err)
		}
		m.autoBrightnessManager = nil
	}
}
