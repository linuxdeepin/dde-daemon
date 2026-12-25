// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package audio

import (
	"fmt"
	"strconv"
	"sync"

	dbus "github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/pulse"
)

type Source struct {
	audio       *Audio
	service     *dbusutil.Service
	PropsMu     sync.RWMutex
	index       uint32
	cVolume     pulse.CVolume
	channelMap  pulse.ChannelMap
	Name        string
	Description string
	// 默认的输入音量
	BaseVolume     float64
	Mute           bool
	Volume         float64
	Balance        float64
	SupportBalance bool
	Fade           float64
	SupportFade    bool
	// dbusutil-gen: equal=portsEqual
	Ports      []Port
	ActivePort Port
	// 声卡的索引
	Card uint32
}

func newSource(sourceInfo *pulse.Source, audio *Audio) *Source {
	s := &Source{
		audio:   audio,
		index:   sourceInfo.Index,
		service: audio.service,
	}

	s.update(sourceInfo)
	return s
}

// 检测端口是否被禁用。
// 对于虚拟声源（如 AI 降噪 rnnoise 虚拟设备），无声卡/活跃端口，跳过检查。
func (s *Source) CheckPort() *dbus.Error {
	if s.Card == 0 && s.ActivePort.Name == "" {
		// 虚拟声源没有声卡/活跃端口，跳过端口启用状态检查
		return nil
	}

	enabled, err := s.audio.IsPortEnabled(s.Card, s.ActivePort.Name)
	if err != nil {
		return err
	}

	if !enabled {
		return dbusutil.ToError(fmt.Errorf("port<%d:%s> is disabled", s.Card, s.ActivePort.Name))
	}

	return nil
}

// 如何反馈输入音量？
func (s *Source) SetVolume(value float64, isPlay bool) *dbus.Error {
	logger.Infof("dbus call SetVolume with value %f and isPlay %t, the source name is %s",
		value, isPlay, s.Name)

	err := s.CheckPort()
	if err != nil {
		logger.Warning(err.Body...)
		return err
	}

	if !isVolumeValid(value) {
		err1 := fmt.Errorf("invalid volume value: %v", value)
		logger.Warning(err.Body...)
		return dbusutil.ToError(err1)
	}

	if value == 0 {
		value = 0.001
	}
	s.PropsMu.RLock()
	cv := s.cVolume.SetAvg(value)
	s.PropsMu.RUnlock()
	s.audio.context().SetSourceVolumeByIndex(s.index, cv)

	card, err2 := s.audio.cards.get(s.Card)
	if err2 != nil {
		logger.Warning(err2)
	} else {
		GetConfigKeeper().SetVolume(card, s.ActivePort.Name, value)
	}

	if isPlay {
		playFeedback()
	}
	return nil
}

func (s *Source) SetBalance(value float64, isPlay bool) *dbus.Error {
	logger.Infof("dbus call SetBalance with value %f and isPlay %t, the source name is %s",
		value, isPlay, s.Name)

	err := s.CheckPort()
	if err != nil {
		logger.Warning(err.Body...)
		return err
	}

	if value < -1.00 || value > 1.00 {
		err1 := fmt.Errorf("invalid volume value: %v", value)
		logger.Warning(err1)
		return dbusutil.ToError(err1)
	}

	s.PropsMu.RLock()
	cv := s.cVolume.SetBalance(s.channelMap, value)
	s.PropsMu.RUnlock()
	s.audio.context().SetSourceVolumeByIndex(s.index, cv)

	card, err2 := s.audio.cards.get(s.Card)
	if err2 != nil {
		logger.Warning(err2)
	} else {
		GetConfigKeeper().SetBalance(card, s.ActivePort.Name, value)
	}

	if isPlay {
		playFeedback()
	}
	return nil
}

func (s *Source) SetFade(value float64) *dbus.Error {
	logger.Infof("dbus call SetFade with value %f, the source name is %s", value, s.Name)

	err := s.CheckPort()
	if err != nil {
		logger.Warning(err.Body...)
		return err
	}

	if value < -1.00 || value > 1.00 {
		err1 := fmt.Errorf("invalid volume value: %v", value)
		logger.Warning(err1)
		return dbusutil.ToError(err1)
	}

	s.PropsMu.RLock()
	cv := s.cVolume.SetFade(s.channelMap, value)
	s.PropsMu.RUnlock()
	s.audio.context().SetSourceVolumeByIndex(s.index, cv)

	playFeedback()
	return nil
}

