// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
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

const aesKeySize = 16

type AesContext struct {
}

func NewAesContext() *AesContext {
	return &AesContext{}
}

func (ctx *AesContext) GenKey() []byte {
	key := make([]byte, aesKeySize)
	_, err := rand.Read(key)
	if err != nil {
		logger.Warning(err)
	}

	return key
}

func (ctx *AesContext) Padding(src []byte, blockSize int) []byte {
	padNum := blockSize - len(src)%blockSize
	pad := bytes.Repeat([]byte{byte(padNum)}, padNum)
	return append(src, pad...)
}

func (ctx *AesContext) Unpadding(src []byte) ([]byte, error) {
	if len(src) == 0 {
		return nil, errors.New("invalid padding: empty data")
	}

	unPadNum := int(src[len(src)-1])
	if unPadNum == 0 || unPadNum > aes.BlockSize || unPadNum > len(src) {
		return nil, errors.New("invalid padding length")
	}

	for _, b := range src[len(src)-unPadNum:] {
		if int(b) != unPadNum {
			return nil, errors.New("invalid padding bytes")
		}
	}

	return src[:len(src)-unPadNum], nil
}

func (ctx *AesContext) Encrypt(src []byte, key []byte) ([]byte, error) {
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
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}

	if len(src) == 0 || len(src)%block.BlockSize() != 0 {
		return nil, errors.New("invalid ciphertext length")
	}

	blockMode := cipher.NewCBCDecrypter(block, key)
	blockMode.CryptBlocks(src, src)
	return ctx.Unpadding(src)
}
