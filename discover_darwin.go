//go:build darwin

package main

// 按 MAC 查 ARP 表得到当前 IPv4 地址。
//
// 直接读内核路由表（PF_ROUTE socket），不调外部 arp 命令——
// 实测从 Go 子进程调用 arp 会返回空输出。

import (
	"fmt"
	"net"
	"os/exec"
	"sync"
	"syscall"

	"golang.org/x/net/route"
)

func findIPByMAC(mac string) string {
	want, err := net.ParseMAC(mac)
	if err != nil {
		return ""
	}
	rib, err := route.FetchRIB(syscall.AF_INET, syscall.NET_RT_FLAGS, syscall.RTF_LLINFO)
	if err != nil {
		return ""
	}
	msgs, err := route.ParseRIB(syscall.NET_RT_FLAGS, rib)
	if err != nil {
		return ""
	}
	for _, m := range msgs {
		msg, ok := m.(*route.RouteMessage)
		if !ok || len(msg.Addrs) <= syscall.RTAX_GATEWAY {
			continue
		}
		dst, ok1 := msg.Addrs[syscall.RTAX_DST].(*route.Inet4Addr)
		gw, ok2 := msg.Addrs[syscall.RTAX_GATEWAY].(*route.LinkAddr)
		if !ok1 || !ok2 {
			continue
		}
		if !bytesEqual(gw.Addr, want) {
			continue
		}
		return net.IPv4(dst.IP[0], dst.IP[1], dst.IP[2], dst.IP[3]).String()
	}
	return ""
}

func bytesEqual(a []byte, b net.HardwareAddr) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sweep 并发 ping 一遍本机所在子网，触发内核填充 ARP 表。
// ARP 表只记录最近通信过的主机，摄像头刚换过 IP 时查不到。
func sweep() {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return
	}
	prefix := ""
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok || ipnet.IP.To4() == nil {
			continue
		}
		ip := ipnet.IP.To4()
		if ip.IsLoopback() || ip.IsLinkLocalUnicast() {
			continue
		}
		prefix = fmt.Sprintf("%d.%d.%d.", ip[0], ip[1], ip[2])
		break
	}
	if prefix == "" {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 64)
	for i := 1; i < 255; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(host string) {
			defer wg.Done()
			defer func() { <-sem }()
			exec.Command("/sbin/ping", "-c", "1", "-W", "200", "-t", "1", host).Run()
		}(fmt.Sprintf("%s%d", prefix, i))
	}
	wg.Wait()
}

func discoverCamera(mac string) string {
	if ip := findIPByMAC(mac); ip != "" {
		return ip
	}
	// 表里没有就扫一遍本机所在子网把 ARP 表填上再查。
	// ARP 表只记录最近通信过的主机，摄像头刚换过 IP 时查不到。
	sweep()
	return findIPByMAC(mac)
}