// 设置同时设置音量和平衡
//
// v: volume音量值
// b: balance左右平衡值
// f: fade前后平衡值
func (s *Source) setVBF(v, b, f float64) *dbus.Error {
	if v < -1.00 || v > 1.00 {
		return dbusutil.ToError(fmt.Errorf("invalid volume value: %v", v))
	}

	if b < -1.00 || b > 1.00 {
		return dbusutil.ToError(fmt.Errorf("invalid balance value: %v", b))
	}

	if f < -1.00 || b > 1.00 {
		return dbusutil.ToError(fmt.Errorf("invalid fade value: %v", f))
	}

	s.PropsMu.RLock()
	cv := s.cVolume.SetAvg(v)
	cv = cv.SetBalance(s.channelMap, b)
	cv = cv.SetFade(s.channelMap, f)
	s.PropsMu.RUnlock()
	s.audio.context().SetSourceVolumeByIndex(s.index, cv)

	return nil
}

func (s *Source) SetMute(value bool) *dbus.Error {
	logger.Infof("dbus call SetMute with value %t, the source name is %s", value, s.Name)

	err := s.CheckPort()
	if err != nil {
		logger.Warning(err.Body...)
		return err
	}

	s.audio.context().SetSourceMuteByIndex(s.index, value)
	if s.audio.globalMuteEnabled.Load() {
		GetConfigKeeper().SetMuteInput(value)
	} else {
		s.PropsMu.RLock()
		cardID := s.Card
		portName := s.ActivePort.Name
		s.PropsMu.RUnlock()
		if card, err := s.audio.cards.get(cardID); err != nil {
			logger.Warning(err)
		} else {
			GetConfigKeeper().SetMute(card, portName, value)
		}
	}

	if !value {
		playFeedback()
	}
	return nil
}

func (s *Source) SetPort(name string) *dbus.Error {
	logger.Infof("dbus call SetPort with name %s, the source name is %s", name, s.Name)

	s.audio.context().SetSourcePortByIndex(s.index, name)
	return nil
}

func (s *Source) GetMeter() (meter dbus.ObjectPath, busErr *dbus.Error) {
	logger.Infof("dbus call GetMeter, the source name is %s", s.Name)

	id := fmt.Sprintf("source%d", s.index)
	s.audio.mu.Lock()
	m, ok := s.audio.meters[id]
	s.audio.mu.Unlock()
	if ok {
		return m.getPath(), nil
	}

	sourceMeter := pulse.NewSourceMeter(s.audio.ctx, s.index)
	m = newMeter(id, sourceMeter, s.audio)
	meterPath := m.getPath()
	err := s.service.Export(meterPath, m)
	if err != nil {
		logger.Warning(err)
		return "/", dbusutil.ToError(err)
	}

	s.audio.mu.Lock()
	s.audio.meters[id] = m
	s.audio.mu.Unlock()

	m.core.ConnectChanged(func(v float64) {
		m.PropsMu.Lock()
		m.setPropVolume(v)
		m.PropsMu.Unlock()
	})
	return meterPath, nil
}

// syncBlueZPorts refreshes the synthetic ports of a Bluetooth loopback source
// after the card's active profile changes.
func (s *Source) syncBlueZPorts(cardId uint32) (portChanged bool) {
	s.PropsMu.Lock()
	if s.Card != cardId || !isBluezSource(s.Name) {
		s.PropsMu.Unlock()
		return false
	}

	newPorts, newActivePort := s.audio.getBlueZSourcePorts(s.Name, s.Card)
	if len(newPorts) == 0 {
		// The card no longer exposes an input route for this source.
		if len(s.Ports) > 0 || s.ActivePort.Name != "" {
			portChanged = true
			s.setPropPorts(nil)
			s.setPropActivePort(Port{})
		}
		s.PropsMu.Unlock()
		return portChanged
	}
	if !portsEqual(s.Ports, newPorts) {
		portChanged = true
		logger.Debugf("bluez source %s ports changed from %v to %v", s.Name, s.Ports, newPorts)
		s.setPropPorts(newPorts)
	}
	if s.ActivePort.Name != newActivePort.Name {
		portChanged = true
		logger.Debugf("bluez source %s active port changed from %s to %s", s.Name, s.ActivePort.Name, newActivePort.Name)
		s.setPropActivePort(newActivePort)
	}
	s.PropsMu.Unlock()

	if portChanged {
		defaultSource := s.audio.defaultSource
		if defaultSource != nil && defaultSource.Name == s.Name {
			logger.Debugf("default source update bluez active port %s", newActivePort.Name)
			s.audio.resumeSourceConfig(s)
		}
	}
	return portChanged
}

func (s *Source) getPath() dbus.ObjectPath {
	return dbus.ObjectPath(dbusPath + "/Source" + strconv.Itoa(int(s.index)))
}

