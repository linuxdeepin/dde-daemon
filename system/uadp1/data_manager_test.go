// SPDX-FileCopyrightText: 2018 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func Test_DataManager(t *testing.T) {
	dir := t.TempDir()
	dm := NewDataManager(dir)
	require.NoError(t, dm.Load())
	for _, name := range []string{"hello", "world"} {
		data := []byte(name)
		entry := Data{File: dm.dataFile(data), KeyType: keyTPM, AesKey: []byte("wrapped-" + name)}
		require.NoError(t, dm.SetData("dde.out", name, entry, data))
	}
	dm = NewDataManager(dir)
	require.NoError(t, dm.Load())
	require.ElementsMatch(t, []string{"hello", "world"}, dm.ListName("dde.out"))
	for _, name := range dm.ListName("dde.out") {
		entry, data, err := dm.GetData("dde.out", name)
		require.NoError(t, err)
		require.Equal(t, keyTPM, entry.KeyType)
		require.Equal(t, []byte("wrapped-"+name), entry.AesKey)
		require.Equal(t, []byte(name), data)
	}
	require.NoError(t, dm.DeleteData("dde.out", "hello"))
	require.NoFileExists(t, dm.dataFile([]byte("hello")))
	dm = NewDataManager(dir)
	require.NoError(t, dm.Load())
	require.Equal(t, []string{"world"}, dm.ListName("dde.out"))
	other := Data{File: dm.dataFile([]byte("other")), KeyType: keyTPM, AesKey: []byte("wrapped-other")}
	require.NoError(t, dm.SetData("other.out", "world", other, []byte("other")))
	require.NoError(t, dm.DeleteProcess("dde.out"))
	require.NoFileExists(t, dm.dataFile([]byte("world")))
	dm = NewDataManager(dir)
	require.NoError(t, dm.Load())
	require.NotContains(t, dm.Data, "dde.out")
	_, data, err := dm.GetData("other.out", "world")
	require.NoError(t, err)
	require.Equal(t, []byte("other"), data)
}

func TestDeleteIndexFailurePreservesData(t *testing.T) {
	for _, op := range []string{"Delete", "Release"} {
		t.Run(op, func(t *testing.T) {
			dir := t.TempDir()
			dm := NewDataManager(dir)
			require.NoError(t, dm.Load())
			for _, name := range []string{"face", "secret"} {
				data := []byte(name)
				entry := Data{File: dm.dataFile(data), KeyType: keyTPM, AesKey: []byte("wrapped-" + name)}
				require.NoError(t, dm.SetData("app", name, entry, data))
			}
			path := dm.index
			before, err := os.ReadFile(path)
			require.NoError(t, err)
			dm.index = dm.dir // 用目录作为替换目标，让索引提交失败。
			if op == "Delete" {
				err = dm.DeleteData("app", "face")
			} else {
				err = dm.DeleteProcess("app")
			}
			require.Error(t, err)
			after, err := os.ReadFile(path)
			require.NoError(t, err)
			require.Equal(t, before, after)
			restored := NewDataManager(dir)
			require.NoError(t, restored.Load())
			require.Equal(t, restored.Data, dm.Data)
			for _, name := range []string{"face", "secret"} {
				_, data, err := restored.GetData("app", name)
				require.NoError(t, err)
				require.Equal(t, []byte(name), data)
			}
		})
	}
}

func preventDirSync(t *testing.T, dir string) {
	t.Helper()
	// 保留创建和重命名文件的权限，但禁止打开目录进行同步。
	require.NoError(t, os.Chmod(dir, 0300))
	t.Cleanup(func() { require.NoError(t, os.Chmod(dir, 0700)) })
	if f, err := os.Open(dir); err == nil {
		f.Close()
		t.Skip("current user can open directories without read permission")
	}
}

func TestIndexDirSyncFailureReturnsSuccessAndKeepsOldCiphertext(t *testing.T) {
	for _, op := range []string{"Set", "Delete", "Release"} {
		t.Run(op, func(t *testing.T) {
			dir := t.TempDir()
			dm := NewDataManager(dir)
			require.NoError(t, dm.Load())
			old := Data{File: dm.dataFile([]byte("old")), KeyType: keyTPM, AesKey: []byte("wrapped")}
			require.NoError(t, dm.SetData("app", "face", old, []byte("old")))
			preventDirSync(t, dir)
			var err error
			switch op {
			case "Set":
				next := Data{File: dm.dataFile([]byte("new")), KeyType: keyTPM, AesKey: []byte("new wrapped")}
				err = dm.SetData("app", "face", next, []byte("new"))
			case "Delete":
				err = dm.DeleteData("app", "face")
			case "Release":
				err = dm.DeleteProcess("app")
			}
			require.NoError(t, err)
			previous, err := os.ReadFile(old.File)
			require.NoError(t, err)
			require.Equal(t, []byte("old"), previous)
			restored := NewDataManager(dir)
			require.NoError(t, restored.Load())
			require.Equal(t, dm.Data, restored.Data)
			if op == "Set" {
				_, data, err := restored.GetData("app", "face")
				require.NoError(t, err)
				require.Equal(t, []byte("new"), data)
			} else {
				require.Empty(t, restored.ListName("app"))
			}
		})
	}
}

