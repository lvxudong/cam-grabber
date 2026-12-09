package discover

import (
	"context"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	lan "github.com/lvxudong/cam-grabber/third_party/tuyalan"
	"github.com/lvxudong/cam-grabber/tutk"
)

func TestBroadcastTargetsSane(t *testing.T) {
	for _, ip := range BroadcastTargets() {
		if ip.To4() == nil {
			t.Fatalf("%v 不是 IPv4", ip)
		}
		if ip.IsLoopback() {
			t.Fatalf("%v 是回环地址", ip)
		}
		if ip.IsUnspecified() {
			t.Fatalf("%v 是全零地址", ip)
		}
	}
}

// 用本机 UDP 服务充当假设备，应答一次搜索包。
func TestTUTKFakeResponder(t *testing.T) {
	srv, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()

	plain, err := os.ReadFile("testdata/tutk_reply.bin")
	if err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	replies := 0
	go func() {
		buf := make([]byte, 2048)
		for {
			n, from, err := srv.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n < 16 {
				continue
			}
			mu.Lock()
			replies++
			mu.Unlock()
			srv.WriteToUDP(tutk.TransCodePartial(nil, plain), from)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	targets := []*net.UDPAddr{{IP: net.IPv4(127, 0, 0, 1), Port: srv.LocalAddr().(*net.UDPAddr).Port}}
	ip, err := TUTK(ctx, "FDK8X6ZZVWEW62B1111A", targets)
	if err != nil {
		t.Fatalf("应当找到设备: %v", err)
	}
	if !ip.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("应当返回 127.0.0.1，得到 %v", ip)
	}
	mu.Lock()
	defer mu.Unlock()
	if replies == 0 {
		t.Fatal("假设备没有收到搜索包")
	}
}

func TestTUTKTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	targets := []*net.UDPAddr{{IP: net.IPv4(127, 0, 0, 1), Port: 1}}
	start := time.Now()
	_, err := TUTK(ctx, "FDK8X6ZZVWEW62B1111A", targets)
	if err == nil {
		t.Fatal("没有应答时应当返回错误")
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("超时后应当很快返回，实际用了 %v", d)
	}
}

// 只认 gwId 匹配的设备，其他设备（以及自己的探测包）要过滤掉。
func TestTuyaListenFakeDevice(t *testing.T) {
	key := TuyaUDPKey()
	bcast, err := lan_PackBroadcast(key, `{"ip":"10.0.0.9","gwId":"fake-dev-id","version":"3.5"}`)
	if err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)

	go func() {
		time.Sleep(150 * time.Millisecond)
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < 5; i++ {
			c.Write(bcast)
			time.Sleep(100 * time.Millisecond)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	info, ip, err := Tuya(ctx, "fake-dev-id", []int{port}, false, nil, net.IPv4(127, 0, 0, 1))
	if err != nil {
		t.Fatalf("应当找到设备: %v", err)
	}
	if info.GwID != "fake-dev-id" {
		t.Fatalf("gwId 不对: %q", info.GwID)
	}
	if ip.String() != "10.0.0.9" {
		t.Fatalf("应当用 JSON 里的 ip，得到 %v", ip)
	}
}

// 别的设备（gwId 不匹配）不能被发现。
func TestTuyaIgnoresOtherDevices(t *testing.T) {
	key := TuyaUDPKey()
	bcast, _ := lan_PackBroadcast(key, `{"ip":"10.0.0.8","gwId":"other","version":"3.5"}`)
	port := freeUDPPort(t)

	go func() {
		time.Sleep(100 * time.Millisecond)
		c, err := net.DialUDP("udp4", nil, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
		if err != nil {
			return
		}
		defer c.Close()
		for i := 0; i < 4; i++ {
			c.Write(bcast)
			time.Sleep(100 * time.Millisecond)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 700*time.Millisecond)
	defer cancel()
	if _, _, err := Tuya(ctx, "wanted", []int{port}, false, nil, net.IPv4(127, 0, 0, 1)); err == nil {
		t.Fatal("gwId 不匹配时不应返回设备")
	}
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// lan_PackBroadcast 造一个 3.5 的广播包，模拟设备发出的。
func lan_PackBroadcast(key []byte, jsonBody string) ([]byte, error) {
	return lan.Pack6699(key, []byte("0123456789ab"), 1, 0x13, []byte(jsonBody))
}