func (*Source) GetInterfaceName() string {
	return dbusInterface + ".Source"
}

func (s *Source) update(sourceInfo *pulse.Source) (portChanged bool) {
	s.PropsMu.Lock()
	if s.cVolume.Avg() != sourceInfo.Volume.Avg() {
		logger.Debugf("source %s volume changed from %v to %v", s.Name, s.cVolume.Avg(), sourceInfo.Volume.Avg())
	}
	s.cVolume = sourceInfo.Volume
	s.channelMap = sourceInfo.ChannelMap
	if s.Name != sourceInfo.Name {
		logger.Debugf("source %s name changed from %s to %s", s.Name, s.Name, sourceInfo.Name)
		s.Name = sourceInfo.Name
	}
	if s.Description != sourceInfo.Description {
		logger.Debugf("source %s description changed from %s to %s", s.Name, s.Description, sourceInfo.Description)
		s.Description = sourceInfo.Description
	}
	if s.Card != sourceInfo.Card {
		logger.Debugf("source %s card changed from %d to %d", s.Name, s.Card, sourceInfo.Card)
		s.Card = sourceInfo.Card
	}
	newBaseVolume := sourceInfo.BaseVolume.ToPercent()
	if s.BaseVolume != newBaseVolume {
		logger.Debugf("source %s base volume changed from %v to %v", s.Name, s.BaseVolume, newBaseVolume)
		s.BaseVolume = newBaseVolume
	}

	s.setPropVolume(floatPrecision(sourceInfo.Volume.Avg()))
	if s.Mute != sourceInfo.Mute {
		logger.Debugf("source %s mute changed from %t to %t", s.Name, s.Mute, sourceInfo.Mute)
	}
	s.setPropMute(sourceInfo.Mute)

	//TODO: handle this
	s.setPropSupportFade(false)
	newFade := sourceInfo.Volume.Fade(sourceInfo.ChannelMap)
	if s.Fade != newFade {
		logger.Debugf("source %s fade changed from %v to %v", s.Name, s.Fade, newFade)
	}
	s.setPropFade(newFade)

	s.setPropSupportBalance(true)
	newBalance := sourceInfo.Volume.Balance(sourceInfo.ChannelMap)
	if s.Balance != newBalance {
		logger.Debugf("source %s balance changed from %v to %v", s.Name, s.Balance, newBalance)
	}
	s.setPropBalance(newBalance)

	newPorts := toPorts(sourceInfo.Ports)
	newActivePort := toPort(sourceInfo.ActivePort)
	if len(newPorts) == 0 && isBluezSource(s.Name) {
		// The Bluetooth loopback source has no PulseAudio ports.  Derive the
		// input port from the card profile so port-based switching and the
		// control center's active-input state keep working.
		newPorts, newActivePort = s.audio.getBlueZSourcePorts(s.Name, s.Card)
	}
	if !portsEqual(s.Ports, newPorts) {
		portChanged = true
		logger.Debugf("source %s ports changed from %v to %v", s.Name, s.Ports, newPorts)
		s.setPropPorts(newPorts)
	}

	if s.ActivePort.Name != newActivePort.Name {
		portChanged = true
		logger.Debugf("source %s active port changed from %s to %s", s.Name, s.ActivePort.Name, newActivePort.Name)
		s.setPropActivePort(newActivePort)
	}

	s.PropsMu.Unlock()

	defaultSource := s.audio.defaultSource
	if defaultSource != nil {
		if portChanged && defaultSource.Name == s.Name {
			logger.Debugf("default source update active port %s", sourceInfo.ActivePort.Name)
			s.audio.resumeSourceConfig(s)
		}
	}

	return
}

func (s *Source) setMute(v bool) {
	logger.Debugf("Source #%d setMute %v", s.index, v)
	s.audio.context().SetSourceMuteByIndex(s.index, v)
}

func (s *Source) setReduceNoise(enable bool) {
	if isBluezAudio(s.Name) {
		return
	}
	logger.Debug("set source reduce noise :", enable)
	a := s.audio
	for _, source := range a.sources {
		if source.Name == reduceNoiseSourceName {
			a.unsetReduceNoise()
			break
		}
	}
	if enable {
		args := fmt.Sprintf(
			"source_name=%s use_master_format=1 aec_method=webrtc aec_args=\"analog_gain_control=0 digital_gain_control=1\" source_master=%s",
			reduceNoiseSourceName, s.Name)
		logger.Debugf("load moudle %v, args: %v", reduceNoiseSourceName, args)
		a.context().LoadModule(reduceNoiseSourceModuleName, args)
	}
}
