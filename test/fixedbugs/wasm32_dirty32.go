// run

// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// On wasm32, 32-bit values live in i64 locals and their upper 32 bits
// are undefined. Slicemask and pointer comparisons used to read all 64
// bits, so a slice bound or pointer offset computed by 32-bit arithmetic
// that wrapped could produce the wrong slice or comparison result.
// Found in esbuild's js_parser.loadNameFromRef.

package main

import "unsafe"

var s = "abcdefghijklmnopqrstuvwxyz"

var arr [16]byte

type ref struct{ sourceIndex, innerIndex uint32 }

// The esbuild pattern: a uint32 low bound and an int32 high bound
// derived from it. hi-lo folds to -int32(sourceIndex).
//
//go:noinline
func loadName(r ref) string {
	return s[r.innerIndex : int32(r.innerIndex)-int32(r.sourceIndex)]
}

//go:noinline
func sliceBytes(b []byte, lo, n uint32) []byte {
	return b[lo : int32(lo)-int32(n)]
}

//go:noinline
func ptrEq(lo, n uint32) bool {
	off := int(int32(lo) - int32(n))
	return unsafe.Add(unsafe.Pointer(&arr[0]), off) == unsafe.Pointer(&arr[8])
}

//go:noinline
func ptrNe(lo, n uint32) bool {
	off := int(int32(lo) - int32(n))
	return unsafe.Add(unsafe.Pointer(&arr[0]), off) != unsafe.Pointer(&arr[8])
}

func main() {
	neg3 := ^uint32(2) // int32(neg3) == -3
	if got := loadName(ref{sourceIndex: neg3, innerIndex: 5}); got != "fgh" {
		panic("loadName: got " + got + ", want fgh")
	}
	if got := string(sliceBytes([]byte(s), 5, neg3)); got != "fgh" {
		panic("sliceBytes: got " + got + ", want fgh")
	}
	if !ptrEq(5, neg3) {
		panic("ptrEq: got false, want true")
	}
	if ptrNe(5, neg3) {
		panic("ptrNe: got true, want false")
	}
}
