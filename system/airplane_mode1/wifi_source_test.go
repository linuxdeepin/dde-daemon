// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package airplane_mode

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWifiChangeTrackerRequestAndConsume(t *testing.T) {
	var tracker wifiChangeTracker
	tracker.reset(true)

	seq, tracked := tracker.request(false, WifiChangeSourceAirplane)
	assert.True(t, tracked)
	assert.NotZero(t, seq)
	assert.Equal(t, WifiChangeSourceAirplane, tracker.consume(false))

	// External change not initiated through block() defaults to user.
	assert.Equal(t, WifiChangeSourceUser, tracker.consume(true))
}

func TestWifiChangeTrackerSkipsNoopRequest(t *testing.T) {
	var tracker wifiChangeTracker
	tracker.reset(true)

	_, tracked := tracker.request(true, WifiChangeSourceUser)
	assert.False(t, tracked)
	assert.Equal(t, WifiChangeSourceUser, tracker.consume(true))
}

func TestWifiChangeTrackerRapidToggleOrder(t *testing.T) {
	var tracker wifiChangeTracker
	tracker.reset(true)

	seq1, tracked := tracker.request(false, WifiChangeSourceAirplane)
	assert.True(t, tracked)
	seq2, tracked := tracker.request(true, WifiChangeSourceUser)
	assert.True(t, tracked)
	assert.NotEqual(t, seq1, seq2)

	assert.Equal(t, WifiChangeSourceAirplane, tracker.consume(false))
	assert.Equal(t, WifiChangeSourceUser, tracker.consume(true))
}

func TestWifiChangeTrackerCoalescedCallback(t *testing.T) {
	var tracker wifiChangeTracker
	tracker.reset(true)

	_, tracked := tracker.request(false, WifiChangeSourceAirplane)
	assert.True(t, tracked)
	_, tracked = tracker.request(true, WifiChangeSourceUser)
	assert.True(t, tracked)

	// If the intermediate false callback was coalesced, the final true
	// callback must resolve to the latest matching request and drop stale ones.
	assert.Equal(t, WifiChangeSourceUser, tracker.consume(true))
	assert.Equal(t, WifiChangeSourceUser, tracker.consume(true))
}

func TestWifiChangeTrackerRepeatedTarget(t *testing.T) {
	var tracker wifiChangeTracker
	tracker.reset(true)

	_, tracked := tracker.request(false, WifiChangeSourceAirplane)
	assert.True(t, tracked)
	// Repeating the same target does not produce another NM property change.
	_, tracked = tracker.request(false, WifiChangeSourceUser)
	assert.False(t, tracked)
	assert.Equal(t, WifiChangeSourceAirplane, tracker.consume(false))
}

func TestWifiChangeTrackerCancel(t *testing.T) {
	var tracker wifiChangeTracker
	tracker.reset(true)

	seq, tracked := tracker.request(false, WifiChangeSourceAirplane)
	assert.True(t, tracked)
	tracker.cancel(seq)

	assert.Equal(t, WifiChangeSourceUser, tracker.consume(false))
}
