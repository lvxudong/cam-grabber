package discover

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"syscall"
	"time"
)

// Locator 决定每一轮该往哪个 IP 发起连接。
//
// 绝大多数情况下走的都是「上次成功过的 IP」，只有连不上时才现场发现。
// 认证失败（密码或 localKey 错）不算连不上，不会触发发现——否则配错
// 参数时会不停地广播。
type Locator struct {
	// Static 是 --ip / --host 给的值，可以为空。
	Static net.IP
	// Discover 由具体协议注入：TUTK 或 Tuya。
	Discover func(ctx context.Context) (net.IP, error)
	// Timeout 是单次发现的超时，默认 5 秒。
	Timeout time.Duration
	// Disabled 为 true 时完全退回固定 IP 的行为。
	Disabled bool
	Logf     func(string, ...any)

	once    sync.Once
	mu      sync.Mutex
	last    net.IP
	unreach int // 连续「连不上」的次数
}

// defaults 只填一次。Locate 和 Report 都会被并发调用，不能用普通赋值。
func (l *Locator) defaults() {
	l.once.Do(func() {
		if l.Timeout == 0 {
			l.Timeout = 5 * time.Second
		}
		if l.Logf == nil {
			l.Logf = func(string, ...any) {}
		}
	})
}

// Locate 返回本轮要尝试的 IP。
//
//  1. 有上次成功的 IP 且没被标记为不可达 → 直接用它
//  2. 连续两次连不上 → 不管有没有 last 都现场发现
//  3. 发现关闭或失败 → 有 Static 就用 Static
//  4. 都没有 → 返回错误，交给外层退避
func (l *Locator) Locate(ctx context.Context) (net.IP, error) {
	l.defaults()

	l.mu.Lock()
	last := l.last
	unreach := l.unreach
	static := l.Static
	l.mu.Unlock()

	if last != nil && unreach < 2 {
		return last, nil
	}

	if l.Disabled || l.Discover == nil {
		if static != nil {
			return static, nil
		}
		if last != nil {
			return last, nil
		}
		return nil, errors.New("discover: 没有 IP 可用，也没有开自动发现")
	}

	dctx, cancel := context.WithTimeout(ctx, l.Timeout)
	defer cancel()
	ip, err := l.Discover(dctx)
	if err != nil {
		if static != nil {
			l.Logf("discover: 发现失败（%v），退回 --ip 指定的 %v", err, static)
			return static, nil
		}
		if last != nil {
			l.Logf("discover: 发现失败（%v），继续用上次的 %v", err, last)
			return last, nil
		}
		return nil, fmt.Errorf("discover: 发现失败，也没有 --ip 兜底: %w", err)
	}
	return ip, nil
}

// Report 由会话层在每一轮结束时调用。
//
//	err == nil           → 记下这次用的 IP；如果和上次不同，打一条「IP 变更」
//	isUnreachable(err)   → 计数加一，下一轮触发发现
//	其他错误（认证失败）  → 什么都不改
func (l *Locator) Report(ip net.IP, err error) {
	l.defaults()
	if ip == nil {
		return
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	switch {
	case err == nil:
		if l.last != nil && !l.last.Equal(ip) {
			l.Logf("discover: 摄像头 IP 变更 %v → %v", l.last, ip)
		}
		l.last = ip
		l.unreach = 0
	case isUnreachable(err):
		l.unreach++
	default:
		// 认证失败之类的，保持不动，避免配错参数时反复广播
	}
}

// Last 返回上次成功建立会话用的 IP。测试和日志用。
func (l *Locator) Last() net.IP {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.last
}

// isUnreachable 判断一个错误是不是「连不上」。
//
// 必须用 errors.Is / errors.As，不能匹配字符串——lan 和 tutk 的错误都
// 层层包装过。
func isUnreachable(err error) bool {
	if err == nil {
		return false
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	// macOS 上向同一网段里一个没人用的 IP 发起 TCP 连接，ARP 解析失败后
	// 通常返回 EHOSTDOWN，而不是超时或 EHOSTUNREACH。漏了它的话，摄像头
	// 换了 IP 时会被当成认证错误，永远不触发发现。
	return errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.EHOSTDOWN) ||
		errors.Is(err, syscall.EHOSTUNREACH) ||
		errors.Is(err, syscall.ENETUNREACH) ||
		errors.Is(err, context.DeadlineExceeded)
}
