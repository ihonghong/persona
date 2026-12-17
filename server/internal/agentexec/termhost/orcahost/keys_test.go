package orcahost

import (
	"context"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
)

// Keys become xterm bytes, modifiers included; keys that only move or interrupt do not count as typing.
func TestOrcaKeyBytes(t *testing.T) {
	for k, want := range map[string]string{
		"enter": "\r", "backspace": "\x7f", "ctrl+c": "\x03", "tab": "\t", "1": "1", "y": "y", "down": "\x1b[B",
		"space": " ", "ctrl+space": "\x00", "alt+b": "\x1bb", "alt+left": "\x1b[1;3D", "ctrl+left": "\x1b[1;5D",
		"shift+right": "\x1b[1;2C", "ctrl+up": "\x1b[1;5A", "f1": "\x1bOP", "f5": "\x1b[15~", "f12": "\x1b[24~",
		"shift+f1": "\x1b[1;2P", "delete": "\x1b[3~", "insert": "\x1b[2~", "pageup": "\x1b[5~", "home": "\x1b[H",
		"alt+backspace": "\x1b\x7f", "alt+space": "\x1b ", "alt+tab": "\x1b\t", "shift+a": "A", "alt+2": "\x1b2",
		"shift+enter": "\x1b\r", "ctrl+enter": "\x1b[13;5u", "ctrl+a": "\x01", "esc": "\x1b",
	} {
		if got, ok := KeyBytes(k); !ok || got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	for _, k := range []string{"hyper+q", "f0", "ctrl+tab", ""} {
		if b, ok := KeyBytes(k); ok {
			t.Errorf("%q has bytes %q", k, b)
		}
	}
	for b, typing := range map[string]bool{"\r": false, "\x1b": false, "\x1b[1;3D": false, "\x1bOP": false, "\x03": false,
		"y": true, " ": true, "\x1bb": true, "\x1b[15~": false} {
		if orcaTypes(b) != typing {
			t.Errorf("orcaTypes(%q) = %v", b, !typing)
		}
	}
}

// Pressing keys stops between keys when the caller gives up.
func TestOrcaKeysHonourContext(t *testing.T) {
	o, h, _ := plainHost(t)
	if _, _, err := h.terminals(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := h.SendKeys(ctx, host.PaneRef{Kind: host.Orca, ID: "tab1:leaf1"}, "esc", "esc", "esc")
	if err == nil || len(o.Writes()) > 1 {
		t.Errorf("keys after cancel: %v, %d writes", err, len(o.Writes()))
	}
}
