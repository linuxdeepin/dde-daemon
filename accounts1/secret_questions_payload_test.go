// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package accounts

import (
	"testing"

	dbus "github.com/godbus/dbus/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func validSqPayload() *sqSetPayload {
	return &sqSetPayload{
		Committed: true,
		Questions: []secretQuestionPayloadItem{
			{ID: 1, EncryptedAnswer: []byte("$6$salt1$hash1")},
			{ID: 2, EncryptedAnswer: []byte("$6$salt2$hash2")},
			{ID: 3, EncryptedAnswer: []byte("$6$salt3$hash3")},
		},
	}
}

func TestSqSetPayloadConvertsValidQuestions(t *testing.T) {
	list, err := validSqPayload().toQuestionMap()
	require.NoError(t, err)
	assert.Len(t, list, secretQuestionCount)
	assert.Equal(t, []byte("$6$salt2$hash2"), list[2])
}

func TestSqSetPayloadRejectsWrongQuestionCount(t *testing.T) {
	p := validSqPayload()
	p.Questions = p.Questions[:2]

	_, err := p.toQuestionMap()
	require.Error(t, err)
}

func TestSqSetPayloadRejectsDuplicateIDs(t *testing.T) {
	p := validSqPayload()
	p.Questions[2].ID = p.Questions[0].ID

	_, err := p.toQuestionMap()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "duplicate")
}

func TestSqSetPayloadRejectsEmptyAnswer(t *testing.T) {
	p := validSqPayload()
	p.Questions[1].EncryptedAnswer = nil

	_, err := p.toQuestionMap()
	require.Error(t, err)
}

func TestSqSetPayloadRejectsLineBreakInjection(t *testing.T) {
	p := validSqPayload()
	p.Questions[0].EncryptedAnswer = []byte("$6$salt$hash\n4:injected")

	_, err := p.toQuestionMap()
	require.Error(t, err)
}

func TestReadPayloadFromFDRejectsNegativeFD(t *testing.T) {
	_, err := readPayloadFromFD(dbus.UnixFD(-1))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid unix fd")
}
