// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"bytes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// 使用未初始化的 TPM 上下文，避免访问系统 TPM。
func testManager(dir string) *Manager {
	m := &Manager{ctx: &CryptoContext{}, aesCtx: NewAesContext(), dm: NewDataManager(dir)}
	m.loadErr = m.dm.Load()
	return m
}

func requireWhitebox(t *testing.T) {
	t.Helper()
	if _, err := os.Stat("/usr/lib/libkeyringcrypto.so"); os.IsNotExist(err) {
		t.Skip("dde-crypto is not installed")
	}
}

func TestWhiteboxRetrySelectsIdentity(t *testing.T) {
	machineOnly := func(source byte) ([]byte, error) {
		if source == bindProductUUID {
			return nil, os.ErrNotExist
		}
		return bytes.Repeat([]byte{1}, 16), nil
	}
	withUUID := func(source byte) ([]byte, error) {
		if source == bindProductUUID {
			return bytes.Repeat([]byte{2}, 16), nil
		}
		return machineOnly(source)
	}
	unavailable := errors.New("whitebox unavailable")
	failDerive := func([]byte) (cipher.AEAD, error) { return nil, unavailable }
	t.Run("complete", func(t *testing.T) {
		// 已有完整密钥对时，即使尚未提交首条记录，也不能切换标识或重建 skey。
		dir := t.TempDir()
		auxFile := filepath.Join(dir, "skey")
		wb, err := initWhitebox(dir, true, machineOnly, newGCM)
		require.NoError(t, err)
		require.Equal(t, bindMachineID, wb.files[auxFile][0])
		reloaded, err := initWhitebox(dir, true, withUUID, newGCM)
		require.NoError(t, err)
		require.Equal(t, wb.files, reloaded.files)
		require.NoError(t, os.Remove(auxFile))
		_, err = initWhitebox(dir, true, withUUID, newGCM)
		require.Error(t, err)
		require.NoFileExists(t, auxFile)
	})
	t.Run("fresh", func(t *testing.T) {
		dir := t.TempDir()
		auxFile := filepath.Join(dir, "skey")
		_, err := initWhitebox(dir, true, machineOnly, failDerive)
		require.ErrorIs(t, err, unavailable)
		require.NoFileExists(t, filepath.Join(dir, "mkey"))
		require.NoFileExists(t, auxFile)

		// 用测试用 GCM 代替动态库，确保无 dde-crypto 的环境也能验证重试。
		wb, err := initWhitebox(dir, true, withUUID, newGCM)
		require.NoError(t, err)
		require.NoError(t, wb.checkFiles())
		require.Equal(t, bindProductUUID, wb.files[auxFile][0])
		reloaded, err := initWhitebox(dir, false, withUUID, newGCM)
		require.NoError(t, err)
		require.Equal(t, wb.files, reloaded.files)
	})
}

func TestWhiteboxMasterWriteFailure(t *testing.T) {
	dir := t.TempDir()
	identity := func(byte) ([]byte, error) { return bytes.Repeat([]byte{1}, 16), nil }
	derive := func(aux []byte) (cipher.AEAD, error) {
		// 通过初始检查后占用 mkey 路径，使原子替换失败。
		require.NoError(t, os.Mkdir(filepath.Join(dir, "mkey"), 0700))
		return newGCM(aux)
	}
	_, err := initWhitebox(dir, true, identity, derive)
	require.Error(t, err)
	require.NoFileExists(t, filepath.Join(dir, "skey"))
}

