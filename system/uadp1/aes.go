// SPDX-FileCopyrightText: 2022 - 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package uadp

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
)

type AesContext struct {
}

func NewAesContext() *AesContext {
	return &AesContext{}
}

func (ctx *AesContext) GenKey() ([]byte, error) {
	key := make([]byte, aesKeySize)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	return key, nil
}

func (ctx *AesContext) Padding(src []byte, blockSize int) []byte {
	padNum := blockSize - len(src)%blockSize
	pad := bytes.Repeat([]byte{byte(padNum)}, padNum)
	return append(src, pad...)
}

var errInvalidData = errors.New("invalid UADP ciphertext")

func (ctx *AesContext) Encrypt(src []byte, key []byte) ([]byte, error) {
	if len(key) != aesKeySize {
		return nil, aes.KeySizeError(len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	src = ctx.Padding(src, block.BlockSize())
	blockMode := cipher.NewCBCEncrypter(block, key)
	blockMode.CryptBlocks(src, src)
	return src, nil
}

func (ctx *AesContext) Decrypt(src []byte, key []byte) ([]byte, error) {
	if len(key) != aesKeySize {
		return nil, aes.KeySizeError(len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	if len(src) == 0 || len(src)%aes.BlockSize != 0 {
		return nil, errInvalidData
	}
	blockMode := cipher.NewCBCDecrypter(block, key)
	blockMode.CryptBlocks(src, src)
	n := int(src[len(src)-1])
	if n == 0 || n > aes.BlockSize || !bytes.Equal(src[len(src)-n:], bytes.Repeat([]byte{byte(n)}, n)) {
		return nil, errInvalidData
	}
	return src[:len(src)-n], nil
}
