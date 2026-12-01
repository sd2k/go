// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build wasip3

// Package wasi provides constants and helpers for the WebAssembly Component
// Model async ABI used by WASI preview 3 (wasip3).
//
// This package isolates CM-specific conventions from the rest of the Go
// runtime, making changes to the standard library easier to review.
//
// # GC Safety
//
// On wasm32, linear memory addresses and Go pointers share the same 32-bit
// address space. The GC uses static type information to decide which fields
// to trace: *byte is traced, int32 and [N]byte are not.
//
// Result/variant/option return values from wasmimport calls are represented
// as tagged unions. The payload area uses [N]byte — the GC never traces
// union payloads for pointers. This avoids the GC "shape" problem where
// a pointer-typed union field (e.g. *byte) would cause the GC to trace
// garbage bits when the union holds a non-pointer case (e.g. an error code).
//
// String and list data returned by the host lives in cabi_realloc buffers.
// They come from runtime persistentalloc, outside the GC heap, so the GC
// never traces or frees them. Each allocation is prefixed with an 8-byte
// header that stores the buffer's total size (header + data). The host
// receives a pointer past the header.
//
// # Buffer Lifecycle
//
// When the host returns a string or list, it calls cabi_realloc to allocate
// space in linear memory. The host may do this at any point the component
// model allows, including between callbacks while the runtime is parked in
// netpoll on g0 without a P, so cabi_realloc must not use the GC allocator.
// It pops a buffer from a free list, or takes fresh persistentalloc memory.
// The pointer returned to the host points past the 8-byte header.
//
//  1. cabi_realloc allocates [header | data...] and returns &data
//  2. Host writes string/list data into the data area
//  3. Go code copies data out (CopyString, generated wrappers, etc.)
//  4. FreeRealloc(ptr) backs up to the header, reads the size, and pushes
//     the buffer onto the free list for reuse
//
// A buffer is never handed out again until FreeRealloc returns it, so the
// several reallocs of one lowering always get distinct buffers. Buffers are
// never returned to the OS: the pool's footprint is its peak use, rounded
// up to powers of two, so one 40 MiB list result reserves 64 MiB for good.
// Returning large classes to the OS is a possible later improvement.
//
// No scanning or lookup is needed — allocation and freeing are both O(1).
package wasi

import "unsafe"

// ByteBuffer holds a (ptr, len) pair returned by the canonical ABI for
// list<u8> payloads inside result structs. Unlike raw int32 pairs, ByteBuffer
// carries the data as a single value and provides CopyInto for safe extraction.
type ByteBuffer struct{ Ptr, Len int32 }

// CopyInto copies the list<u8> data from linear memory into dst, frees the
// cabi_realloc buffer, and zeroes the ByteBuffer to prevent double-free.
// Returns the number of bytes copied.
func (b *ByteBuffer) CopyInto(dst []byte) int {
	if b.Len == 0 || b.Ptr == 0 {
		return 0
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(b.Ptr))), b.Len)
	n := copy(dst, src)
	FreeRealloc(b.Ptr)
	b.Ptr = 0
	b.Len = 0
	return n
}

// alwaysFalse is used by KeepAlive to prevent the compiler from eliminating
// the reference. This is the same pattern as runtime.KeepAlive (which uses
// cgoAlwaysFalse). Having a local copy here breaks the import cycle:
// internal/wasi sub-packages no longer need to import "runtime".
var alwaysFalse bool

// KeepAlive marks its argument as reachable at the point of the call.
// This ensures that the object is not freed, and its finalizer is not run,
// before the point in the program where KeepAlive is called.
//
// This is a local copy of runtime.KeepAlive. The real runtime.KeepAlive is
// a compiler intrinsic for liveness analysis; this copy works by preventing
// the compiler from proving the reference is dead (via a never-true var).
// Having the copy here avoids importing "runtime", which would create an
// import cycle since runtime imports internal/wasi sub-packages.
func KeepAlive(x any) {
	if alwaysFalse {
		println(x)
	}
}

// StringToPtr converts a Go string to its canonical ABI representation
// as (ptr, len) int32 pair for passing to wasmimport functions.
//
// The returned int32 pointer is not traced by the GC. Callers must ensure
// the original string remains reachable (e.g. via runtime.KeepAlive) until
// the wasmimport call that consumes the pointer has returned.
func StringToPtr(s string) (int32, int32) {
	return int32(uintptr(unsafe.Pointer(unsafe.StringData(s)))), int32(len(s))
}

// CopyString copies a canonical ABI (ptr, len) string from linear memory
// into a Go-owned string and frees the cabi_realloc buffer that backs it.
// The returned string does not reference linear memory.
func CopyString(ptr int32, length int32) string {
	if length == 0 {
		return ""
	}
	src := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), length)
	dst := make([]byte, length)
	copy(dst, src)
	FreeRealloc(ptr)
	return unsafe.String(unsafe.SliceData(dst), len(dst))
}

