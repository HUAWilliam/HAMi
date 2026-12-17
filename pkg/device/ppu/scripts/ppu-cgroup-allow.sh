#!/bin/bash
# PPU 设备 cgroup 放行守护（810E 实锤问题，2026-12-16）
#
# 【定位（2026-12-17 起）】方式一（官方 ack-ppu-device-plugin）
# 节点的补充部署环节——官方插件无设备放行能力，须配本守护；
# 方式二（自研 ppu-mig-device-plugin）已内置同逻辑
# （--cgroup-allow，默认开，实测端到端验证通过），无需部署本
# 脚本；本脚本兼作自研插件的手工兜底。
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
# 实际调度隔离不受影响：设备节点仍只由 device plugin 挂载给被分配
# 的容器。cgroup 放行是卡级粗粒度（235:* 全部 PPU 设备）。
#
# 2026-12-17 实测补充：非特权 PPU Pod 在**非分配卡**上仍会产生
# 驱动级 compute context（~1MiB/卡足迹，ppu-smi Processes 可见
# 本 Pod 进程挂多卡）——全局设备（alixpu/ctl/sep）open 后驱动
# 扫描全卡所致。影响：卡级 reset/maintain 前需停全部 PPU Pod；
# 不影响调度隔离本身。厂商侧状态暴露需求见问题报告 v1.4。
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
