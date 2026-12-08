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
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	containerd "github.com/containerd/containerd/v2/client"
	"github.com/containerd/containerd/v2/pkg/cio"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/ttrpc"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"go.ate.dev/substrate/hack/cg-poc/guest-agent/agentpb"
)

const (
	serviceName = "grpc.AgentService"
	ctrdNS      = "ate"
	runtimeName = "io.containerd.runc.v2"
)

type container struct {
	task           containerd.Task
	exitC          <-chan containerd.ExitStatus
	stdout, stderr *stream
	stdinW         *io.PipeWriter
	cgroupPath     string

	exitOnce sync.Once
	exitCode int32
	exited   chan struct{}
}

type service struct {
	mu         sync.Mutex
	client     *containerd.Client
	containers map[string]*container
}

func newService() *service { return &service{containers: map[string]*container{}} }

// handler adapts a typed RPC to a ttrpc method.
func handler[Req proto.Message](newReq func() Req, fn func(context.Context, Req) (proto.Message, error)) ttrpc.Method {
	return func(ctx context.Context, unmarshal func(interface{}) error) (interface{}, error) {
		req := newReq()
		if err := unmarshal(req); err != nil {
			return nil, err
		}
		resp, err := fn(ctx, req)
		if err != nil {
			log.Printf("rpc error: %v", err)
		}
		return resp, err
	}
}

func (s *service) register(srv *ttrpc.Server) {
	srv.Register(serviceName, map[string]ttrpc.Method{
		"CreateSandbox":   handler(func() *agentpb.CreateSandboxRequest { return &agentpb.CreateSandboxRequest{} }, s.createSandbox),
		"CreateContainer": handler(func() *agentpb.CreateContainerRequest { return &agentpb.CreateContainerRequest{} }, s.createContainer),
		"StartContainer":  handler(func() *agentpb.StartContainerRequest { return &agentpb.StartContainerRequest{} }, s.startContainer),
		"CloseStdin":      handler(func() *agentpb.CloseStdinRequest { return &agentpb.CloseStdinRequest{} }, s.closeStdin),
		"ReadStdout":      handler(func() *agentpb.ReadStreamRequest { return &agentpb.ReadStreamRequest{} }, s.readStdout),
		"ReadStderr":      handler(func() *agentpb.ReadStreamRequest { return &agentpb.ReadStreamRequest{} }, s.readStderr),
		"SignalProcess":   handler(func() *agentpb.SignalProcessRequest { return &agentpb.SignalProcessRequest{} }, s.signalProcess),
		"WaitProcess":     handler(func() *agentpb.WaitProcessRequest { return &agentpb.WaitProcessRequest{} }, s.waitProcess),
		"StatsContainer":  handler(func() *agentpb.StatsContainerRequest { return &agentpb.StatsContainerRequest{} }, s.statsContainer),
		"UpdateInterface": handler(func() *agentpb.UpdateInterfaceRequest { return &agentpb.UpdateInterfaceRequest{} }, s.updateInterface),
		"UpdateRoutes":    handler(func() *agentpb.UpdateRoutesRequest { return &agentpb.UpdateRoutesRequest{} }, s.updateRoutes),
		"AddARPNeighbors": handler(func() *agentpb.AddARPNeighborsRequest { return &agentpb.AddARPNeighborsRequest{} }, s.addARPNeighbors),
		"ReseedRandomDev": handler(func() *agentpb.ReseedRandomDevRequest { return &agentpb.ReseedRandomDevRequest{} }, s.reseedRandomDev),
	})
}

// ctrd returns the containerd client, connecting on first use.
func (s *service) ctrd(ctx context.Context) (*containerd.Client, context.Context, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	nsCtx := namespaces.WithNamespace(ctx, ctrdNS)
	if s.client != nil {
		return s.client, nsCtx, nil
	}
	wctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := waitContainerd(wctx); err != nil {
		return nil, nil, err
	}
	c, err := containerd.New(containerdSocket, containerd.WithDefaultNamespace(ctrdNS))
	if err != nil {
		return nil, nil, fmt.Errorf("connecting to containerd: %w", err)
	}
	s.client = c
	return c, nsCtx, nil
}

func (s *service) get(id string) (*container, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.containers[id]
	if !ok {
		return nil, fmt.Errorf("container %q not found", id)
	}
	return c, nil
}