// --- cabi_realloc ---
//
// Each allocation is structured as [header (8 bytes) | data...].
// The header stores the total buffer size as an int32 at offset 0.
// The 8-byte header maintains alignment for the data area.
//
// Freed buffers are kept in size-class free lists (power-of-2 sizes
// starting at 16 bytes) for O(1) reuse. All buffers within a size class
// have the same capacity, so any buffer from the right list fits. The lists
// are intrusive: a free buffer's header holds the address of the next one,
// so neither allocating nor freeing touches the GC heap.
//
// Header layout: total size (int32) at offset 0, next free buffer (uint32,
// only while free) at offset 4.

const reallocHeaderSize = 8

// Size classes: 16, 32, 64, ..., 16<<(numSizeClasses-1) (1 GiB).
// Class i holds buffers of exactly minClassSize<<i bytes.
const (
	minClassSize   = 16
	numSizeClasses = 27
	maxClassSize   = minClassSize << (numSizeClasses - 1)
)

// sizeClassOf returns the smallest size class that holds size bytes.
func sizeClassOf(size int) int {
	class := 0
	for minClassSize<<class < size {
		class++
	}
	return class
}

// freeLists holds the header address of the first free buffer in each size
// class, or 0 when the class has none. Safe without synchronization: wasm
// is single-threaded, and the host can only call cabi_realloc while Go is
// inside a host call or parked in netpoll.
//
// cabiRealloc and FreeRealloc must never call anything that can yield to
// the host or park the goroutine: no GC allocation (a GC assist can park),
// no host imports. Otherwise a cabi_realloc arriving mid-update could see
// a half-updated list and hand out a buffer twice.
var freeLists [numSizeClasses]uintptr

// persistentAlloc is provided by the runtime via //go:linkname. It returns
// zeroed, 8-byte-aligned memory outside the GC heap that is never freed,
// and works on g0 without a P.
//
//go:linkname persistentAlloc
func persistentAlloc(size uintptr) unsafe.Pointer

//go:wasmexport cabi_realloc
func cabiRealloc(oldPtr, oldSize, align, newSize int32) int32 {
	if newSize < 0 || int(newSize) > maxClassSize-reallocHeaderSize {
		panic("cabi_realloc: allocation too large")
	}
	class := sizeClassOf(reallocHeaderSize + int(newSize))
	size := minClassSize << class

	hdr := freeLists[class]
	if hdr != 0 {
		freeLists[class] = uintptr(*(*uint32)(unsafe.Pointer(hdr + 4)))
	} else {
		hdr = uintptr(persistentAlloc(uintptr(size)))
	}
	*(*int32)(unsafe.Pointer(hdr)) = int32(size)
	data := hdr + reallocHeaderSize

	if oldPtr != 0 && oldSize > 0 {
		old := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(oldPtr))), oldSize)
		copy(unsafe.Slice((*byte)(unsafe.Pointer(data)), newSize), old)
		FreeRealloc(oldPtr)
	}

	return int32(data)
}

// AllocResult allocates a result buffer from the realloc pool for use
// as a retptr in async (non-noescape) wasmimport calls. The returned
// pointer is stable (not on the goroutine stack), so the host can
// safely write to it after stack growth. Call FreeResult when done.
func AllocResult(size int32) unsafe.Pointer {
	return unsafe.Pointer(uintptr(cabiRealloc(0, 0, 8, size)))
}

// FreeResult returns a result buffer (obtained from [AllocResult])
// to the realloc pool for reuse.
func FreeResult(ptr unsafe.Pointer) {
	FreeRealloc(int32(uintptr(ptr)))
}

// FreeRealloc returns a cabi_realloc buffer to its size class's free list
// for reuse. It reads the buffer's total size from the 8-byte header that
// precedes the data pointer.
//
// Called automatically by [CopyString] and by generated list wrappers
// after data has been copied into Go-owned memory.
func FreeRealloc(ptr int32) {
	if ptr == 0 {
		return
	}
	hdr := uintptr(ptr) - reallocHeaderSize
	class := sizeClassOf(int(*(*int32)(unsafe.Pointer(hdr))))
	*(*uint32)(unsafe.Pointer(hdr + 4)) = uint32(freeLists[class])
	freeLists[class] = hdr
}

// --- Async ABI constants ---

// When a function is imported with [async-lower], it returns a packed i32:
//
//	status = (subtask_handle << HandleShift) | status_code
//
// If status_code == StatusReturn, the function completed synchronously
// and the result is already written to the retptr.
const (
	StatusMask   int32 = 0xf
	HandleShift        = 4
	StatusReturn int32 = 2
)

// Blocked is returned by stream/future read/write builtins when the
// operation cannot make progress and the caller must wait.
const Blocked int32 = -1 // 0xffffffff

// Stream/future read and write builtins return a packed i32:
//
//	result = copy_result | (progress << 4)
const (
	CopyCompleted = 0
	CopyDropped   = 1 // EOF / stream closed
	CopyCancelled = 2
)

// UnpackCopy unpacks a stream/future read/write result.
func UnpackCopy(packed int32) (copyResult int, progress int) {
	return int(packed & 0xf), int(packed >> 4)
}

// IsReturned reports whether an async-lower status indicates synchronous completion.
func IsReturned(status int32) bool {
	return status&StatusMask == StatusReturn
}

// Subtask extracts the subtask handle from an async-lower status.
func Subtask(status int32) int32 {
	return status >> HandleShift
}
