//go:build !darwin && !linux

package main

// 其他平台没有实现按 MAC 查 ARP 表，只能用 --host 指定地址。

import "log"

func findIPByMAC(mac string) string { return "" }

func discoverCamera(mac string) string {
	log.Printf("当前平台不支持按 MAC 自动发现，请用 --host 指定地址")
	return ""
}
