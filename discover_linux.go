//go:build linux

package main

// 按 MAC 查 /proc/net/arp 得到当前 IPv4 地址。
// 表里没有时先扫一遍子网把表填上再查。

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
)

func readARP(mac string) string {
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
		hw, err := net.ParseMAC(fields[3])
		if err != nil || hw.String() != want.String() {
			continue
		}
		if ip := net.ParseIP(fields[0]); ip != nil {
			return fields[0]
		}
	}
	return ""
}

// sweep 并发 ping 一遍本机所在 /24，触发内核填充 ARP 表。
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
			exec.Command("/bin/ping", "-c", "1", "-W", "1", host).Run()
		}(fmt.Sprintf("%s%d", prefix, i))
	}
	wg.Wait()
}

func findIPByMAC(mac string) string {
	if ip := readARP(mac); ip != "" {
		return ip
	}
	sweep()
	return readARP(mac)
}

func discoverCamera(mac string) string {
	return findIPByMAC(mac)
}