func TestWhitebox(t *testing.T) {
	requireWhitebox(t)
	dir := t.TempDir()
	const app = "/usr/libexec/deepin-face"
	m := testManager(dir)
	require.NoError(t, m.loadErr)
	require.NoError(t, m.set(app, "face", []byte("synthetic template")))
	for _, name := range []string{"skey", "mkey"} {
		info, err := os.Stat(filepath.Join(dir, name))
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0600), info.Mode().Perm())
		require.Greater(t, info.Size(), int64(aesKeySize))
	}
	// 重新构造 Manager，确保没有复用上一次的内存密钥。
	m = testManager(dir)
	require.NoError(t, m.loadErr)
	data, err := m.get(app, "face")
	require.NoError(t, err)
	require.Equal(t, "synthetic template", string(data))
	entry := m.dm.Data[app]["face"]
	_, err = m.unwrapKey("another-app", "face", entry)
	require.Error(t, err)
	entry.AesKey[0] ^= 1
	_, err = m.get(app, "face")
	require.Error(t, err)
	// 即使密钥文件完好，白盒回退也不能覆盖无法解封的旧白盒记录。
	require.Error(t, m.set(app, "face", []byte("replacement")))
	require.Equal(t, entry, m.dm.Data[app]["face"])
}

func TestUnavailableTPMProtectsNewData(t *testing.T) {
	requireWhitebox(t)
	dir := t.TempDir()
	m := testManager(dir)
	require.NoError(t, m.loadErr)
	require.Nil(t, m.whitebox)
	require.NoError(t, m.set("app", "face", []byte("template")))
	entry := m.dm.Data["app"]["face"]
	require.Equal(t, keyWhitebox, entry.KeyType)
	key, err := m.unwrapKey("app", "face", entry)
	require.NoError(t, err)
	index, err := os.ReadFile(m.dm.index)
	require.NoError(t, err)
	require.NotContains(t, string(index), base64.StdEncoding.EncodeToString(key))
	m = testManager(dir)
	require.NoError(t, m.loadErr)
	got, err := m.get("app", "face")
	require.NoError(t, err)
	require.Equal(t, "template", string(got))
}

// 模拟 TPM 已就绪，但实际封装仍可能失败。
type testTPM struct {
	gcm cipher.AEAD
}

func (*testTPM) Available() bool { return true }

func (t *testTPM) Encrypt(key []byte) []byte {
	if t.gcm == nil {
		return nil
	}
	wrapped, _ := sealKey(t.gcm, key, nil)
	return wrapped
}

func (t *testTPM) Decrypt(wrapped []byte) []byte {
	if t.gcm == nil {
		return nil
	}
	key, _ := openKey(t.gcm, wrapped, nil)
	return key
}

func TestTPMReplacesWhiteboxAfterKeyLoss(t *testing.T) {
	for _, tc := range []struct {
		file   string
		reload bool
	}{{"skey", false}, {"mkey", true}} {
		t.Run(tc.file, func(t *testing.T) {
			dir := t.TempDir()
			m := testManager(dir)
			identity := func(byte) ([]byte, error) { return bytes.Repeat([]byte{1}, 16), nil }
			wb, err := initWhitebox(dir, true, identity, newGCM)
			require.NoError(t, err)
			m.whitebox = wb
			require.NoError(t, m.set("app", "face", []byte("original")))
			old := m.dm.Data["app"]["face"]
			require.Equal(t, keyWhitebox, old.KeyType)
			path := filepath.Join(dir, tc.file)
			require.NoError(t, os.Remove(path))
			if tc.reload {
				m = testManager(dir)
				require.NoError(t, m.loadErr)
			}

			tpm := &testTPM{}
			m.ctx = tpm
			require.Error(t, m.set("app", "face", []byte("fallback")))
			require.Equal(t, old, m.dm.Data["app"]["face"])

			tpm.gcm, err = newGCM(bytes.Repeat([]byte{2}, aesKeySize))
			require.NoError(t, err)
			index := m.dm.index
			m.dm.index = m.dm.dir // 模拟索引替换失败。
			require.Error(t, m.set("app", "face", []byte("failed")))
			m.dm.index = index
			require.Equal(t, old, m.dm.Data["app"]["face"])
			require.FileExists(t, old.File)

			require.NoError(t, m.set("app", "face", []byte("replacement")))
			require.NoFileExists(t, path)
			require.NoFileExists(t, old.File)
			m = testManager(dir)
			require.NoError(t, m.loadErr)
			m.ctx = tpm
			require.Equal(t, keyTPM, m.dm.Data["app"]["face"].KeyType)
			got, err := m.get("app", "face")
			require.NoError(t, err)
			require.Equal(t, "replacement", string(got))
			require.Nil(t, m.whitebox)
		})
	}
}

