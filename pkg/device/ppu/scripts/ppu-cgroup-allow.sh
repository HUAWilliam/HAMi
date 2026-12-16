#!/bin/bash
# PPU 设备 cgroup 放行守护（810E 实锤问题，2026-12-16）
#
# 背景：containerd CRI 默认设备白名单不含 PPU 字符设备（alixpu major 235
# 等）；k8s device plugin 的 DeviceMounts 只做 bind mount、不产生
# devices.allow（containerd 1.6.32 无 CDI/全局 devices 配置）→ PPU Pod
# 容器内 open /dev/alixpu 恒 EPERM，ppu-smi/torch 报 "driver is not
# loaded"。cgroup v1 hybrid 环境。
#
# 本守护轮询 kubepods 容器 scope，对新 scope 放行 PPU majors：
#   235 = /dev/alixpu*（主设备 + ppuN 各卡 + caps 内 capN）
#   511 = /dev/alixpu_ctl   510 = /dev/alixpu_sep
#   507 = /dev/alixpu-caps-imex-channels/channel0
# 实际隔离不受影响：设备节点仍只由 device plugin 挂载给被分配的容器。
CGROOT=/sys/fs/cgroup/devices/kubepods.slice
SEEN=/run/ppu-cgroup-allow.seen
touch "$SEEN"
while true; do
  find "$CGROOT" -name 'cri-containerd-*.scope' -type d 2>/dev/null | while read -r scope; do
    grep -qxF "$scope" "$SEEN" && continue
    if ! grep -q '^c 235:' "$scope/devices.list" 2>/dev/null; then
      for m in 235 507 510 511; do
        echo "c ${m}:* rwm" > "$scope/devices.allow" 2>/dev/null
      done
      logger -t ppu-cgroup-allow "allowed ppu majors for $(basename "$scope")"
    fi
    echo "$scope" >> "$SEEN"
  done
  sleep 2
done
