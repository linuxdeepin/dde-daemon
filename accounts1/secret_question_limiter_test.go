// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package accounts

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newTestSqLimitManager(t *testing.T) *sqLimitManager {
	t.Helper()

	return newSqLimitManager(filepath.Join(t.TempDir(), "sq-limit-states.json"))
}

func TestSetSqLimitParamsFallsBackOnInvalidValues(t *testing.T) {
	t.Cleanup(func() {
		SetSqLimitParams(sqDefaultMaxRetries, sqDefaultLockSecs)
	})

	SetSqLimitParams(0, 10)
	assert.Equal(t, sqDefaultMaxRetries, globalSqLimitManager.maxRetries)
	assert.Equal(t, sqDefaultLockSecs, globalSqLimitManager.lockSecs)

	SetSqLimitParams(sqMaxRetriesMax+1, sqLockSecsMax+1)
	assert.Equal(t, sqDefaultMaxRetries, globalSqLimitManager.maxRetries)
	assert.Equal(t, sqDefaultLockSecs, globalSqLimitManager.lockSecs)

	SetSqLimitParams(3, 120)
	assert.Equal(t, 3, globalSqLimitManager.maxRetries)
	assert.Equal(t, 120, globalSqLimitManager.lockSecs)
}

func TestSqLimitLocksAfterMaxRetries(t *testing.T) {
	m := newTestSqLimitManager(t)
	m.setParams(2, 60)

	m.fail("alice")
	assert.True(t, m.allow("alice"), "must stay unlocked below the limit")

	m.fail("alice")
	assert.False(t, m.allow("alice"), "must lock once the limit is reached")

	locked, maxTries, numFailures, unlockTime := m.getLimits("alice")
	assert.True(t, locked)
	assert.Equal(t, 2, maxTries)
	assert.Equal(t, 2, numFailures)
	assert.WithinDuration(t, time.Now().Add(60*time.Second), unlockTime, 2*time.Second)

	locked, _, _, _ = m.getLimits("bob")
	assert.False(t, locked, "lock must be per user")
}

func TestSqLimitLockExpires(t *testing.T) {
	m := newTestSqLimitManager(t)
	m.setParams(1, 60)

	m.fail("alice")
	assert.False(t, m.allow("alice"))

	m.states["alice"].LockAt = time.Now().Add(-61 * time.Second)
	assert.True(t, m.allow("alice"), "expired lock must be released")

	_, _, numFailures, _ := m.getLimits("alice")
	assert.Zero(t, numFailures, "expired lock must clear the counter")
}

func TestSqLimitZeroLockAtIsRepaired(t *testing.T) {
	m := newTestSqLimitManager(t)
	m.setParams(1, 60)

	m.states["alice"] = &sqLimitState{NumFailures: 1}
	assert.False(t, m.allow("alice"))
	assert.False(t, m.states["alice"].LockAt.IsZero(), "missing lock time must be filled in")
}

func TestSqLimitResetsAfterSuccess(t *testing.T) {
	m := newTestSqLimitManager(t)
	m.setParams(1, 60)

	m.fail("alice")
	assert.False(t, m.allow("alice"))

	m.reset("alice")
	assert.True(t, m.allow("alice"))
}

func TestSqLimitFailureCounterSaturates(t *testing.T) {
	m := newTestSqLimitManager(t)
	m.setParams(1, 60)

	for i := 0; i < sqMaxFailuresCap*3; i++ {
		m.fail("alice")
	}

	assert.Equal(t, sqMaxFailuresCap, m.states["alice"].NumFailures)
}

func TestSqLimitRejectsTamperedState(t *testing.T) {
	m := newTestSqLimitManager(t)

	m.states["alice"] = &sqLimitState{NumFailures: -5}
	assert.True(t, m.allow("alice"))
	assert.Zero(t, m.states["alice"].NumFailures, "negative counters must be repaired")
}

func TestSqLimitStatePersists(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "sq-limit-states.json")

	first := newSqLimitManager(stateFile)
	first.setParams(5, 60)
	first.fail("alice")
	first.fail("alice")

	second := newSqLimitManager(stateFile)
	assert.Equal(t, 2, second.states["alice"].NumFailures)

	second.setParams(2, 60)
	assert.False(t, second.allow("alice"), "failure count must survive a restart")
}

func TestSqLimitLoadStatesHandlesNullStates(t *testing.T) {
	stateFile := filepath.Join(t.TempDir(), "sq-limit-states.json")

	require.NoError(t, os.WriteFile(stateFile, []byte("null"), 0600))
	topLevel := newSqLimitManager(stateFile)
	assert.NotNil(t, topLevel.states)
	assert.True(t, topLevel.allow("alice"))
	topLevel.fail("alice")
	assert.Equal(t, 1, topLevel.states["alice"].NumFailures)

	require.NoError(t, os.WriteFile(stateFile, []byte(`{"alice":null,"bob":{"numFailures":1}}`), 0600))
	withNullEntry := newSqLimitManager(stateFile)
	assert.NotContains(t, withNullEntry.states, "alice")
	assert.True(t, withNullEntry.allow("alice"))
	assert.Equal(t, 1, withNullEntry.states["bob"].NumFailures)
}

func TestSqLimitVerifySerializesConcurrentAttempts(t *testing.T) {
	m := newTestSqLimitManager(t)
	m.setParams(1, 60)

	var calls int32
	check := func() ([]int, error) {
		atomic.AddInt32(&calls, 1)
		time.Sleep(50 * time.Millisecond)
		return []int{1}, nil
	}

	var wg sync.WaitGroup
	var locked int32
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := m.verify("alice", check)
			if err == errSqLimitLocked {
				atomic.AddInt32(&locked, 1)
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, int32(1), atomic.LoadInt32(&calls), "only one attempt may pass the limiter")
	assert.Equal(t, int32(1), atomic.LoadInt32(&locked), "the second attempt must be locked out")
}
