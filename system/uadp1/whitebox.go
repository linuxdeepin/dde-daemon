// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

/*
#include <dlfcn.h>
#include <stdlib.h>
#include <string.h>

// dde-crypto 的白盒 SM4 接口处理一个 16 字节分组，结果由调用方释放。
// 与 deepin-keyring-whitebox 一样动态加载，TPM 机器无需依赖白盒库启动。
static int deriveWhiteboxKey(unsigned char *aux, unsigned char *out) {
    void *lib = dlopen("/usr/lib/libkeyringcrypto.so", RTLD_NOW | RTLD_LOCAL);
    if (!lib)
        return 0;

    typedef unsigned char *(*Encrypt)(unsigned char *, unsigned char *);
    Encrypt encrypt = (Encrypt)dlsym(lib, "deepin_wb_encrypt");
    // 公开的用途标识，补零到 16 字节。改变它会导致已封装的密钥无法还原。
    unsigned char label[16] = "DDE-UADP-WB-v1";
    unsigned char *result = encrypt ? encrypt(label, aux) : NULL;
    if (!result) {
        dlclose(lib);
        return 0;
    }
    // 密钥是二进制，可能包含 0，不能使用 strlen 或字符串转换。
    memcpy(out, result, 16);
    explicit_bzero(result, 16);
    free(result);
    dlclose(lib);
    return 1;
}
*/
import "C"

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/linuxdeepin/dde-daemon/common/fileutil"
	"golang.org/x/sys/unix"
)

// skey 的第一个字节记录首次初始化时使用的设备标识来源。后续按该标记读取，
// 避免系统升级后硬件信息可见性变化，导致服务自动换用另一份标识。
const (
	bindProductUUID byte = 1
	bindMachineID   byte = 2
)

type whiteboxCache struct {
	cipher.AEAD
	files map[string][]byte // 初始化时实际解封的两个文件的密文，包含 skey 的来源标记。
}

func (wb *whiteboxCache) checkFiles() error {
	for path, expected := range wb.files {
		current, err := fileutil.SafeReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(current, expected) {
			return fmt.Errorf("UADP %s changed since whitebox initialization", filepath.Base(path))
		}
	}
	return nil
}

// UADP 在登录前就需要读取人脸特征，因此密钥材料和索引共用系统级目录。
// skey 保存加密的随机辅助密钥，mkey 保存加密的随机主密钥。只在初始化时
// 调用白盒库；后续请求直接使用内存中的 GCM 实例封装每条记录的 AES 密钥。
func newWhitebox(dir string, allowCreate bool) (*whiteboxCache, error) {
	return initWhitebox(dir, allowCreate, deviceIdentity, deriveProtector)
}

func initWhitebox(dir string, allowCreate bool, identity func(byte) ([]byte, error),
	derive func([]byte) (cipher.AEAD, error)) (*whiteboxCache, error) {
	// 两个进程同时启动时，必须确保它们使用同一对密钥。锁目录无需额外锁文件。
	root, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := unix.Flock(int(root.Fd()), unix.LOCK_EX); err != nil {
		return nil, err
	}

	masterFile := filepath.Join(dir, "mkey")
	wrappedMaster, err := fileutil.SafeReadFile(masterFile)
	createMaster := os.IsNotExist(err) && allowCreate
	if err != nil && !createMaster {
		return nil, err
	}
	auxFile := filepath.Join(dir, "skey")
	wrappedAux, err := fileutil.SafeReadFile(auxFile)
	createAux := os.IsNotExist(err) && createMaster
	if err != nil && !createAux {
		return nil, err
	}
	aux, wrappedAux, err := prepareAuxKey(wrappedAux, createAux, identity)
	if err != nil {
		return nil, err
	}
	protector, err := derive(aux)
	if err != nil {
		return nil, err
	}
	master, wrappedMaster, err := prepareKey("mkey", wrappedMaster, nil, protector, createMaster)
	if err != nil {
		return nil, err
	}
	gcm, err := newGCM(master)
	if err != nil {
		return nil, err
	}
	// 两个密钥均验证通过后才写盘。失败时只清理本次新建的 skey。
	if createAux {
		if err := writeAtomic(auxFile, wrappedAux); err != nil {
			return nil, err
		}
		if err := root.Sync(); err != nil {
			return nil, errors.Join(err, os.Remove(auxFile), root.Sync())
		}
	}
	if createMaster {
		if err := writeAtomic(masterFile, wrappedMaster); err != nil {
			if createAux {
				return nil, errors.Join(err, os.Remove(auxFile), root.Sync())
			}
			return nil, err
		}
	}
	// 首条白盒记录提交前确保目录已同步，包括上次写完 mkey 但同步失败的重试。
	if allowCreate {
		if err := root.Sync(); err != nil {
			return nil, err
		}
	}
	return &whiteboxCache{
		AEAD:  gcm,
		files: map[string][]byte{auxFile: wrappedAux, masterFile: wrappedMaster},
	}, nil
}

