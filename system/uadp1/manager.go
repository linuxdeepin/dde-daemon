// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"errors"
	"sync"

	dbus "github.com/godbus/dbus/v5"
	polkit "github.com/linuxdeepin/go-dbus-factory/system/org.freedesktop.policykit1"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/procfs"
)

//go:generate dbusutil-gen em -type Manager

const uadpActionId = "org.deepin.dde.uadp.doAction"

func checkAuthorization(actionId string, sysBusName string) error {
	systemBus, err := dbus.SystemBus()
	if err != nil {
		return err
	}
	authority := polkit.NewAuthority(systemBus)
	subject := polkit.MakeSubject(polkit.SubjectKindSystemBusName)
	subject.SetDetail("name", sysBusName)

	ret, err := authority.CheckAuthorization(0, subject, actionId,
		nil, polkit.CheckAuthorizationFlagsAllowUserInteraction, "")
	if err != nil {
		return err
	}
	if !ret.IsAuthorized {
		return errors.New("not authorized")
	}
	return nil
}

type tpmBackend interface {
	Available() bool
	Encrypt([]byte) []byte
	Decrypt([]byte) []byte
}

type Manager struct {
	service *dbusutil.Service

	ctx       tpmBackend
	aesCtx    *AesContext
	dm        *DataManager
	whitebox  *whiteboxCache
	dataOpsMu sync.Mutex // 串行化两个 D-Bus 入口共享的 UADP 数据操作。
	loadErr   error      // 记录启动时加载索引的错误，发生错误时拒绝数据操作。
}

func newManager(service *dbusutil.Service) *Manager {
	logger.Debugf("newManager")
	ctx := NewCryptoContext()
	if ctx.handle != nil && !ctx.Load(uadpKeyFile) {
		ctx.CreateKey()
		ctx.Save(uadpKeyFile)
	}
	m := &Manager{
		service: service,
		ctx:     ctx,
		aesCtx:  NewAesContext(),
		dm:      NewDataManager(uadpDir),
	}

	m.loadErr = m.dm.Load()
	if m.loadErr != nil {
		logger.Warning(m.loadErr)
	}
	return m
}

func (*Manager) GetInterfaceName() string {
	return dbusInterface
}

func (m *Manager) start() {

}

func (m *Manager) stop() {

}

func (m *Manager) Available() (bool, *dbus.Error) {
	return m.ctx.Available(), nil
}

func (m *Manager) ListName(sender dbus.Sender) ([]string, *dbus.Error) {
	err := checkAuthorization(uadpActionId, string(sender))
	if err != nil {
		logger.Warning(err)
		return []string{}, dbusutil.ToError(err)
	}

	exec, err := m.getExecPath(sender)
	if err != nil {
		logger.Warning(err)
		return []string{}, dbusutil.ToError(err)
	}

	m.dataOpsMu.Lock()
	defer m.dataOpsMu.Unlock()
	if m.loadErr != nil {
		return nil, dbusutil.ToError(m.loadErr)
	}
	return m.dm.ListName(exec), nil
}

func (m *Manager) Set(sender dbus.Sender, name string, data []byte) *dbus.Error {
	err := checkAuthorization(uadpActionId, string(sender))
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	exec, err := m.getExecPath(sender)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	return dbusutil.ToError(m.set(exec, name, data))
}

func (m *Manager) set(exec, name string, data []byte) error {
	m.dataOpsMu.Lock()
	defer m.dataOpsMu.Unlock()
	if m.loadErr != nil {
		return m.loadErr
	}
	old := m.dm.Data[exec][name]
	if old.KeyType != "" && old.KeyType != keyTPM && old.KeyType != keyWhitebox {
		// 系统降级后，保留当前版本无法识别的记录。
		return errUnknownKeyType
	}
	aesKey, err := m.aesCtx.GenKey()
	if err != nil {
		return err
	}
	encryptedData, err := m.aesCtx.Encrypt(data, aesKey)
	if err != nil {
		return err
	}
	file := m.dm.dataFile(encryptedData)
	entry, err := m.wrapKey(exec, name, file, aesKey)
	if err != nil {
		return err
	}
	// Set 提供完整的新数据。TPM 封装成功后，替换旧记录不再依赖白盒密钥。
	if entry.KeyType == keyWhitebox {
		if old.KeyType == keyWhitebox {
			if _, err := m.unwrapKey(exec, name, old); err != nil {
				return err
			}
		}
		// 缓存可用不代表重启后仍能恢复主密钥，提交前还需核对磁盘文件。
		if err := m.whitebox.checkFiles(); err != nil {
			return err
		}
	}
	return m.dm.SetData(exec, name, entry, encryptedData)
}

func (m *Manager) Get(sender dbus.Sender, name string) ([]byte, *dbus.Error) {
	err := checkAuthorization(uadpActionId, string(sender))
	if err != nil {
		logger.Warning(err)
		return []byte{}, dbusutil.ToError(err)
	}

	exec, err := m.getExecPath(sender)
	if err != nil {
		logger.Warning(err)
		return []byte{}, dbusutil.ToError(err)
	}

	data, err := m.get(exec, name)
	return data, dbusutil.ToError(err)
}

func (m *Manager) get(exec, name string) ([]byte, error) {
	m.dataOpsMu.Lock()
	defer m.dataOpsMu.Unlock()
	if m.loadErr != nil {
		return nil, m.loadErr
	}
	entry, data, err := m.dm.GetData(exec, name)
	if err != nil {
		return nil, err
	}
	key, err := m.unwrapKey(exec, name, entry)
	if err != nil {
		return nil, err
	}
	return m.aesCtx.Decrypt(data, key)
}

func (m *Manager) Delete(sender dbus.Sender, name string) *dbus.Error {
	err := checkAuthorization(uadpActionId, string(sender))
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	exec, err := m.getExecPath(sender)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	m.dataOpsMu.Lock()
	defer m.dataOpsMu.Unlock()
	if m.loadErr != nil {
		return dbusutil.ToError(m.loadErr)
	}
	return dbusutil.ToError(m.dm.DeleteData(exec, name))
}

func (m *Manager) Release(sender dbus.Sender) *dbus.Error {
	err := checkAuthorization(uadpActionId, string(sender))
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	exec, err := m.getExecPath(sender)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	m.dataOpsMu.Lock()
	defer m.dataOpsMu.Unlock()
	if m.loadErr != nil {
		return dbusutil.ToError(m.loadErr)
	}
	return dbusutil.ToError(m.dm.DeleteProcess(exec))
}

func (m *Manager) getExecPath(sender dbus.Sender) (string, error) {
	pid, err := m.service.GetConnPID(string(sender))
	if err != nil {
		return "", err
	}

	execPath, err := procfs.Process(pid).Exe()
	if err != nil {
		return "", err
	}

	return execPath, nil
}
