// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package accounts

import (
	"encoding/json"
	"errors"
	"os"
	"sync"
	"time"

	"github.com/linuxdeepin/go-lib/utils"
)

const (
	sqLimitStateFile = "/var/lib/dde-daemon/sq-limit-states.json"
)

// Default limits for security question verification.
const (
	sqDefaultMaxRetries = 10  // default max failures before locking
	sqDefaultLockSecs   = 300 // default lock duration in seconds (5 minutes)

	// Allowed ranges, kept in sync with the DConfig JSON description.
	sqMaxRetriesMin = 1      // minimum failure count
	sqMaxRetriesMax = 100    // maximum failure count
	sqLockSecsMin   = 60     // minimum lock duration (1 minute)
	sqLockSecsMax   = 604800 // maximum lock duration (7 days), keeps Duration from overflowing

	sqMaxFailuresCap = 100 // failure counter saturation cap, prevents int overflow
)

// sqLimitState is the verification limit state of a single user.
type sqLimitState struct {
	NumFailures int       `json:"numFailures"`
	LockAt      time.Time `json:"lockAt"`
}

// sqLimitManager keeps the verification limit state of all users.
type sqLimitManager struct {
	mu         sync.Mutex
	userLocks  sync.Map                 // map[string]*sync.Mutex, serializes verification per user
	states     map[string]*sqLimitState // key: username
	maxRetries int
	lockSecs   int
	stateFile  string
}

var errSqLimitLocked = errors.New("security questions locked, please try again later")

var globalSqLimitManager = &sqLimitManager{
	states:     make(map[string]*sqLimitState),
	maxRetries: sqDefaultMaxRetries,
	lockSecs:   sqDefaultLockSecs,
	stateFile:  sqLimitStateFile,
}

func init() {
	globalSqLimitManager.loadStates()
}

// newSqLimitManager creates a manager bound to stateFile and loads existing
// state. It is mainly used by tests to avoid touching the system state file.
func newSqLimitManager(stateFile string) *sqLimitManager {
	m := &sqLimitManager{
		states:     make(map[string]*sqLimitState),
		maxRetries: sqDefaultMaxRetries,
		lockSecs:   sqDefaultLockSecs,
		stateFile:  stateFile,
	}
	m.loadStates()
	return m
}

// SetSqLimitParams sets the security question limits. Values out of the legal
// ranges (1~100 attempts, 60~604800 seconds) fall back to the defaults.
func SetSqLimitParams(maxRetries, lockSecs int) {
	globalSqLimitManager.setParams(maxRetries, lockSecs)
}

func (m *sqLimitManager) setParams(maxRetries, lockSecs int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if maxRetries < sqMaxRetriesMin || maxRetries > sqMaxRetriesMax {
		logger.Warningf("[sqLimit] sqMaxRetries %d out of range [%d, %d], use default %d",
			maxRetries, sqMaxRetriesMin, sqMaxRetriesMax, sqDefaultMaxRetries)
		maxRetries = sqDefaultMaxRetries
	}
	m.maxRetries = maxRetries

	if lockSecs < sqLockSecsMin || lockSecs > sqLockSecsMax {
		logger.Warningf("[sqLimit] sqLockSecs %d out of range [%d, %d], use default %d",
			lockSecs, sqLockSecsMin, sqLockSecsMax, sqDefaultLockSecs)
		lockSecs = sqDefaultLockSecs
	}
	m.lockSecs = lockSecs
}

// sqAllow reports whether verification is allowed for the user.
func sqAllow(username string) bool {
	return globalSqLimitManager.allow(username)
}

func (m *sqLimitManager) userLock(username string) *sync.Mutex {
	lock, _ := m.userLocks.LoadOrStore(username, &sync.Mutex{})
	return lock.(*sync.Mutex)
}

// sqVerify serializes the allowance check, answer verification and outcome
// accounting for one user so concurrent requests cannot all pass allow()
// before any failure is recorded.
func sqVerify(username string, check func() ([]int, error)) ([]int, error) {
	return globalSqLimitManager.verify(username, check)
}

func (m *sqLimitManager) verify(username string, check func() ([]int, error)) ([]int, error) {
	lock := m.userLock(username)
	lock.Lock()
	defer lock.Unlock()

	if !m.allow(username) {
		return nil, errSqLimitLocked
	}

	failed, err := check()
	if err != nil {
		m.fail(username)
		return nil, err
	}

	if len(failed) == 0 {
		m.reset(username)
	} else {
		m.fail(username)
	}
	return failed, nil
}

// sqFail records one failed verification for the user.
func sqFail(username string) {
	globalSqLimitManager.fail(username)
}

// sqReset clears the verification limits of the user.
func sqReset(username string) {
	m := globalSqLimitManager
	lock := m.userLock(username)
	lock.Lock()
	defer lock.Unlock()
	m.reset(username)
}

