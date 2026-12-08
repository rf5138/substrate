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

// ate-guest-agent is a proof-of-concept guest agent for the micro-VM worker. It
// answers the subset of the kata-agent ttrpc API that ateworker-microvm calls, so
// the worker needs no change, but runs containers with stock containerd and runc
// inside the guest instead of kata-agent's own container runtime.
//
// It boots as the guest's PID 1: it mounts the base filesystems, starts
// containerd, reaps orphans and serves ttrpc on vsock port 1024.
package main

import (
	"context"
	"fmt"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"time"

	"github.com/containerd/ttrpc"
	"github.com/mdlayher/vsock"
	"golang.org/x/sys/unix"
)

const (
	agentVsockPort   = 1024
	containerdSocket = "/run/containerd/containerd.sock"
	containerdConfig = "/etc/ate-guest/containerd.toml"
	guestPath        = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
)

func main() {
	log.SetFlags(log.Lmicroseconds)
	log.SetPrefix("ate-guest-agent: ")
	if os.Getpid() == 1 {
		if err := initGuest(); err != nil {
			log.Printf("init: %v", err)
		}
		go reap()
	}
	_ = os.Setenv("PATH", guestPath)
	if err := startContainerd(); err != nil {
		log.Printf("starting containerd: %v", err)
	}
	svc := newService()
	srv, err := ttrpc.NewServer()
	if err != nil {
		log.Fatalf("ttrpc server: %v", err)
	}
	svc.register(srv)
	l, err := listenVsock(agentVsockPort)
	if err != nil {
		log.Fatalf("vsock listen: %v", err)
	}
	log.Printf("serving on vsock port %d", agentVsockPort)
	if err := srv.Serve(context.Background(), l); err != nil {
		log.Fatalf("serve: %v", err)
	}
}

// initGuest mounts what containerd, runc and the agent need. The guest image is
// read-only, so every writable path is a tmpfs.
func initGuest() error {
	type m struct{ src, dst, fstype, data string }
	for _, x := range []m{
		{"proc", "/proc", "proc", ""},
		{"sysfs", "/sys", "sysfs", ""},
		{"devtmpfs", "/dev", "devtmpfs", ""},
		{"devpts", "/dev/pts", "devpts", "newinstance,ptmxmode=0666"},
		{"tmpfs", "/dev/shm", "tmpfs", ""},
		{"tmpfs", "/run", "tmpfs", "mode=0755"},
		{"tmpfs", "/tmp", "tmpfs", ""},
		{"tmpfs", "/var/lib/containerd", "tmpfs", "mode=0700"},
		{"cgroup2", "/sys/fs/cgroup", "cgroup2", ""},
	} {
		_ = os.MkdirAll(x.dst, 0o755)
		if err := unix.Mount(x.src, x.dst, x.fstype, 0, x.data); err != nil && err != unix.EBUSY {
			log.Printf("mount %s: %v", x.dst, err)
		}
	}
	// Let runc create child cgroups with these controllers.
	_ = os.WriteFile("/sys/fs/cgroup/cgroup.subtree_control", []byte("+cpu +memory +pids"), 0)
	return setLinkUp("lo")
}

// reap collects orphaned processes (containerd shims re-parent to PID 1).
func reap() {
	ch := make(chan os.Signal, 32)
	signal.Notify(ch, unix.SIGCHLD)
	for range ch {
		for {
			var ws unix.WaitStatus
			pid, err := unix.Wait4(-1, &ws, unix.WNOHANG, nil)
			if pid <= 0 || err != nil {
				break
			}
		}
	}
}

func startContainerd() error {
	cmd := exec.Command("containerd", "--config", containerdConfig)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.Env = append(os.Environ(), "PATH="+guestPath)
	return cmd.Start() // reaped by reap when PID 1
}

// waitContainerd waits for containerd's socket.
func waitContainerd(ctx context.Context) error {
	for {
		if c, err := net.DialTimeout("unix", containerdSocket, 200*time.Millisecond); err == nil {
			_ = c.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("containerd socket %s not ready: %w", containerdSocket, ctx.Err())
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// listenVsock listens on AF_VSOCK port, any CID.
func listenVsock(port uint32) (net.Listener, error) {
	return vsock.ListenContextID(unix.VMADDR_CID_ANY, port, nil)
}
