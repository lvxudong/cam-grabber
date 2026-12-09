// Package discover 按设备身份在局域网里找摄像头当前的 IP。
//
// 只用协议自带的发现机制：TUTK 用 UDP 32761 局域网搜索，涂鸦用 UDP
// 6666/6667/7000 广播。不扫网段，不调用外部命令。
package discover

import "net"

// BroadcastTargets 返回本机每个可用 IPv4 网卡的子网广播地址。
//
// 不要只发 255.255.255.255：在 macOS 上，发往这个地址的包只会从默认
// 路由所在的网卡出去。机器接了多张网卡，或者开着 VPN 时，摄像头所在的
// 网段可能收不到。
func BroadcastTargets() []net.IP {
	ifcs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []net.IP
	for _, ifc := range ifcs {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagBroadcast == 0 ||
			ifc.Flags&net.FlagLoopback != 0 || ifc.Flags&net.FlagPointToPoint != 0 {
			continue
		}
		addrs, err := ifc.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip4 := ipn.IP.To4()
			if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
				continue
			}
			ones, bits := ipn.Mask.Size()
			// /31、/32 没有广播地址
			if bits != 32 || ones > 30 {
				continue
			}
			b := make(net.IP, 4)
			for i := 0; i < 4; i++ {
				b[i] = ip4[i] | ^ipn.Mask[i]
			}
			out = append(out, b)
		}
	}
	return out
}

// LocalIPv4 返回某个广播地址对应的本机地址，需要填进涂鸦探测包的
// JSON 里（字段名是 ip）。找不到时返回 nil。
func LocalIPv4() net.IP {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	for _, a := range addrs {
		ipn, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		ip4 := ipn.IP.To4()
		if ip4 == nil || ip4.IsLoopback() || ip4.IsLinkLocalUnicast() {
			continue
		}
		return ip4
	}
	return nil
}

// WithPort 给每个地址配上同一个端口。
func WithPort(ips []net.IP, port int) []*net.UDPAddr {
	out := make([]*net.UDPAddr, 0, len(ips))
	for _, ip := range ips {
		out = append(out, &net.UDPAddr{IP: ip, Port: port})
	}
	return out
}