func TestWhiteboxKeyLoss(t *testing.T) {
	requireWhitebox(t)
	dir := t.TempDir()
	m := testManager(dir)
	require.NoError(t, m.set("app", "face", []byte("original")))
	index, err := os.ReadFile(m.dm.index)
	require.NoError(t, err)
	for _, name := range []string{"skey", "mkey"} {
		path := filepath.Join(dir, name)
		original, err := os.ReadFile(path)
		require.NoError(t, err)
		require.NoError(t, os.Remove(path))
		m = testManager(dir)
		require.NoError(t, m.loadErr)
		_, err = m.get("app", "face")
		require.Error(t, err)
		require.Error(t, m.set("app", "face", []byte("replacement")))
		require.NoFileExists(t, path)

		damaged := append([]byte(nil), original...)
		damaged[len(damaged)-1] ^= 1
		require.NoError(t, os.WriteFile(path, damaged, 0600))
		_, err = testManager(dir).get("app", "face")
		require.Error(t, err)
		require.NoError(t, os.WriteFile(path, original, 0600))
	}
	after, err := os.ReadFile(m.dm.index)
	require.NoError(t, err)
	require.Equal(t, index, after)
	got, err := testManager(dir).get("app", "face")
	require.NoError(t, err)
	require.Equal(t, "original", string(got))
}

func TestCachedWhiteboxRejectsKeyFileChanges(t *testing.T) {
	requireWhitebox(t)
	for _, name := range []string{"skey", "mkey"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m := testManager(dir)
			require.NoError(t, m.set("app", "face", []byte("original")))
			index, err := os.ReadFile(m.dm.index)
			require.NoError(t, err)
			path := filepath.Join(dir, name)
			original, err := os.ReadFile(path)
			require.NoError(t, err)

			// 保持同一个 Manager，覆盖密钥已缓存时的新增和更新。
			require.NoError(t, os.Remove(path))
			require.Error(t, m.set("app", "face", []byte("replacement")))
			require.Error(t, m.set("app", "new", []byte("new")))
			require.NoFileExists(t, path)

			damaged := bytes.Clone(original)
			damaged[len(damaged)-1] ^= 1
			require.NoError(t, os.WriteFile(path, damaged, 0600))
			require.Error(t, m.set("app", "face", []byte("replacement")))
			require.Error(t, m.set("app", "new", []byte("new")))
			after, err := os.ReadFile(m.dm.index)
			require.NoError(t, err)
			require.Equal(t, index, after)
			require.NotContains(t, m.dm.Data["app"], "new")

			require.NoError(t, os.WriteFile(path, original, 0600))
			got, err := testManager(dir).get("app", "face")
			require.NoError(t, err)
			require.Equal(t, "original", string(got))
			require.NoError(t, m.set("app", "face", []byte("updated")))
			got, err = testManager(dir).get("app", "face")
			require.NoError(t, err)
			require.Equal(t, "updated", string(got))
		})
	}
}

