//go:build linux

// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/unix"

	"go.ate.dev/substrate/hack/cg-poc/guest-agent/agentpb"
)

var nativeEndian = binary.NativeEndian

func ioctlPtr(fd uintptr, req uint, buf []byte) error {
	if _, _, e := unix.Syscall(unix.SYS_IOCTL, fd, uintptr(req), uintptr(unsafe.Pointer(&buf[0]))); e != 0 {
		return e
	}
	return nil
}

// stream buffers a container's output for kata's unary ReadStdout/ReadStderr:
// a read blocks until data is buffered and returns io.EOF once the writer closed
// and the buffer drained.
type stream struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    []byte
	closed bool
}

const maxStreamBuffer = 4 << 20

func newStream() *stream {
	s := &stream{}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *stream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf = append(s.buf, p...)
	if over := len(s.buf) - maxStreamBuffer; over > 0 {
		s.buf = s.buf[over:] // nobody is reading; keep the newest output
	}
	s.cond.Broadcast()
	return len(p), nil
}

func (s *stream) close() {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
}

func (s *stream) read(ctx context.Context, max int) ([]byte, error) {
	if max <= 0 {
		max = 32 << 10
	}
	stop := context.AfterFunc(ctx, func() {
		s.mu.Lock()
		s.cond.Broadcast()
		s.mu.Unlock()
	})
	defer stop()
	s.mu.Lock()
	defer s.mu.Unlock()
	for len(s.buf) == 0 && !s.closed && ctx.Err() == nil {
		s.cond.Wait()
	}
	if len(s.buf) == 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, io.EOF
	}
	n := min(max, len(s.buf))
	out := append([]byte(nil), s.buf[:n]...)
	s.buf = s.buf[n:]
	return out, nil
}

// mountStorages mounts kata storages in order. Only the drivers the Firecracker
// worker sends are handled: block devices and overlays.
func mountStorages(storages []*agentpb.Storage) error {
	const createDir = "io.katacontainers.volume.overlayfs.create_directory="
	for _, st := range storages {
		for _, o := range st.GetDriverOptions() {
			if d, ok := strings.CutPrefix(o, createDir); ok {
				if err := os.MkdirAll(d, 0o755); err != nil {
					return err
				}
			}
		}
		switch st.GetDriver() {
		case "mmioblk", "blk", "virtio-blk", "overlayfs", "local", "":
		default:
			return fmt.Errorf("storage driver %q is not supported", st.GetDriver())
		}
		if err := os.MkdirAll(st.GetMountPoint(), 0o755); err != nil {
			return err
		}
		flags, data := mountOptions(st.GetOptions())
		if err := unix.Mount(st.GetSource(), st.GetMountPoint(), st.GetFstype(), flags, data); err != nil {
			if errors.Is(err, unix.EBUSY) {
				continue // already mounted, e.g. a retried CreateSandbox
			}
			return fmt.Errorf("mount %s on %s (%s): %w", st.GetSource(), st.GetMountPoint(), st.GetFstype(), err)
		}
	}
	return nil
}

func mountOptions(opts []string) (uintptr, string) {
	var flags uintptr
	var data []string
	for _, o := range opts {
		switch o {
		case "ro":
			flags |= unix.MS_RDONLY
		case "rw", "defaults":
		case "nosuid":
			flags |= unix.MS_NOSUID
		case "nodev":
			flags |= unix.MS_NODEV
		case "noexec":
			flags |= unix.MS_NOEXEC
		default:
			data = append(data, o)
		}
	}
	return flags, strings.Join(data, ",")
}

// cgroupStats reads a container's cgroup v2 accounting.
func cgroupStats(cgroupPath string) *agentpb.CgroupStats {
	if cgroupPath == "" {
		return nil
	}
	dir := filepath.Join("/sys/fs/cgroup", cgroupPath)
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	mem := &agentpb.MemoryData{Usage: readUint(dir, "memory.current"), MaxUsage: readUint(dir, "memory.peak"), Limit: readUint(dir, "memory.max")}
	cpu := keyed(dir, "cpu.stat")
	return &agentpb.CgroupStats{
		CpuStats: &agentpb.CpuStats{CpuUsage: &agentpb.CpuUsage{
			TotalUsage:        cpu["usage_usec"] * 1000,
			UsageInUsermode:   cpu["user_usec"] * 1000,
			UsageInKernelmode: cpu["system_usec"] * 1000,
		}},
		MemoryStats: &agentpb.MemoryStats{Usage: mem, Stats: keyed(dir, "memory.stat")},
		PidsStats:   &agentpb.PidsStats{Current: readUint(dir, "pids.current")},
	}
}

func readUint(dir, file string) uint64 {
	b, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	return v
}

func keyed(dir, file string) map[string]uint64 {
	out := map[string]uint64{}
	f, err := os.Open(filepath.Join(dir, file))
	if err != nil {
		return out
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		k, v, ok := strings.Cut(sc.Text(), " ")
		if !ok {
			continue
		}
		if n, err := strconv.ParseUint(v, 10, 64); err == nil {
			out[k] = n
		}
	}
	return out
}
