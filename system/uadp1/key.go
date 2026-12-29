// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
)

const aesKeySize = 16

var errUnknownKeyType = errors.New("unknown UADP key type")

func (entry Data) additionalData(process, name string) []byte {
	data, _ := json.Marshal([3]string{process, name, entry.File})
	return data
}

// 只在需要白盒的请求中加载。已有白盒记录时严禁重建丢失的密钥。
func (m *Manager) ensureWhitebox() error {
	if m.whitebox != nil {
		// Get 复用缓存的 AES-GCM 实例，即使密钥文件暂时不可读，仍可读取已有记录。
		// Set 提交新白盒记录前单独核对磁盘文件，校验失败也不使读取缓存失效。
		return nil
	}
	wb, err := newWhitebox(filepath.Dir(m.dm.index), !m.dm.hasWhiteboxData())
	if err != nil {
		return fmt.Errorf("initialize UADP whitebox: %w", err)
	}
	m.whitebox = wb
	return nil
}

// 新增和更新使用同一策略。TPM 失败时由白盒保护新生成的业务密钥。
func (m *Manager) wrapKey(process, name, file string, key []byte) (Data, error) {
	entry := Data{File: file, KeyType: keyTPM, AesKey: m.ctx.Encrypt(key)}
	if len(entry.AesKey) > 0 {
		return entry, nil
	}
	entry.KeyType = keyWhitebox
	if err := m.ensureWhitebox(); err != nil {
		return Data{}, err
	}
	var err error
	entry.AesKey, err = sealKey(m.whitebox, key, entry.additionalData(process, name))
	return entry, err
}

func (m *Manager) unwrapKey(process, name string, entry Data) ([]byte, error) {
	switch entry.KeyType {
	case keyTPM, "":
		// 无标记记录沿用旧读取流程，不推断密钥类型或改写索引。
		key := m.ctx.Decrypt(entry.AesKey)
		if len(key) == 0 && entry.KeyType == "" {
			key = entry.AesKey
		}
		if len(key) != aesKeySize {
			return nil, errors.New("failed to unwrap UADP key with TPM")
		}
		return key, nil
	case keyWhitebox:
		if err := m.ensureWhitebox(); err != nil {
			return nil, err
		}
		return openKey(m.whitebox, entry.AesKey, entry.additionalData(process, name))
	default:
		return nil, errUnknownKeyType
	}
}
