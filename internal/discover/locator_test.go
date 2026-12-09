package discover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"syscall"
	"testing"
)

func ip(s string) net.IP { return net.ParseIP(s).To4() }

// 冷启动，没有 Static，发现成功。
func TestLocatorColdStart(t *testing.T) {
	calls := 0
	l := &Locator{Discover: func(context.Context) (net.IP, error) {
		calls++
		return ip("10.0.0.5"), nil
	}}
	got, err := l.Locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(ip("10.0.0.5")) {
		t.Fatalf("应返回 10.0.0.5，得到 %v", got)
	}
	if calls != 1 {
		t.Fatalf("Discover 应调用 1 次，得到 %d", calls)
	}
}

// last 可用时不再发现。
func TestLocatorUsesLast(t *testing.T) {
	calls := 0
	l := &Locator{Discover: func(context.Context) (net.IP, error) {
		calls++
		return ip("10.0.0.5"), nil
	}}
	l.Report(ip("10.0.0.9"), nil)
	for i := 0; i < 10; i++ {
		got, err := l.Locate(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if !got.Equal(ip("10.0.0.9")) {
			t.Fatalf("应返回 10.0.0.9，得到 %v", got)
		}
	}
	if calls != 0 {
		t.Fatalf("Discover 不应被调用，实际 %d 次", calls)
	}
}

// 连续两次连不上之后触发发现，并打印 IP 变更。
func TestLocatorRediscoversAfterUnreachable(t *testing.T) {
	calls := 0
	var logs []string
	l := &Locator{
		Discover: func(context.Context) (net.IP, error) {
			calls++
			return ip("10.0.0.77"), nil
		},
		Logf: func(f string, a ...any) { logs = append(logs, fmt.Sprintf(f, a...)) },
	}
	l.Report(ip("10.0.0.9"), nil)

	timeout := &timeoutErr{}
	// 第一次连不上：仍然用 last
	l.Report(ip("10.0.0.9"), timeout)
	got, _ := l.Locate(context.Background())
	if !got.Equal(ip("10.0.0.9")) {
		t.Fatalf("第一次失败后应还用 last，得到 %v", got)
	}
	// 第二次连不上：触发发现
	l.Report(ip("10.0.0.9"), timeout)
	got, err := l.Locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(ip("10.0.0.77")) {
		t.Fatalf("应发现到 10.0.0.77，得到 %v", got)
	}
	if calls != 1 {
		t.Fatalf("Discover 应调用 1 次，得到 %d", calls)
	}
	// 报告成功，应该打印 IP 变更
	l.Report(got, nil)
	found := false
	for _, s := range logs {
		if s == "discover: 摄像头 IP 变更 10.0.0.9 → 10.0.0.77" {
			found = true
		}
	}
	if !found {
		t.Fatalf("应打印 IP 变更，实际日志: %v", logs)
	}
}

// 认证失败不触发发现。
func TestLocatorAuthFailureNoDiscover(t *testing.T) {
	calls := 0
	l := &Locator{Discover: func(context.Context) (net.IP, error) {
		calls++
		return ip("10.0.0.77"), nil
	}}
	l.Report(ip("10.0.0.9"), nil)
	authErr := errors.New("lain: cannot login: bad localKey")
	for i := 0; i < 5; i++ {
		l.Report(ip("10.0.0.9"), authErr)
		if _, err := l.Locate(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if calls != 0 {
		t.Fatalf("认证失败不应触发发现，实际 %d 次", calls)
	}
	if !l.Last().Equal(ip("10.0.0.9")) {
		t.Fatalf("last 应保持 10.0.0.9，得到 %v", l.Last())
	}
}

// 发现失败时退回 Static。
func TestLocatorFallbackStatic(t *testing.T) {
	l := &Locator{
		Static:   ip("10.0.0.1"),
		Discover: func(context.Context) (net.IP, error) { return nil, errors.New("没有应答") },
	}
	got, err := l.Locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(ip("10.0.0.1")) {
		t.Fatalf("应退回 Static，得到 %v", got)
	}
}

// 发现失败且没有 Static，要返回错误。
func TestLocatorNoFallback(t *testing.T) {
	l := &Locator{Discover: func(context.Context) (net.IP, error) {
		return nil, errors.New("没有应答")
	}}
	if _, err := l.Locate(context.Background()); err == nil {
		t.Fatal("应当返回错误")
	}
}

// Disabled 时完全不发现。
func TestLocatorDisabled(t *testing.T) {
	calls := 0
	l := &Locator{
		Static:   ip("10.0.0.1"),
		Disabled: true,
		Discover: func(context.Context) (net.IP, error) { calls++; return nil, nil },
	}
	got, err := l.Locate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Equal(ip("10.0.0.1")) {
		t.Fatalf("应返回 Static，得到 %v", got)
	}
	if calls != 0 {
		t.Fatal("Disabled 时不应调用 Discover")
	}
}

// 并发调用不能有竞争。
func TestLocatorConcurrent(t *testing.T) {
	l := &Locator{Discover: func(context.Context) (net.IP, error) {
		return ip("10.0.0.5"), nil
	}}
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 50; j++ {
				_, _ = l.Locate(context.Background())
				l.Report(ip("10.0.0.5"), nil)
				l.Report(ip("10.0.0.5"), &timeoutErr{})
			}
		}()
	}
	wg.Wait()
}

// 错误分类：真实错误的典型形态。
func TestIsUnreachable(t *testing.T) {
	cases := []struct {
		err  error
		want bool
	}{
		{&timeoutErr{}, true},
		{fmt.Errorf("wrap: %w", &timeoutErr{}), true},
		{context.DeadlineExceeded, true},
		{fmt.Errorf("dial: %w", context.DeadlineExceeded), true},
		{&net.OpError{Op: "dial", Err: syscall.ECONNREFUSED}, true},
		{fmt.Errorf("wrap: %w", syscall.ECONNREFUSED), true},
		{errors.New("tutk: cannot login"), false},
		{errors.New("lan: wrong localKey"), false},
		{nil, false},
	}
	for _, c := range cases {
		if got := isUnreachable(c.err); got != c.want {
			t.Fatalf("%v: 期望 %v，得到 %v", c.err, c.want, got)
		}
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string   { return "i/o timeout" }
func (timeoutErr) Timeout() bool   { return true }
func (timeoutErr) Temporary() bool { return true }

type opErr struct{ err error }

func (o *opErr) Error() string   { return o.err.Error() }
func (o *opErr) Unwrap() error   { return o.err }
func (o *opErr) Timeout() bool   { return false }
func (o *opErr) Temporary() bool { return false }

func syscallECONNREFUSED() error { return &opErr{err: errConnRefused} }

var errConnRefused = &syscallErr{}

type syscallErr struct{}

func (s *syscallErr) Error() string { return "connection refused" }
func (s *syscallErr) Is(target error) bool {
	// 模拟 errors.Is(err, syscall.ECONNREFUSED)
	return target == targetConnRefused()
}

var targetConnRefused = func() error { return &connRefusedKey{} }

type connRefusedKey struct{}

func (c *connRefusedKey) Error() string { return "ECONNREFUSED" }

// macOS 上向同网段没人用的 IP 发起 TCP 连接会返回 EHOSTDOWN，
// 必须算作「连不上」，否则摄像头换 IP 后永远不触发发现。
func TestIsUnreachableHostDown(t *testing.T) {
	if !isUnreachable(&net.OpError{Op: "dial", Err: syscall.EHOSTDOWN}) {
		t.Fatal("EHOSTDOWN 应当算连不上")
	}
	if !isUnreachable(fmt.Errorf("lan: setup: %w", syscall.EHOSTDOWN)) {
		t.Fatal("包装过的 EHOSTDOWN 也要认")
	}
}
