//go:build !windows

package main

// Headless platforms have no window to surface and are used for
// development and tests only; every launch is its own instance.
func claimInstance() bool { return true }
