package main

// 按 MAC 在系统 ARP 表里找设备当前 IP。
//
// 不用外部命令（arp/ifconfig）：实验发现从 Go 调用 arp 会返回空输出，
// 而同样的命令在 shell 里正常。改用 golang.org/x/net/route 直接读内核路由表，
// 这是 PF_ROUTE socket 的封装，稳定且不依赖 PATH。

import (
	"net"
	"strings"
	"syscall"

	"golang.org/x/net/route"
)

// FindIPByMAC 返回 MAC 对应的 IPv4 地址；找不到返回空串。
func FindIPByMAC(mac string) string {
	want := normMAC(mac)
	if want == "" {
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
		if normMAC(net.HardwareAddr(gw.Addr).String()) != want {
			continue
		}
		return net.IPv4(dst.IP[0], dst.IP[1], dst.IP[2], dst.IP[3]).String()
	}
	return ""
}

// normMAC 去掉每段前导零并统一小写（macOS 的 arp 输出会省略前导零）
func normMAC(m string) string {
	m = strings.ToLower(strings.TrimSpace(m))
	parts := strings.Split(m, ":")
	if len(parts) != 6 {
		return ""
	}
	for i, p := range parts {
		v := strings.TrimLeft(p, "0")
		if v == "" {
			v = "0"
		}
		parts[i] = v
	}
	return strings.Join(parts, ":")
}
