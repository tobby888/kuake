//go:build !windows

package quark

// windowsDeviceModel is only meaningful when the Windows desktop profile is
// explicitly selected in tests on another host.
func windowsDeviceModel() string { return "Windows" }
