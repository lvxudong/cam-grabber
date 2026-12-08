//go:build linux

package main

// 按 MAC 查 /proc/net/arp 得到当前 IPv4 地址。

import (
	"bufio"
	"net"
	"os"
	"strings"
)

func findIPByMAC(mac string) string {
	want, err := net.ParseMAC(mac)
	if err != nil {
		return ""
	}
	f, err := os.Open("/proc/net/arp")
	if err != nil {
		return ""
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	sc.Scan() // 跳过表头
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 4 {
			continue
		}
		// IP  HW type  Flags  HW address  Mask  Device
		hw, err := net.ParseMAC(fields[3])
		if err != nil {
			continue
		}
		if hw.String() != want.String() {
			continue
		}
		if net.ParseIP(fields[0]) != nil {
			return fields[0]
		}
	}
	return ""
}

func discoverCamera(mac string) string {
	for i := 0; i < 3; i++ {
		if ip := findIPByMAC(mac); ip != "" {
			return ip
		}
	}
	return ""
}
