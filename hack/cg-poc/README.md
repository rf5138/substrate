# containerd guest proof of concept

Runs the micro-VM worker's containers with stock containerd and runc inside the
guest, instead of kata-agent's own container runtime. The question it answers is
what that costs in guest memory, snapshot size, and suspend and resume time.

`guest-agent/` is `ate-guest-agent`. It answers the 13 kata-agent ttrpc calls the
worker makes (sandbox and container create and start, stdin and output, signal and
wait, stats, network setup, CRNG reseed), so the worker itself is unchanged. It
boots as the guest's PID 1, mounts the base filesystems, starts containerd, and
creates each container through containerd on the rootfs the worker's storages
mount. A container spec that leaves masked paths, read-only paths, rlimits or base
mounts empty gets containerd's defaults.

`deploy-cg-worker.sh` builds the agent, puts it in place of kata-agent in the Kata
guest image together with containerd and runc, stages that image as a
`microvm-containerd` SandboxConfig, and redeploys the counter demo on it. It needs
the Firecracker worker (`hack/fc-poc/deploy-fc-worker.sh`), and that script also
switches back to the Kata guest.

Benchmark all three setups from a workstation with
`hack/fc-poc/run-bench-over-ssm.sh`.

Not done: exec, TTYs, image pulls in the guest, CSI and system-info volumes, and
the Cloud Hypervisor (virtio-fs) path.
