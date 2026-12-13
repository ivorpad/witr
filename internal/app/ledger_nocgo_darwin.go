//go:build !cgo

package app

const hasSwapLedger = false

func swapInBytes(int) *int64 { return nil }