func (s *service) createSandbox(ctx context.Context, req *agentpb.CreateSandboxRequest) (proto.Message, error) {
	if h := req.GetHostname(); h != "" {
		if err := unix.Sethostname([]byte(h)); err != nil {
			return nil, fmt.Errorf("sethostname: %w", err)
		}
	}
	if err := mountStorages(req.GetStorages()); err != nil {
		return nil, err
	}
	// Start connecting to containerd now, so the first CreateContainer doesn't wait.
	if _, _, err := s.ctrd(ctx); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

func (s *service) createContainer(ctx context.Context, req *agentpb.CreateContainerRequest) (proto.Message, error) {
	id := req.GetContainerId()
	if err := mountStorages(req.GetStorages()); err != nil {
		return nil, err
	}
	spec, err := specFromAgentPB(req.GetOCI())
	if err != nil {
		return nil, err
	}
	client, nsCtx, err := s.ctrd(ctx)
	if err != nil {
		return nil, err
	}
	// Leftovers from a previous attempt with the same id.
	if old, err := client.LoadContainer(nsCtx, id); err == nil {
		if t, err := old.Task(nsCtx, nil); err == nil {
			_, _ = t.Delete(nsCtx, containerd.WithProcessKill)
		}
		_ = old.Delete(nsCtx)
	}
	ctr, err := client.NewContainer(nsCtx, id, containerd.WithSpec(spec), containerd.WithRuntime(runtimeName, nil))
	if err != nil {
		return nil, fmt.Errorf("containerd create container %q: %w", id, err)
	}
	c := &container{stdout: newStream(), stderr: newStream(), exited: make(chan struct{})}
	if spec.Linux != nil {
		c.cgroupPath = spec.Linux.CgroupsPath
	}
	stdinR, stdinW := io.Pipe()
	c.stdinW = stdinW
	// The task outlives this RPC, so it must not inherit the RPC's context.
	bg := namespaces.WithNamespace(context.Background(), ctrdNS)
	task, err := ctr.NewTask(bg, cio.NewCreator(cio.WithStreams(stdinR, c.stdout, c.stderr)))
	if err != nil {
		_ = ctr.Delete(bg)
		return nil, fmt.Errorf("containerd create task %q: %w", id, err)
	}
	exitC, err := task.Wait(bg)
	if err != nil {
		return nil, fmt.Errorf("containerd wait %q: %w", id, err)
	}
	c.task, c.exitC = task, exitC
	go c.waitExit()
	s.mu.Lock()
	s.containers[id] = c
	s.mu.Unlock()
	return &emptypb.Empty{}, nil
}

func (c *container) waitExit() {
	st := <-c.exitC
	c.exitOnce.Do(func() {
		c.exitCode = int32(st.ExitCode())
		close(c.exited)
	})
	c.stdout.close()
	c.stderr.close()
}

func (s *service) startContainer(ctx context.Context, req *agentpb.StartContainerRequest) (proto.Message, error) {
	c, err := s.get(req.GetContainerId())
	if err != nil {
		return nil, err
	}
	if err := c.task.Start(namespaces.WithNamespace(ctx, ctrdNS)); err != nil {
		return nil, fmt.Errorf("containerd start %q: %w", req.GetContainerId(), err)
	}
	return &emptypb.Empty{}, nil
}

func (s *service) closeStdin(ctx context.Context, req *agentpb.CloseStdinRequest) (proto.Message, error) {
	c, err := s.get(req.GetContainerId())
	if err != nil {
		return nil, err
	}
	_ = c.stdinW.Close()
	if err := c.task.CloseIO(namespaces.WithNamespace(ctx, ctrdNS), containerd.WithStdinCloser); err != nil {
		return nil, fmt.Errorf("containerd close stdin %q: %w", req.GetContainerId(), err)
	}
	return &emptypb.Empty{}, nil
}

func (s *service) readStdout(ctx context.Context, req *agentpb.ReadStreamRequest) (proto.Message, error) {
	return s.read(ctx, req, false)
}

func (s *service) readStderr(ctx context.Context, req *agentpb.ReadStreamRequest) (proto.Message, error) {
	return s.read(ctx, req, true)
}

func (s *service) read(ctx context.Context, req *agentpb.ReadStreamRequest, stderr bool) (proto.Message, error) {
	c, err := s.get(req.GetContainerId())
	if err != nil {
		return nil, err
	}
	st := c.stdout
	if stderr {
		st = c.stderr
	}
	data, err := st.read(ctx, int(req.GetLen()))
	if err != nil {
		return nil, err
	}
	return &agentpb.ReadStreamResponse{Data: data}, nil
}

func (s *service) signalProcess(ctx context.Context, req *agentpb.SignalProcessRequest) (proto.Message, error) {
	c, err := s.get(req.GetContainerId())
	if err != nil {
		return nil, err
	}
	var opts []containerd.KillOpts
	if req.GetExecId() == "" {
		opts = append(opts, containerd.WithKillAll)
	}
	err = c.task.Kill(namespaces.WithNamespace(ctx, ctrdNS), syscall.Signal(req.GetSignal()), opts...)
	if err != nil && !strings.Contains(err.Error(), "not found") && !strings.Contains(err.Error(), "already finished") {
		return nil, fmt.Errorf("containerd kill %q: %w", req.GetContainerId(), err)
	}
	return &emptypb.Empty{}, nil
}

func (s *service) waitProcess(ctx context.Context, req *agentpb.WaitProcessRequest) (proto.Message, error) {
	c, err := s.get(req.GetContainerId())
	if err != nil {
		return nil, err
	}
	select {
	case <-c.exited:
		return &agentpb.WaitProcessResponse{Status: c.exitCode}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *service) statsContainer(_ context.Context, req *agentpb.StatsContainerRequest) (proto.Message, error) {
	c, err := s.get(req.GetContainerId())
	if err != nil {
		return nil, err
	}
	return &agentpb.StatsContainerResponse{CgroupStats: cgroupStats(c.cgroupPath)}, nil
}

func (s *service) reseedRandomDev(_ context.Context, req *agentpb.ReseedRandomDevRequest) (proto.Message, error) {
	if err := reseedRandom(req.GetData()); err != nil {
		return nil, err
	}
	return &emptypb.Empty{}, nil
}

// reseedRandom credits data to the kernel entropy pool and reseeds the CRNG, as
// kata-agent does.
func reseedRandom(data []byte) error {
	f, err := os.OpenFile("/dev/random", os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	// struct rand_pool_info { int entropy_count; int buf_size; __u32 buf[]; }
	buf := make([]byte, 8+len(data))
	nativeEndian.PutUint32(buf[0:], uint32(len(data)*8))
	nativeEndian.PutUint32(buf[4:], uint32(len(data)))
	copy(buf[8:], data)
	if err := ioctlPtr(f.Fd(), unix.RNDADDENTROPY, buf); err != nil {
		return fmt.Errorf("RNDADDENTROPY: %w", err)
	}
	if err := unix.IoctlSetInt(int(f.Fd()), unix.RNDRESEEDCRNG, 0); err != nil {
		return fmt.Errorf("RNDRESEEDCRNG: %w", err)
	}
	return nil
}
