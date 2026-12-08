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
	"context"
	"io"
	"testing"
	"time"

	specs "github.com/opencontainers/runtime-spec/specs-go"

	"go.ate.dev/substrate/hack/cg-poc/guest-agent/agentpb"
)

func TestSpecKeepsContainerdDefaults(t *testing.T) {
	s, err := specFromAgentPB(&agentpb.Spec{
		Version: "1.2.0",
		Process: &agentpb.Process{Args: []string{"/counter"}, Cwd: "/", User: &agentpb.User{}},
		Root:    &agentpb.Root{Path: "/run/kata-containers/shared/containers/c/rootfs"},
		Mounts:  []*agentpb.Mount{{Destination: "/data", Source: "/run/x", Type: "bind", Options: []string{"rbind"}}},
		Linux: &agentpb.Linux{
			CgroupsPath: "/actor/c",
			Namespaces:  []*agentpb.LinuxNamespace{{Type: "pid"}, {Type: "mount"}, {Type: "network"}},
			Resources:   &agentpb.LinuxResources{Memory: &agentpb.LinuxMemory{Limit: 512 << 20}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Linux.MaskedPaths) == 0 || len(s.Linux.ReadonlyPaths) == 0 {
		t.Errorf("empty masked/read-only paths should keep containerd's defaults, got %v / %v", s.Linux.MaskedPaths, s.Linux.ReadonlyPaths)
	}
	for _, n := range s.Linux.Namespaces {
		if n.Type == specs.NetworkNamespace {
			t.Errorf("network namespace should be dropped")
		}
	}
	var proc, data bool
	for _, m := range s.Mounts {
		proc = proc || m.Destination == "/proc"
		data = data || m.Destination == "/data"
	}
	if !proc || !data {
		t.Errorf("want containerd's /proc plus the worker's /data, got %+v", s.Mounts)
	}
	if s.Linux.Resources.Memory == nil || *s.Linux.Resources.Memory.Limit != 512<<20 {
		t.Errorf("memory limit not carried: %+v", s.Linux.Resources.Memory)
	}
	if s.Process.Rlimits == nil {
		t.Errorf("containerd's default rlimits should be kept")
	}
}

func TestStreamBlocksThenEOF(t *testing.T) {
	st := newStream()
	go func() {
		time.Sleep(10 * time.Millisecond)
		_, _ = st.Write([]byte("hello"))
		st.close()
	}()
	b, err := st.read(context.Background(), 3)
	if err != nil || string(b) != "hel" {
		t.Fatalf("got %q, %v", b, err)
	}
	b, err = st.read(context.Background(), 10)
	if err != nil || string(b) != "lo" {
		t.Fatalf("got %q, %v", b, err)
	}
	if _, err := st.read(context.Background(), 10); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestStreamReadHonorsContext(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := newStream().read(ctx, 10); err == nil {
		t.Fatal("want a context error")
	}
}
