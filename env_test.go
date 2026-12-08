package main

import (
	"os"
	"testing"
)

func TestEnvStr(t *testing.T) {
	v := ""
	os.Setenv("HAIMA_TEST_KEY", "from-env")
	defer os.Unsetenv("HAIMA_TEST_KEY")

	envStr(&v, "HAIMA_TEST_KEY")
	if v != "from-env" {
		t.Fatalf("期望 from-env，得到 %q", v)
	}
}

func TestEnvStrKeepsFlag(t *testing.T) {
	v := "from-flag"
	os.Setenv("HAIMA_TEST_KEY2", "from-env")
	defer os.Unsetenv("HAIMA_TEST_KEY2")

	envStr(&v, "HAIMA_TEST_KEY2")
	if v != "from-flag" {
		t.Fatalf("期望 from-flag，得到 %q", v)
	}
}

func TestNextBackoff(t *testing.T) {
	if got := nextBackoff(3e9); got != 6e9 {
		t.Fatalf("3s 应变成 6s，得到 %v", got)
	}
	if got := nextBackoff(4 * 60e9); got != 5*60e9 {
		t.Fatalf("超过上限应收敛到 5m，得到 %v", got)
	}
}
