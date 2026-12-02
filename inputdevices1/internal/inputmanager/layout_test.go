// SPDX-FileCopyrightText: 2026 UnionTech Software Technology Co., Ltd.
//
// SPDX-License-Identifier: GPL-3.0-or-later

package inputmanager

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"testing"
	"time"
	"unsafe"
)

func TestSetKeyboardLayout(t *testing.T) {
	// Wayland uses the host byte order.
	var word binary.ByteOrder = binary.LittleEndian
	one := uint16(1)
	if *(*byte)(unsafe.Pointer(&one)) == 0 {
		word = binary.BigEndian
	}
	for _, rejected := range []bool{false, true} {
		t.Run(fmt.Sprintf("rejected=%t", rejected), func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "socket")
			listener, err := net.Listen("unix", path)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			t.Setenv("WAYLAND_DISPLAY", path)
			serverErr := make(chan error, 1)
			go func() {
				c, err := listener.Accept()
				if err != nil {
					serverErr <- err
					return
				}
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(2 * time.Second))
				words := func(values ...uint32) []byte {
					b := make([]byte, 4*len(values))
					for i, v := range values {
						word.PutUint32(b[4*i:], v)
					}
					return b
				}
				text := func(s string) []byte {
					b := make([]byte, 4+(len(s)+4)&^3)
					word.PutUint32(b, uint32(len(s)+1))
					copy(b[4:], s)
					return b
				}
				msg := func(id, op uint32, args []byte) []byte { return append(words(id, uint32(len(args)+8)<<16|op), args...) }
				global := func(name uint32, iface string, version uint32) []byte {
					return append(append(words(name), text(iface)...), words(version)...)
				}
				join := func(a, b, c, d string) []byte { return bytes.Join([][]byte{text(a), text(b), text(c), text(d)}, nil) }
				var failed []byte
				if rejected {
					failed = msg(7, 3, nil)
				}
				for _, step := range []struct{ request, reply []byte }{
					{msg(1, 1, words(2)), append(msg(2, 0, global(40, "treeland_input_manager_v1", 2)), msg(2, 0, global(41, "wl_seat", 8))...)},
					{msg(1, 0, words(3)), msg(3, 0, words(0))},
					{msg(2, 0, append(global(41, "wl_seat", 1), words(4)...)), msg(4, 0, words(2))},
					{msg(2, 0, append(global(40, "treeland_input_manager_v1", 2), words(5)...)), msg(5, 0, words(4, 4))},
					{msg(1, 0, words(6)), msg(6, 0, words(0))},
					{msg(5, 3, words(7, 4)), append(msg(7, 5, join("us", "pc105", "", "grp:alt_shift_toggle")), msg(7, 4, nil)...)},
					{msg(7, 4, join("cz,us", "pc105", "qwerty,", "grp:alt_shift_toggle")), nil},
					{msg(7, 3, nil), failed},
					{msg(1, 0, words(8)), msg(8, 0, words(0))},
				} {
					got := make([]byte, len(step.request))
					if _, err := io.ReadFull(c, got); err != nil {
						serverErr <- err
						return
					}
					if !bytes.Equal(got, step.request) {
						serverErr <- fmt.Errorf("request %x, want %x", got, step.request)
						return
					}
					if _, err := c.Write(step.reply); err != nil {
						serverErr <- err
						return
					}
				}
				serverErr <- nil
			}()
			if err := SetKeyboardLayout("cz,us", "qwerty,"); (err != nil) != rejected {
				t.Errorf("SetKeyboardLayout: %v", err)
			}
			if err := <-serverErr; err != nil {
				t.Fatal(err)
			}
		})
	}
}
