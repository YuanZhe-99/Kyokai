package engine

import "golang.org/x/sys/windows/registry"

// hardware reads the firmware vendor and product once at engine startup.
// Missing values stay empty, as with the ABI 11 core probe.
func hardware() *[2]string {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
	if err != nil {
		return nil
	}
	defer key.Close()
	var info [2]string
	for i, name := range [...]string{"SystemManufacturer", "SystemProductName"} {
		if value, kind, err := key.GetStringValue(name); err == nil && kind == registry.SZ {
			info[i] = value
		}
	}
	return &info
}
