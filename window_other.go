//go:build !linux

package main

const (
	defaultWindowMaxWidth  = 0
	defaultWindowMaxHeight = 0
)

func clearWindowMaxSizeConstraint(minWidth, minHeight int) {}
