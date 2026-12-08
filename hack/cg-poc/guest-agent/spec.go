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
	"errors"

	"github.com/containerd/containerd/v2/core/containers"
	"github.com/containerd/containerd/v2/pkg/namespaces"
	"github.com/containerd/containerd/v2/pkg/oci"
	specs "github.com/opencontainers/runtime-spec/specs-go"

	"go.ate.dev/substrate/hack/cg-poc/guest-agent/agentpb"
)

// specFromAgentPB turns the worker's kata Spec back into an OCI spec, on top of
// containerd's default Linux spec. Anything the worker leaves empty (masked and
// read-only paths, default devices, the base mounts) keeps containerd's default,
// so the worker no longer has to re-create those itself.
func specFromAgentPB(in *agentpb.Spec) (*specs.Spec, error) {
	if in == nil {
		return nil, errors.New("CreateContainer has no OCI spec")
	}
	ctx := namespaces.WithNamespace(context.Background(), ctrdNS)
	s := &specs.Spec{}
	if err := oci.WithDefaultSpec()(ctx, nil, &containers.Container{}, s); err != nil {
		return nil, err
	}
	s.Version = in.GetVersion()
	s.Hostname = in.GetHostname()
	s.Annotations = in.GetAnnotations()

	if p := in.GetProcess(); p != nil {
		s.Process.Args = p.GetArgs()
		s.Process.Env = p.GetEnv()
		if p.GetCwd() != "" {
			s.Process.Cwd = p.GetCwd()
		}
		s.Process.NoNewPrivileges = p.GetNoNewPrivileges()
		if u := p.GetUser(); u != nil {
			s.Process.User = specs.User{UID: u.GetUID(), GID: u.GetGID(), AdditionalGids: u.GetAdditionalGids(), Username: u.GetUsername()}
		}
		if c := p.GetCapabilities(); c != nil {
			s.Process.Capabilities = &specs.LinuxCapabilities{
				Bounding: c.GetBounding(), Effective: c.GetEffective(), Inheritable: c.GetInheritable(),
				Permitted: c.GetPermitted(), Ambient: c.GetAmbient(),
			}
		}
		if rl := p.GetRlimits(); len(rl) > 0 {
			s.Process.Rlimits = nil
			for _, r := range rl {
				s.Process.Rlimits = append(s.Process.Rlimits, specs.POSIXRlimit{Type: r.GetType(), Hard: r.GetHard(), Soft: r.GetSoft()})
			}
		}
	}
	if r := in.GetRoot(); r != nil {
		s.Root = &specs.Root{Path: r.GetPath(), Readonly: r.GetReadonly()}
	}
	if ms := in.GetMounts(); len(ms) > 0 {
		s.Mounts = mergeMounts(s.Mounts, ms)
	}
	if l := in.GetLinux(); l != nil {
		s.Linux.CgroupsPath = l.GetCgroupsPath()
		if len(l.GetMaskedPaths()) > 0 {
			s.Linux.MaskedPaths = l.GetMaskedPaths()
		}
		if len(l.GetReadonlyPaths()) > 0 {
			s.Linux.ReadonlyPaths = l.GetReadonlyPaths()
		}
		s.Linux.Sysctl = l.GetSysctl()
		if ns := l.GetNamespaces(); len(ns) > 0 {
			s.Linux.Namespaces = nil
			for _, n := range ns {
				s.Linux.Namespaces = append(s.Linux.Namespaces, specs.LinuxNamespace{Type: specs.LinuxNamespaceType(n.GetType()), Path: n.GetPath()})
			}
		}
		// The container shares the guest's network namespace, which the worker configured.
		s.Linux.Namespaces = dropNamespace(s.Linux.Namespaces, specs.NetworkNamespace)
		if r := l.GetResources(); r != nil {
			res := s.Linux.Resources
			if res == nil {
				res = &specs.LinuxResources{}
			}
			if len(r.GetDevices()) > 0 {
				res.Devices = nil
				for _, d := range r.GetDevices() {
					dc := specs.LinuxDeviceCgroup{Allow: d.GetAllow(), Type: d.GetType(), Access: d.GetAccess()}
					// Zero means "any", as the worker's conversion sends it.
					if maj := d.GetMajor(); maj != 0 {
						dc.Major = &maj
					}
					if minr := d.GetMinor(); minr != 0 {
						dc.Minor = &minr
					}
					res.Devices = append(res.Devices, dc)
				}
			}
			if m := r.GetMemory(); m != nil && m.GetLimit() != 0 {
				limit := m.GetLimit()
				res.Memory = &specs.LinuxMemory{Limit: &limit}
			}
			if c := r.GetCPU(); c != nil {
				cpu := &specs.LinuxCPU{}
				if v := c.GetShares(); v != 0 {
					cpu.Shares = &v
				}
				if v := c.GetQuota(); v != 0 {
					cpu.Quota = &v
				}
				if v := c.GetPeriod(); v != 0 {
					cpu.Period = &v
				}
				res.CPU = cpu
			}
			s.Linux.Resources = res
		}
	}
	return s, nil
}

// mergeMounts keeps containerd's base mounts unless the worker mounts the same
// destination, then adds the worker's mounts.
func mergeMounts(base []specs.Mount, in []*agentpb.Mount) []specs.Mount {
	override := map[string]bool{}
	for _, m := range in {
		override[m.GetDestination()] = true
	}
	var out []specs.Mount
	for _, m := range base {
		if !override[m.Destination] {
			out = append(out, m)
		}
	}
	for _, m := range in {
		out = append(out, specs.Mount{Destination: m.GetDestination(), Source: m.GetSource(), Type: m.GetType(), Options: m.GetOptions()})
	}
	return out
}

func dropNamespace(ns []specs.LinuxNamespace, t specs.LinuxNamespaceType) []specs.LinuxNamespace {
	var out []specs.LinuxNamespace
	for _, n := range ns {
		if n.Type != t {
			out = append(out, n)
		}
	}
	return out
}
