package driver_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/charterhq/charter/internal/driver"
)

type ch struct{ name string }

func (ch) Post(context.Context, driver.Message) (driver.MessageRef, error) {
	return driver.MessageRef{}, nil
}
func (ch) AskApproval(context.Context, driver.ApprovalRequest) (driver.MessageRef, error) {
	return driver.MessageRef{}, nil
}

func TestChannelBySystem(t *testing.T) {
	chat, tracker := ch{"chat"}, ch{"tracker"}
	two := driver.Set{Channels: map[string]driver.Channel{"chat": chat, "tracker": tracker}}
	if c, sys := two.Channel("", "tracker", "chat"); c != tracker || sys != "tracker" {
		t.Fatalf("first known system wins: %v %s", c, sys)
	}
	if c, _ := two.Channel("slack"); c != nil {
		t.Fatal("unknown system with two channels must not guess")
	}
	one := driver.Set{Channels: map[string]driver.Channel{"chat": chat}}
	if c, sys := one.Channel("slack"); c != chat || sys != "chat" {
		t.Fatalf("the only channel serves a run without a known system: %v %s", c, sys)
	}
}

type live struct{ off *driver.ErrNotConfigured }

func (l live) NotConfigured() *driver.ErrNotConfigured { return l.off }

func TestNotConfiguredIsLive(t *testing.T) {
	if _, off := driver.NotConfigured("tools", live{}); off {
		t.Fatal("a port that answers nil is configured")
	}
	e, off := driver.NotConfigured("tools", live{off: &driver.ErrNotConfigured{Port: "tools", Missing: []string{"x"}}})
	if !off || e.Missing[0] != "x" {
		t.Fatalf("a port that answers an error is off: %v %v", e, off)
	}
	if _, off := driver.NotConfigured("tools", nil); !off {
		t.Fatal("no driver is off")
	}
}

func TestToolErrorsDiffer(t *testing.T) {
	all := []error{driver.ErrDenied, driver.ErrOutcomeUnknown, driver.ErrNotConnected, driver.ErrNotSent}
	for i, a := range all {
		for j, b := range all {
			if (i == j) != errors.Is(fmt.Errorf("wrapped: %w", a), b) {
				t.Fatalf("%v and %v", a, b)
			}
		}
	}
}
