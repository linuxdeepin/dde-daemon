// SPDX-FileCopyrightText: 2022 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"crypto/md5"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const (
	keyTPM      = "tpm"
	keyWhitebox = "whitebox-v1"
)

type Data struct {
	AesKey  []byte
	File    string
	KeyType string `json:",omitempty"` // 业务密钥的封装方式，为空时不写入 JSON。
}

// data name => data file path
type ProcessData = map[string]Data

// process exe path => ProcessData
type ProcessMap = map[string]ProcessData

type DataManager struct {
	Data  ProcessMap
	dir   string // 业务密文文件所在的目录。
	index string // 业务记录索引 data.json 的完整路径。
}

func NewDataManager(dir string) *DataManager {
	return &DataManager{
		Data:  make(ProcessMap),
		dir:   filepath.Join(dir, "data"),
		index: filepath.Join(dir, "data.json"),
	}
}

func (dm *DataManager) hasWhiteboxData() bool {
	for _, entries := range dm.Data {
		for _, entry := range entries {
			if entry.KeyType == keyWhitebox {
				return true
			}
		}
	}
	return false
}

func (dm *DataManager) Save() error {
	data, err := json.MarshalIndent(dm, "", "    ")
	if err != nil {
		return err
	}
	return writeAtomic(dm.index, data)
}

// 索引替换成功即对调用方生效。只有父目录同步成功后才能清理旧密文，
// 否则掉电后恢复的旧索引可能仍需引用这些文件。
func (dm *DataManager) commitIndex(rollback, cleanup func()) error {
	if err := dm.Save(); err != nil {
		rollback()
		return err
	}
	if err := syncParent(dm.index); err != nil {
		logger.Errorf("UADP index replaced but directory sync failed, keeping old ciphertext: %v", err)
		return nil
	}
	cleanup()
	return nil
}

// 在同一目录写完临时文件并同步，再原子替换。调用方负责同步父目录。
func writeAtomic(file string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), ".uadp-*") // 默认权限 0600
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Sync()
	}
	closeErr := tmp.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(tmp.Name(), file)
}

func syncParent(file string) error {
	dir, err := os.Open(filepath.Dir(file))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func (dm *DataManager) Load() error {
	if err := os.MkdirAll(dm.dir, 0700); err != nil {
		return err
	}
	data, err := os.ReadFile(dm.index)
	if os.IsNotExist(err) {
		return nil // 首次启动，尚未写入任何数据。
	}
	if err != nil {
		return err
	}
	// 解析失败时不能把部分解码的内容当成有效索引继续写入。
	var stored DataManager
	if err := json.Unmarshal(data, &stored); err != nil {
		return err
	}
	if stored.Data == nil {
		return errors.New("invalid UADP data index")
	}
	dm.Data = stored.Data
	return nil
}

func (dm *DataManager) ListName(process string) []string {
	nameList := []string{}
	for key := range dm.Data[process] {
		nameList = append(nameList, key)
	}
	return nameList
}

// 先持久化新密文及其目录项，再提交含新密钥的索引。索引持久化后才能移除旧密文。
func (dm *DataManager) SetData(process, name string, entry Data, data []byte) error {
	// 只允许写入已封装的密钥。
	if len(entry.AesKey) == 0 || (entry.KeyType != keyTPM && entry.KeyType != keyWhitebox) {
		return errors.New("refusing to save an unprotected UADP key")
	}
	old, exists := dm.Data[process][name]
	if err := writeAtomic(entry.File, data); err != nil {
		return err
	}
	if err := syncParent(entry.File); err != nil {
		if entry.File != old.File {
			removeCiphertext(entry.File)
		}
		return err
	}
	if dm.Data[process] == nil {
		dm.Data[process] = make(ProcessData)
	}
	dm.Data[process][name] = entry
	return dm.commitIndex(func() {
		if exists {
			dm.Data[process][name] = old
		} else {
			delete(dm.Data[process], name)
		}
		if entry.File != old.File {
			removeCiphertext(entry.File)
		}
	}, func() {
		if exists && old.File != entry.File {
			removeCiphertext(old.File)
		}
	})
}

func (dm *DataManager) GetData(process, name string) (Data, []byte, error) {
	entry, ok := dm.Data[process][name]
	if !ok {
		return Data{}, nil, fmt.Errorf("'%s' not exist", name)
	}
	data, err := os.ReadFile(entry.File)
	return entry, data, err
}

func (dm *DataManager) DeleteData(process, name string) error {
	entries := dm.Data[process]
	old, exists := entries[name]
	if !exists {
		return nil
	}
	delete(entries, name)
	return dm.commitIndex(func() {
		entries[name] = old
	}, func() {
		removeCiphertext(old.File)
	})
}

func (dm *DataManager) DeleteProcess(process string) error {
	entries, exists := dm.Data[process]
	if !exists {
		return nil
	}
	delete(dm.Data, process)
	return dm.commitIndex(func() {
		dm.Data[process] = entries
	}, func() {
		for _, entry := range entries {
			removeCiphertext(entry.File)
		}
	})
}

func removeCiphertext(file string) {
	if file == "" {
		return
	}
	if err := os.Remove(file); err != nil && !os.IsNotExist(err) {
		logger.Warning(err)
	}
}

func (dm *DataManager) dataFile(data []byte) string {
	return filepath.Join(dm.dir, md5str(data))
}

func md5str(data []byte) string {
	return fmt.Sprintf("%x", md5.Sum(data))
}
