// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"errors"
	"fmt"
	"os"

	dbus "github.com/godbus/dbus/v5"
	polkit "github.com/linuxdeepin/go-dbus-factory/system/org.freedesktop.policykit1"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/procfs"
)

//go:generate dbusutil-gen em -type Manager

// RSA-2048
const uadpEncryptMaxSize = 256 - 11
const uadpDecryptMaxSize = 256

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

type Manager struct {
	service *dbusutil.Service

	ctx    *CryptoContext
	aesCtx *AesContext
	dm     *DataManager
}

func newManager(service *dbusutil.Service) (*Manager, error) {
	logger.Debugf("newManager")
	m := &Manager{
		service: service,
		ctx:     NewCryptoContext(),
		aesCtx:  NewAesContext(),
		dm:      NewDataManager(uadpDataDir),
	}

	if m.ctx.handle != nil && !m.ctx.Load(uadpKeyFile) {
		m.ctx.CreateKey()
		m.ctx.Save(uadpKeyFile)
	}

	m.dm.Load(uadpDataMap)
	if err := m.migrateLegacyKeys(uadpDataMap); err != nil {
		return nil, err
	}

	return m, nil
}

// migrateLegacyKeys 处理旧版本无 TPM 回退写入的明文 AES 密钥：
// TPM 可用时重新封装，否则删除条目，避免明文密钥继续留在磁盘上。
func (m *Manager) migrateLegacyKeys(dataFile string) error {
	changed := false
	for process, entries := range m.dm.Data {
		for name, entry := range entries {
			if len(entry.AesKey) != aesKeySize {
				continue
			}

			encryptedKey := m.ctx.Encrypt(entry.AesKey)
			if len(encryptedKey) == 0 {
				logger.Warningf("removing legacy plaintext data key for %q %q: TPM unavailable", process, name)
				if len(entry.File) != 0 {
					if err := os.Remove(entry.File); err != nil && !os.IsNotExist(err) {
						logger.Warning(err)
					}
				}
				delete(entries, name)
			} else {
				entry.AesKey = encryptedKey
				entries[name] = entry
				logger.Debugf("re-encrypted legacy data key for %q %q", process, name)
			}
			changed = true
		}
	}

	if changed {
		if err := m.dm.Save(dataFile); err != nil {
			logger.Warning(err)
			return fmt.Errorf("save migrated uadp data: %w", err)
		}
	}
	return nil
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

	aesKey := m.aesCtx.GenKey()
	encryptedKey := m.ctx.Encrypt(aesKey)
	if len(encryptedKey) == 0 {
		err = errors.New("TPM is not available, refuse to store plaintext data key")
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	encryptedData, err := m.aesCtx.Encrypt(data, aesKey)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	err = m.dm.SetData(uadpDataDir, exec, name, encryptedKey, encryptedData)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	err = m.dm.Save(uadpDataMap)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}

	return nil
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

	key, data, err := m.dm.GetData(exec, name)
	if err != nil {
		logger.Warning(err)
		return []byte{}, dbusutil.ToError(err)
	}

	decryptedKey := m.ctx.Decrypt(key)
	if len(decryptedKey) == 0 {
		err = errors.New("failed to decrypt data key with TPM")
		logger.Warning(err)
		return []byte{}, dbusutil.ToError(err)
	}

	decryptedData, err := m.aesCtx.Decrypt(data, decryptedKey)
	if err != nil {
		logger.Warning(err)
		return []byte{}, dbusutil.ToError(err)
	}

	return decryptedData, nil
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

	m.dm.DeleteData(exec, name)

	err = m.dm.Save(uadpDataMap)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}
	return nil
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

	m.dm.DeleteProcess(exec)

	err = m.dm.Save(uadpDataMap)
	if err != nil {
		logger.Warning(err)
		return dbusutil.ToError(err)
	}
	return nil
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
