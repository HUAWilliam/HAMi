package main

import (
	"context"
	"testing"
	"time"

	dpapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

func mkWholeInstances(n int) []DeviceInstance {
	out := make([]DeviceInstance, 0, n)
	for i := 0; i < n; i++ {
		out = append(out, DeviceInstance{Card: CardInfo{PPU: i, Model: "PPU-ZW810E"}})
	}
	return out
}

func TestUpdateSkipsUnchanged(t *testing.T) {
	s := newServer("alibabacloud.com/ppu", t.TempDir(), nil)
	insts := mkWholeInstances(3)
	s.Update(insts)
	if len(s.updates) != 1 {
		t.Fatalf("first update should push, channel len=%d", len(s.updates))
	}
	s.Update(mkWholeInstances(3))
	if len(s.updates) != 1 {
		t.Fatalf("unchanged update should be skipped, channel len=%d", len(s.updates))
	}
	s.Update(mkWholeInstances(2))
	if len(s.updates) != 2 {
		t.Fatalf("changed update should push, channel len=%d", len(s.updates))
	}
}

// lwFakeStream 实现 ListAndWatch 的最小 stream 面（Send/Context）。
type lwFakeStream struct {
	dpapi.DevicePlugin_ListAndWatchServer
	ctx  context.Context
	sent int
}

func (f *lwFakeStream) Send(*dpapi.ListAndWatchResponse) error {
	f.sent++
	return nil
}

func (f *lwFakeStream) Context() context.Context { return f.ctx }

func TestListAndWatchExitSignalsWatchdog(t *testing.T) {
	s := newServer("alibabacloud.com/ppu", t.TempDir(), mkWholeInstances(2))
	ctx, cancel := context.WithCancel(context.Background())
	stream := &lwFakeStream{ctx: ctx}

	done := make(chan error, 1)
	go func() {
		done <- s.ListAndWatch(&dpapi.Empty{}, stream)
	}()
	<-time.After(50 * time.Millisecond)
	if stream.sent != 1 {
		t.Fatalf("initial list not sent, sent=%d", stream.sent)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ListAndWatch returned err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListAndWatch did not exit on context cancel")
	}
	select {
	case <-s.lwExit:
	default:
		t.Fatal("lwExit signal missing after ListAndWatch exit")
	}
}

func TestListAndWatchExitOnStop(t *testing.T) {
	s := newServer("alibabacloud.com/ppu", t.TempDir(), mkWholeInstances(1))
	stream := &lwFakeStream{ctx: context.Background()}
	done := make(chan error, 1)
	go func() {
		done <- s.ListAndWatch(&dpapi.Empty{}, stream)
	}()
	close(s.stop)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ListAndWatch returned err: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ListAndWatch did not exit on stop")
	}
	select {
	case <-s.lwExit:
	default:
		t.Fatal("lwExit signal missing after stop exit")
	}
}
