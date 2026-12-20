//go:build !windows

package engine

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"unicode/utf8"
)

// hardware reads firmware metadata at startup. Android keeps its app-provided device name.
func hardware() *[2]string {
	var info [2]string
	switch runtime.GOOS {
	case "darwin":
		info[0] = "Apple"
		if data, err := exec.Command("/usr/sbin/sysctl", "-n", "hw.model").Output(); err == nil && utf8.Valid(data) {
			info[1], _, _ = strings.Cut(string(data), "\n")
		}
	case "linux":
		for i, name := range [...]string{"sys_vendor", "product_name"} {
			if data, err := os.ReadFile("/sys/class/dmi/id/" + name); err == nil && utf8.Valid(data) {
				info[i], _, _ = strings.Cut(string(data), "\n")
			}
		}
	default:
		return nil
	}
	return &info
}