// 用白盒 SM4 处理辅助密钥，得到只用于保护 mkey 的封装密钥。
func deriveProtector(aux []byte) (cipher.AEAD, error) {
	key := make([]byte, aesKeySize)
	if C.deriveWhiteboxKey((*C.uchar)(unsafe.Pointer(&aux[0])), (*C.uchar)(unsafe.Pointer(&key[0]))) == 0 {
		return nil, errors.New("failed to derive UADP key with libkeyringcrypto")
	}
	return newGCM(key)
}

// 优先绑定固件 UUID。没有可用 UUID 的平台使用系统安装标识。两者都是标识符，
// 只能提供软件层面的设备绑定，无法提供 TPM 的不可导出性或整盘离线保护。
func prepareAuxKey(stored []byte, create bool, readIdentity func(byte) ([]byte, error)) ([]byte, []byte, error) {
	source := bindProductUUID
	if !create {
		if len(stored) == 0 {
			return nil, nil, errors.New("empty UADP skey")
		}
		source, stored = stored[0], stored[1:]
	}
	identity, err := readIdentity(source)
	// 只有首次创建时才允许选择另一种来源。恢复阶段即使硬件暂时不可读，
	// 也应保留原文件，等待下次使用原设备标识重新加载。
	if create && (os.IsNotExist(err) || os.IsPermission(err) || errors.Is(err, errInvalidIdentity)) {
		source = bindMachineID
		identity, err = readIdentity(source)
	}
	if err != nil {
		return nil, nil, err
	}
	digest := sha256.Sum256(append([]byte("DDE-UADP-skey-v1:"), identity...))
	protector, err := newGCM(digest[:])
	if err != nil {
		return nil, nil, err
	}
	return prepareKey("skey", stored, []byte{source}, protector, create)
}

var errInvalidIdentity = errors.New("invalid UADP device identity")

func deviceIdentity(source byte) ([]byte, error) {
	var path string
	switch source {
	case bindProductUUID:
		path = "/sys/class/dmi/id/product_uuid"
	case bindMachineID:
		path = "/etc/machine-id"
	default:
		return nil, errors.New("unknown UADP device identity source")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	// 统一 UUID 大小写和分隔符，排除固件未填写时常见的全零、全 FF 占位值。
	id, err := hex.DecodeString(string(bytes.ReplaceAll(bytes.TrimSpace(raw), []byte("-"), nil)))
	if err != nil || len(id) != 16 || bytes.Equal(id, make([]byte, 16)) || bytes.Equal(id, bytes.Repeat([]byte{0xff}, 16)) {
		return nil, errInvalidIdentity
	}
	return id, nil
}

// 在内存中封装并解封验证，返回密钥和完整文件内容。文件名和头部一起参与认证。
func prepareKey(name string, stored, header []byte, protector cipher.AEAD, create bool) ([]byte, []byte, error) {
	aad := append([]byte(name), header...)
	if create {
		key := make([]byte, aesKeySize)
		if _, err := rand.Read(key); err != nil {
			return nil, nil, err
		}
		var err error
		stored, err = sealKey(protector, key, aad)
		if err != nil {
			return nil, nil, err
		}
	}
	key, err := openKey(protector, stored, aad)
	if err != nil {
		return nil, nil, fmt.Errorf("open UADP %s: %w", name, err)
	}
	return key, append(header, stored...), nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// 所有封装的密钥采用相同格式：随机数 + 16 字节密文 + 认证标签。
// 随机数可以公开，同一把封装密钥每次加密时必须使用新的随机数。
func sealKey(gcm cipher.AEAD, key, aad []byte) ([]byte, error) {
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, key, aad), nil
}

func openKey(gcm cipher.AEAD, stored, aad []byte) ([]byte, error) {
	n := gcm.NonceSize()
	if len(stored) != n+aesKeySize+gcm.Overhead() {
		return nil, errors.New("invalid wrapped UADP key length")
	}
	return gcm.Open(nil, stored[:n], stored[n:], aad)
}
