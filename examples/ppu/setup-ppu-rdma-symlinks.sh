#!/bin/bash
# PPU RDMA HCA 符号链接建立脚本（自动推导版 2026-12-24）
#
# 背景：PCCL（PPU 版 NCCL）按灵骏约定 open("/dev/infiniband/<HCA 名>")
# 直接访问 RDMA 字符设备（如 /dev/infiniband/mlx5_bond_1），而标准
# MLNX_OFED 的 devtmpfs 只提供 uverbsN 命名。缺符号链接时 PCCL 打不开
# HCA，ibv_create_qp 报 "Cannot allocate memory"。
#
# 自动推导原理（无需写死映射，跨环境通用）：
#   uverbsN 与 HCA 同属一个 PCI 设备，sysfs 路径一一对应：
#     HCA:    /sys/class/infiniband/mlx5_bond_X
#             -> /sys/devices/.../<PCI>/infiniband/mlx5_bond_X
#     uverbs: /dev/infiniband/uverbsN 的 major:minor（RDMA major 231，
#             minor 动态分配，非 N）
#             -> /sys/dev/char/231:<minor>
#             -> /sys/devices/.../<PCI>/infiniband_verbs/uverbsN
#   <PCI> 相同即配对（infiniband/ 与 infiniband_verbs/ 是同一 PCI 目录
#   下的兄弟目录）。
#
# devtmpfs 重启即重建（符号链接丢失），必须配 systemd 开机自启：
#   /etc/systemd/system/ppu-rdma-symlinks.service
#     [Unit]
#     Description=PPU RDMA HCA symlinks (mlx5_bond_N -> uverbsM)
#     After=multi-user.target
#     [Service]
#     Type=oneshot
#     ExecStart=/usr/local/bin/setup-ppu-rdma-symlinks.sh
#     RemainAfterExit=yes
#     [Install]
#     WantedBy=multi-user.target
#   systemctl daemon-reload && systemctl enable --now ppu-rdma-symlinks
set -u

RDMA_MAJOR=$(awk '$2=="infiniband" {print $1}' /proc/devices 2>/dev/null)
if [ -z "$RDMA_MAJOR" ]; then
  RDMA_MAJOR=231
fi

cd /dev/infiniband || exit 1

# HCA -> PCI 前缀表（去 /infiniband/<name> 尾）
declare -A HCA_PCI
for h in /sys/class/infiniband/mlx5_bond_*; do
  name=$(basename "$h")
  full=$(readlink -f "$h")
  prefix=${full%/infiniband/*}
  HCA_PCI["$name"]="$prefix"
done

# uverbsN -> PCI 前缀，与 HCA PCI 匹配建链
count=0
for u in uverbs*; do
  case "$u" in uverbs[0-9]*) ;; *) continue ;; esac
  minor_hex=$(stat -c %T "$u" 2>/dev/null) || continue
  minor=$((16#$minor_hex))
  link=$(readlink -f "/sys/dev/char/$RDMA_MAJOR:$minor" 2>/dev/null)
  [ -z "$link" ] && continue
  prefix=${link%/infiniband_verbs/*}
  for h in "${!HCA_PCI[@]}"; do
    if [ "${HCA_PCI[$h]}" = "$prefix" ]; then
      ln -sfn "$u" "/dev/infiniband/$h"
      echo "$h -> $u (${prefix##*/})"
      count=$((count+1))
      break
    fi
  done
done

echo "done: $count symlink(s) created on $(hostname -s)"
ls -la /dev/infiniband/ | grep mlx5
