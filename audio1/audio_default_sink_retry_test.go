// SPDX-License-Identifier: GPL-3.0-or-later

package audio

import (
	"os"
	"os/exec"
	"testing"
	"time"

	dbus "github.com/godbus/dbus/v5"
	"github.com/linuxdeepin/go-lib/dbusutil"
	"github.com/linuxdeepin/go-lib/pulse"
)

// Run with DDE_TEST_ISOLATED_PULSE=1 in dbus-run-session, and PULSE_SERVER
// pointing to a disposable PulseAudio or pipewire-pulse instance.
func TestDefaultSinkRetryWithoutServerEvent(t *testing.T) {
	if os.Getenv("DDE_TEST_ISOLATED_PULSE") != "1" || os.Getenv("PULSE_SERVER") == "" {
		t.Skip("requires an isolated Pulse server and session bus")
	}
	pactl := func(args ...string) {
		t.Helper()
		if output, err := exec.Command("pactl", args...).CombinedOutput(); err != nil {
			t.Fatalf("pactl %v: %v: %s", args, err, output)
		}
	}
	const speakerName = "dde_test_speaker"
	const otherName = "dde_test_other"
	for _, name := range []string{nullSinkName, speakerName, otherName} {
		pactl("load-module", "module-null-sink", "sink_name="+name)
	}
	pactl("set-default-sink", nullSinkName)

	service, err := dbusutil.NewSessionService()
	if err != nil {
		t.Fatal(err)
	}
	ctx := pulse.GetContext()
	a := &Audio{
		service:       service,
		ctx:           ctx,
		DefaultSink:   "/",
		DefaultSource: "/",
		sinks:         make(map[uint32]*Sink),
		eventChan:     make(chan *pulse.Event, 100),
		quit:          make(chan struct{}),
	}
	if err := service.Export(dbusPath, a); err != nil {
		t.Fatal(err)
	}
	for _, sinkInfo := range ctx.GetSinkList() {
		if sinkInfo.Name == speakerName || sinkInfo.Name == otherName {
			a.addSink(sinkInfo)
		}
	}
	var speakerPath dbus.ObjectPath
	for _, sink := range a.sinks {
		if sink.Name == speakerName {
			speakerPath = sink.getPath()
		}
	}
	if speakerPath == "" || len(a.sinks) != 2 {
		t.Fatalf("expected both test sinks, got %v", a.Sinks)
	}

	// Keep Pulse events out of the loop to exercise recovery when the normal
	// default-change notification is unavailable.
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.handleEvent(a.eventChan, a.quit)
	}()
	t.Cleanup(func() {
		close(a.quit)
		<-done
	})
	defaultPath := func() dbus.ObjectPath {
		a.PropsMu.RLock()
		defer a.PropsMu.RUnlock()
		return a.DefaultSink
	}
	time.Sleep(1200 * time.Millisecond)
	if path := defaultPath(); path != "/" {
		t.Fatalf("a fallback sink should leave DefaultSink unset, got %s", path)
	}

	pactl("set-default-sink", speakerName)
	deadline := time.Now().Add(4 * time.Second)
	for defaultPath() != speakerPath && time.Now().Before(deadline) {
		time.Sleep(25 * time.Millisecond)
	}
	if path := defaultPath(); path != speakerPath {
		t.Fatalf("DefaultSink did not recover without a server event, got %s, want %s", path, speakerPath)
	}

	pactl("set-default-sink", otherName)
	time.Sleep(1200 * time.Millisecond)
	if path := defaultPath(); path != speakerPath {
		t.Fatalf("recovery should stop after publishing a valid sink, got %s, want %s", path, speakerPath)
	}
}
