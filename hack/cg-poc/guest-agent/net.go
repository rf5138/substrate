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
	"net"
	"strings"

	"github.com/vishvananda/netlink"
	"golang.org/x/sys/unix"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"go.ate.dev/substrate/hack/cg-poc/guest-agent/agentpb"
)

func setLinkUp(name string) error {
	l, err := netlink.LinkByName(name)
	if err != nil {
		return err
	}
	return netlink.LinkSetUp(l)
}

// linkByMAC finds the guest link with the given hardware address.
func linkByMAC(mac string) (netlink.Link, error) {
	links, err := netlink.LinkList()
	if err != nil {
		return nil, err
	}
	for _, l := range links {
		if strings.EqualFold(l.Attrs().HardwareAddr.String(), mac) {
			return l, nil
		}
	}
	return nil, fmt.Errorf("no guest link with MAC %s", mac)
}

func ipNet(addr, mask string) (*net.IPNet, error) {
	if !strings.Contains(addr, "/") && mask != "" {
		addr += "/" + mask
	}
	ip, n, err := net.ParseCIDR(addr)
	if err != nil {
		return nil, err
	}
	n.IP = ip
	return n, nil
}

func (s *service) updateInterface(_ context.Context, req *agentpb.UpdateInterfaceRequest) (proto.Message, error) {
	iface := req.GetInterface()
	l, err := linkByMAC(iface.GetHwAddr())
	if err != nil {
		return nil, err
	}
	if err := netlink.LinkSetDown(l); err != nil {
		return nil, err
	}
	if name := iface.GetName(); name != "" && name != l.Attrs().Name {
		if err := netlink.LinkSetName(l, name); err != nil {
			return nil, fmt.Errorf("rename link: %w", err)
		}
	}
	if mtu := int(iface.GetMtu()); mtu > 0 {
		if err := netlink.LinkSetMTU(l, mtu); err != nil {
			return nil, fmt.Errorf("set mtu: %w", err)
		}
	}
	addrs, _ := netlink.AddrList(l, netlink.FAMILY_ALL)
	for _, a := range addrs {
		_ = netlink.AddrDel(l, &a)
	}
	for _, a := range iface.GetIPAddresses() {
		n, err := ipNet(a.GetAddress(), a.GetMask())
		if err != nil {
			return nil, err
		}
		if err := netlink.AddrAdd(l, &netlink.Addr{IPNet: n}); err != nil {
			return nil, fmt.Errorf("add address %s: %w", n, err)
		}
	}
	if err := netlink.LinkSetUp(l); err != nil {
		return nil, err
	}
	return iface, nil
}

func (s *service) updateRoutes(_ context.Context, req *agentpb.UpdateRoutesRequest) (proto.Message, error) {
	routes := req.GetRoutes().GetRoutes()
	// Replace the table on every link the new routes use.
	seen := map[string]bool{}
	for _, r := range routes {
		if seen[r.GetDevice()] {
			continue
		}
		seen[r.GetDevice()] = true
		l, err := netlink.LinkByName(r.GetDevice())
		if err != nil {
			return nil, err
		}
		old, _ := netlink.RouteList(l, netlink.FAMILY_V4)
		for _, o := range old {
			_ = netlink.RouteDel(&o)
		}
	}
	// Connected routes first, so a gateway is reachable when its route is added.
	for _, pass := range []bool{true, false} {
		for _, r := range routes {
			if (r.GetGateway() == "") != pass {
				continue
			}
			l, err := netlink.LinkByName(r.GetDevice())
			if err != nil {
				return nil, err
			}
			nr := &netlink.Route{LinkIndex: l.Attrs().Index, Scope: netlink.Scope(r.GetScope())}
			if d := r.GetDest(); d != "" && d != "default" {
				_, n, err := net.ParseCIDR(d)
				if err != nil {
					return nil, fmt.Errorf("route dest %q: %w", d, err)
				}
				nr.Dst = n
			}
			if g := r.GetGateway(); g != "" {
				nr.Gw = net.ParseIP(g)
			}
			if src := r.GetSource(); src != "" {
				nr.Src = net.ParseIP(src)
			}
			if err := netlink.RouteReplace(nr); err != nil {
				return nil, fmt.Errorf("add route %+v: %w", r, err)
			}
		}
	}
	return req.GetRoutes(), nil
}

func (s *service) addARPNeighbors(_ context.Context, req *agentpb.AddARPNeighborsRequest) (proto.Message, error) {
	for _, n := range req.GetNeighbors().GetARPNeighbors() {
		l, err := netlink.LinkByName(n.GetDevice())
		if err != nil {
			return nil, err
		}
		mac, err := net.ParseMAC(n.GetLladdr())
		if err != nil {
			return nil, err
		}
		state := int(n.GetState())
		if state == 0 {
			state = unix.NUD_PERMANENT
		}
		if err := netlink.NeighSet(&netlink.Neigh{
			LinkIndex:    l.Attrs().Index,
			Family:       unix.AF_INET,
			State:        state,
			Flags:        int(n.GetFlags()),
			IP:           net.ParseIP(n.GetToIPAddress().GetAddress()),
			HardwareAddr: mac,
		}); err != nil {
			return nil, fmt.Errorf("set neighbor %s: %w", n.GetToIPAddress().GetAddress(), err)
		}
	}
	return &emptypb.Empty{}, nil
}