func TestDataDirSyncFailurePreservesOldData(t *testing.T) {
	dir := t.TempDir()
	dm := NewDataManager(dir)
	require.NoError(t, dm.Load())
	old := Data{File: dm.dataFile([]byte("old")), KeyType: keyTPM, AesKey: []byte("wrapped")}
	require.NoError(t, dm.SetData("app", "face", old, []byte("old")))
	index, err := os.ReadFile(dm.index)
	require.NoError(t, err)

	preventDirSync(t, dm.dir)
	next := Data{File: dm.dataFile([]byte("new")), KeyType: keyTPM, AesKey: []byte("new wrapped")}
	err = dm.SetData("app", "face", next, []byte("new"))
	var pathErr *os.PathError
	require.ErrorAs(t, err, &pathErr)
	require.Equal(t, dm.dir, pathErr.Path)
	require.Equal(t, old, dm.Data["app"]["face"])
	require.NoFileExists(t, next.File)
	actual, err := os.ReadFile(dm.index)
	require.NoError(t, err)
	require.Equal(t, index, actual)

	require.NoError(t, os.Chmod(dm.dir, 0700))
	restored := NewDataManager(dir)
	require.NoError(t, restored.Load())
	entry, data, err := restored.GetData("app", "face")
	require.NoError(t, err)
	require.Equal(t, old, entry)
	require.Equal(t, []byte("old"), data)
}

func TestIndexSaveFailurePreservesOldData(t *testing.T) {
	dm := NewDataManager(t.TempDir())
	require.NoError(t, dm.Load())
	old := Data{File: dm.dataFile([]byte("old")), KeyType: keyTPM, AesKey: []byte("wrapped")}
	require.NoError(t, dm.SetData("app", "face", old, []byte("old")))
	index, err := os.ReadFile(dm.index)
	require.NoError(t, err)
	path := dm.index
	dm.index = dm.dir // 文件不能替换目录，模拟索引提交失败。
	next := Data{File: dm.dataFile([]byte("new")), KeyType: keyTPM, AesKey: []byte("new wrapped")}
	require.Error(t, dm.SetData("app", "face", next, []byte("new")))
	entry, data, err := dm.GetData("app", "face")
	require.NoError(t, err)
	require.Equal(t, old, entry)
	require.Equal(t, []byte("old"), data)
	actual, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, index, actual)
	require.NoFileExists(t, next.File)
}

// 只验证索引兼容性，合成密文不需要连接 TPM 或加载白盒库。
func TestTPMKeyLengths(t *testing.T) {
	for _, tc := range []struct {
		size int
		want bool
	}{{0, false}, {15, true}, {16, true}, {128, true}, {256, true}, {384, true}, {512, true}} {
		size, want := tc.size, tc.want
		dm := NewDataManager(t.TempDir())
		entry := Data{AesKey: make([]byte, size), File: filepath.Join(dm.dir, "tpm")}
		require.NoError(t, dm.Load())
		entry.KeyType = keyTPM
		err := dm.SetData("app", "face", entry, []byte("payload"))
		if !want {
			require.Error(t, err, "length %d", size)
			require.NoFileExists(t, dm.index)
			continue
		}
		require.NoError(t, err)
		restored := NewDataManager(filepath.Dir(dm.index))
		require.NoError(t, restored.Load())
		require.Equal(t, entry, restored.Data["app"]["face"])
	}
}

func TestInvalidBusinessData(t *testing.T) {
	ctx := NewAesContext()
	key := make([]byte, aesKeySize)
	for _, data := range [][]byte{nil, {1}, make([]byte, 17)} {
		_, err := ctx.Decrypt(data, key)
		require.Error(t, err)
	}
	// 截掉完整填充块后，剩余明文末尾不是合法的 PKCS#7 填充。
	data, err := ctx.Encrypt(make([]byte, 16), key)
	require.NoError(t, err)
	_, err = ctx.Decrypt(data[:16], key)
	require.Error(t, err)
}
