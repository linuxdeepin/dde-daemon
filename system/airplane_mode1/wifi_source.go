// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package airplane_mode

import "sync"

const (
	// WifiChangeSourceAirplane means the WifiEnabled property change is a side
	// effect of switching airplane mode.
	WifiChangeSourceAirplane = "airplane"
	// WifiChangeSourceUser means a standalone WiFi toggle or an external
	// NetworkManager/rfkill change.
	WifiChangeSourceUser = "user"
)

const signalWifiEnabledChanged = "WifiEnabledChanged"

type wifiChangeRequest struct {
	seq    uint64
	target bool
	source string
}

// wifiChangeTracker correlates asynchronous NetworkManager WirelessEnabled
// callbacks with the operation that requested the change. The request queue is
// necessary because Enable/EnableWifi return before the NM property callback is
// dispatched, and rapid toggles may produce multiple in-flight transitions.
type wifiChangeTracker struct {
	mu          sync.Mutex
	seq         uint64
	expected    bool
	hasExpected bool
	pending     []wifiChangeRequest
}

func (t *wifiChangeTracker) clear() {
	t.mu.Lock()
	t.pending = nil
	t.hasExpected = false
	t.mu.Unlock()
}

func (t *wifiChangeTracker) reset(current bool) {
	t.mu.Lock()
	t.pending = nil
	t.expected = current
	t.hasExpected = true
	t.mu.Unlock()
}

// request records an expected NetworkManager WirelessEnabled transition.
// It returns tracked=false when the target equals the latest expected value
// because NM will not emit a property change in that case.
func (t *wifiChangeTracker) request(target bool, source string) (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.hasExpected && t.expected == target {
		return 0, false
	}

	t.seq++
	req := wifiChangeRequest{
		seq:    t.seq,
		target: target,
		source: source,
	}
	t.pending = append(t.pending, req)
	t.expected = target
	t.hasExpected = true
	return req.seq, true
}

func (t *wifiChangeTracker) cancel(seq uint64) {
	if seq == 0 {
		return
	}

	t.mu.Lock()
	defer t.mu.Unlock()

	for i, req := range t.pending {
		if req.seq != seq {
			continue
		}
		t.pending = append(t.pending[:i], t.pending[i+1:]...)
		break
	}

	if len(t.pending) > 0 {
		t.expected = t.pending[len(t.pending)-1].target
		t.hasExpected = true
	} else {
		t.hasExpected = false
	}
}

// consume resolves the source for an observed NetworkManager WirelessEnabled
// value. Requests superseded before an intermediate callback was emitted are
// dropped together with the matched request.
func (t *wifiChangeTracker) consume(observed bool) string {
	t.mu.Lock()
	defer t.mu.Unlock()

	for i, req := range t.pending {
		if req.target != observed {
			continue
		}
		source := req.source
		t.pending = append(t.pending[:0], t.pending[i+1:]...)
		if len(t.pending) > 0 {
			t.expected = t.pending[len(t.pending)-1].target
		} else {
			t.expected = observed
		}
		t.hasExpected = true
		return source
	}

	if len(t.pending) == 0 {
		t.expected = observed
		t.hasExpected = true
	}
	return WifiChangeSourceUser
}
