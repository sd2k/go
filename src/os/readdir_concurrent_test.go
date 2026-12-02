// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package os_test

import (
	"fmt"
	. "os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestReadDirConcurrent lists the same directories from many goroutines
// at once and checks every listing matches a serial one. On wasip3 the host
// lowers the entry names through cabi_realloc while the runtime may be
// parked in netpoll without a P, which used to crash the program. The
// names are long so that buffers left over from lowering the environment
// can't serve them.
//
// Each reader also grows its stack before listing while the GC runs, so
// the GC wants to shrink the stack while the read is parked. On wasip3 the
// host writes each entry into a buffer on that stack, and shrinking it
// used to lose the entries' names.
func TestReadDirConcurrent(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var dirs []string
	for d := range 4 {
		dir := filepath.Join(root, fmt.Sprint("d", d))
		if err := Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := range 60 {
			name := fmt.Sprintf("f%03d-%s", i, strings.Repeat("x", 245))
			if err := WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		dirs = append(dirs, dir)
	}

	list := func(dir string) ([]string, error) {
		es, err := ReadDir(dir)
		var names []string
		for _, e := range es {
			names = append(names, e.Name())
		}
		return names, err
	}
	want := map[string][]string{}
	for _, dir := range dirs {
		names, err := list(dir)
		if err != nil {
			t.Fatal(err)
		}
		want[dir] = names
	}

	stop := make(chan struct{})
	gcDone := make(chan struct{})
	go func() {
		defer close(gcDone)
		for {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				runtime.GC()
			}
		}
	}()
	defer func() { close(stop); <-gcDone }()

	var wg sync.WaitGroup
	for w := range 32 {
		wg.Go(func() {
			for r := range 20 {
				dir := dirs[(w+r)%len(dirs)]
				growStack(200)
				got, err := list(dir)
				if err != nil {
					t.Error(err)
					return
				}
				if !slices.Equal(got, want[dir]) {
					t.Errorf("ReadDir(%s) = %q, want %q", dir, got, want[dir])
					return
				}
			}
		})
	}
	wg.Wait()
}

// growStack uses about n*256 bytes of stack, then returns, leaving a stack
// the GC can shrink.
//
//go:noinline
func growStack(n int) byte {
	var pad [256]byte
	pad[n%len(pad)] = byte(n)
	if n == 0 {
		return pad[0]
	}
	return growStack(n-1) + pad[n%len(pad)]
}