func TestLegacyReadWithoutWhitebox(t *testing.T) {
	dir := t.TempDir()
	m := testManager(dir)
	key, err := m.aesCtx.GenKey()
	require.NoError(t, err)
	data, err := m.aesCtx.Encrypt([]byte("legacy"), key)
	require.NoError(t, err)
	file := filepath.Join(m.dm.dir, "old")
	require.NoError(t, os.WriteFile(file, data, 0600))
	legacy, err := json.Marshal(map[string]ProcessMap{"Data": {"app": {"face": {AesKey: key, File: file}}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(m.dm.index, legacy, 0600))
	// 使用不可读取的 mkey，确认读取历史明文记录不需要白盒。
	require.NoError(t, os.Mkdir(filepath.Join(dir, "mkey"), 0700))
	m = testManager(dir)
	require.NoError(t, m.loadErr)
	got, err := m.get("app", "face")
	require.NoError(t, err)
	require.Equal(t, "legacy", string(got))
	raw, err := os.ReadFile(m.dm.index)
	require.NoError(t, err)
	require.Equal(t, legacy, raw)
	require.Empty(t, m.dm.Data["app"]["face"].KeyType)
	require.NoFileExists(t, filepath.Join(dir, "skey"))
}

func TestLegacyUpdateWithWhitebox(t *testing.T) {
	requireWhitebox(t)
	dir := t.TempDir()
	m := testManager(dir)
	key, err := m.aesCtx.GenKey()
	require.NoError(t, err)
	ciphertext, err := m.aesCtx.Encrypt([]byte("template"), key)
	require.NoError(t, err)
	file := filepath.Join(m.dm.dir, "face")
	require.NoError(t, os.WriteFile(file, ciphertext, 0600))
	tpmKey := bytes.Repeat([]byte{7}, 384)
	legacy, err := json.Marshal(map[string]ProcessMap{"Data": {"app": {
		"face":  {AesKey: key, File: file},
		"other": {AesKey: tpmKey, File: filepath.Join(m.dm.dir, "other")},
	}}})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(m.dm.index, legacy, 0600))
	m = testManager(dir)
	require.NoError(t, m.loadErr)
	raw, err := os.ReadFile(m.dm.index)
	require.NoError(t, err)
	require.Equal(t, legacy, raw)
	require.NoFileExists(t, filepath.Join(dir, "skey"))
	require.NoError(t, m.set("app", "face", []byte("updated")))
	require.Equal(t, keyWhitebox, m.dm.Data["app"]["face"].KeyType)
	require.Empty(t, m.dm.Data["app"]["other"].KeyType)
	require.Equal(t, tpmKey, m.dm.Data["app"]["other"].AesKey)
	raw, err = os.ReadFile(m.dm.index)
	require.NoError(t, err)
	require.NotContains(t, string(raw), base64.StdEncoding.EncodeToString(key))
	require.NotContains(t, string(raw), `"Version"`)
	got, err := testManager(dir).get("app", "face")
	require.NoError(t, err)
	require.Equal(t, "updated", string(got))
}

func TestSetRejectsUnknownKeyType(t *testing.T) {
	dir := t.TempDir()
	dm := NewDataManager(dir)
	require.NoError(t, dm.Load())
	ciphertext := []byte("original ciphertext")
	old := Data{KeyType: "whitebox-v2", AesKey: []byte("wrapped"), File: dm.dataFile(ciphertext)}
	require.NoError(t, os.WriteFile(old.File, ciphertext, 0600))
	dm.Data["app"] = ProcessData{"face": old}
	require.NoError(t, dm.Save())
	before, err := os.ReadFile(dm.index)
	require.NoError(t, err)

	m := testManager(dir)
	require.NoError(t, m.loadErr)
	gcm, err := newGCM(bytes.Repeat([]byte{2}, aesKeySize))
	require.NoError(t, err)
	m.ctx = &testTPM{gcm: gcm}
	_, err = m.get("app", "face")
	require.ErrorIs(t, err, errUnknownKeyType)
	require.ErrorIs(t, m.set("app", "face", []byte("replacement")), errUnknownKeyType)
	require.Nil(t, m.whitebox)
	require.Equal(t, old, m.dm.Data["app"]["face"])
	after, err := os.ReadFile(dm.index)
	require.NoError(t, err)
	require.Equal(t, before, after)
	actual, err := os.ReadFile(old.File)
	require.NoError(t, err)
	require.Equal(t, ciphertext, actual)
}

func TestTaggedKeysCannotFallbackToPlaintext(t *testing.T) {
	m := testManager(t.TempDir())
	for _, kind := range []string{keyTPM, keyWhitebox, "unknown"} {
		entry := Data{KeyType: kind, AesKey: make([]byte, aesKeySize)}
		_, err := m.unwrapKey("app", "face", entry)
		require.Error(t, err)
	}
}