// sqGetLimits returns the verification limit state of the user.
func sqGetLimits(username string) (locked bool, maxTries int, numFailures int, unlockTime time.Time) {
	return globalSqLimitManager.getLimits(username)
}

func (m *sqLimitManager) getState(username string) *sqLimitState {
	if m.states == nil {
		m.states = make(map[string]*sqLimitState)
	}
	s, ok := m.states[username]
	if !ok || s == nil {
		s = &sqLimitState{}
		m.states[username] = s
	}
	// Defensive check: a tampered state file must not be able to bypass the
	// lock by using a negative failure count.
	if s.NumFailures < 0 || s.NumFailures > sqMaxFailuresCap {
		logger.Warningf("[sqLimit] invalid NumFailures %d for user %s, reset to 0",
			s.NumFailures, username)
		s.NumFailures = 0
	}
	return s
}

func (m *sqLimitManager) lockDuration() time.Duration {
	lockSecs := m.lockSecs
	if lockSecs <= 0 {
		lockSecs = sqDefaultLockSecs
	}
	return time.Duration(lockSecs) * time.Second
}

func (m *sqLimitManager) allow(username string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.getState(username)
	if s.NumFailures < m.maxRetries {
		return true
	}
	// Defensive check: the counter reached the limit but no lock time was
	// recorded (e.g. state written by an older version).
	if s.LockAt.IsZero() {
		s.LockAt = time.Now()
		m.saveStates()
	}
	if time.Since(s.LockAt) >= m.lockDuration() {
		logger.Warningf("[sqLimit] lock expired for user=%s, resetting", username)
		s.NumFailures = 0
		s.LockAt = time.Time{}
		m.saveStates()
		return true
	}
	logger.Warningf("[sqLimit] verification denied, user=%s locked, failures=%d, maxRetries=%d",
		username, s.NumFailures, m.maxRetries)
	return false
}

func (m *sqLimitManager) fail(username string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.getState(username)
	s.NumFailures++
	// Saturation guard: an overflowing counter could wrap around and bypass allow().
	if s.NumFailures > sqMaxFailuresCap {
		s.NumFailures = sqMaxFailuresCap
	}
	if s.NumFailures >= m.maxRetries {
		s.LockAt = time.Now()
		logger.Warningf("[sqLimit] user=%s reached max retries (%d), locked until %v",
			username, m.maxRetries, s.LockAt.Add(m.lockDuration()))
	}
	m.saveStates()
}

func (m *sqLimitManager) reset(username string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if s, ok := m.states[username]; ok {
		s.NumFailures = 0
		s.LockAt = time.Time{}
		logger.Warningf("[sqLimit] reset limits for user=%s", username)
		m.saveStates()
	}
}

func (m *sqLimitManager) getLimits(username string) (locked bool, maxTries int, numFailures int, unlockTime time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	s := m.getState(username)
	maxTries = m.maxRetries

	if s.NumFailures >= m.maxRetries && !s.LockAt.IsZero() {
		lockDuration := m.lockDuration()
		if time.Since(s.LockAt) < lockDuration {
			locked = true
			unlockTime = s.LockAt.Add(lockDuration)
			numFailures = s.NumFailures
		} else {
			s.NumFailures = 0
			s.LockAt = time.Time{}
			m.saveStates()
			numFailures = 0
		}
	} else {
		numFailures = s.NumFailures
	}
	return
}

func (m *sqLimitManager) loadStates() {
	data, err := os.ReadFile(m.stateFile)
	if err != nil {
		if !os.IsNotExist(err) {
			logger.Warningf("[sqLimit] load states failed: %v", err)
		}
		return
	}
	var states map[string]*sqLimitState
	if err := json.Unmarshal(data, &states); err != nil {
		logger.Warningf("[sqLimit] unmarshal states failed: %v", err)
		return
	}
	if states == nil {
		states = make(map[string]*sqLimitState)
	}

	// Repair values that a tampered file or an older version may contain.
	for username, s := range states {
		if s == nil {
			logger.Warningf("[sqLimit] load: null state for %s, dropping", username)
			delete(states, username)
			continue
		}
		if s.NumFailures < 0 || s.NumFailures > sqMaxFailuresCap {
			logger.Warningf("[sqLimit] load: invalid NumFailures %d for %s, reset to 0",
				s.NumFailures, username)
			s.NumFailures = 0
		}
	}
	m.states = states
}

func (m *sqLimitManager) saveStates() {
	data, err := json.Marshal(m.states)
	if err != nil {
		logger.Warningf("[sqLimit] marshal states failed: %v", err)
		return
	}
	if err := utils.SyncWriteFile(m.stateFile, data, 0600); err != nil {
		logger.Warningf("[sqLimit] save states failed: %v", err)
	}
}
