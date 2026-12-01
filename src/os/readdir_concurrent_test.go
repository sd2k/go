// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package os_test

import (
	"fmt"
	. "os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// TestReadDirConcurrent lists the same directories from many goroutines
// at once and checks every listing matches a serial one. On wasip3 the host
// lowers the entry names through cabi_realloc while the runtime may be
// parked in netpoll without a P, which used to crash the program. The
// names are long so that buffers left over from lowering the environment
// can't serve them.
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

	var wg sync.WaitGroup
	for w := range 32 {
		wg.Go(func() {
			for r := range 20 {
				dir := dirs[(w+r)%len(dirs)]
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
