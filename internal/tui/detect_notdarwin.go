//go:build !darwin

package tui

func macPlayerPath(_ int, _ string) string { return "" }
