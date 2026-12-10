# PPU（阿里灵骏真武）HAMi 部署指南

本文面向运维人员，覆盖 **HAMi PPU 后端 + 设备上报插件** 在灵骏 PPU 节点上的
完整部署、验证与日常运维流程。设计与验收细节见同目录 [DESIGN.md](DESIGN.md)。

已实测机型：**PPU-ZW810E**（16 卡 × 98304MiB，Alibaba Cloud Linux 3，
K8s v1.28.15，containerd 1.6.32，驱动 2.1.1-rbd225061717，ppu-smi v1.22）。
M890P 走官方插件路径（§3.2），其余流程相同。

---

## 1. 架构与组件分工

```
┌─────────────────────────────────────────────────────────────┐
│ 业务 Pod（请求 alibabacloud.com/ppu 或 ppu-<mig-spec>）      │
├─────────────────────────────────────────────────────────────┤
│ HAMi（helm chart）                                           │
│   hami-scheduler（extender：调度决策/锁/记账/quota）         │
│   hami-webhook（pod 校验与改写）                             │
├─────────────────────────────────────────────────────────────┤
│ 设备上报层（二选一，见 §3）                                   │
│   810E：自研 ppu-mig-device-plugin（接管模式，推荐）          │
│   M890P：官方 ack-ppu-device-plugin（DS 部署）                │
├─────────────────────────────────────────────────────────────┤
│ 驱动层（机器自带，勿动）：ppu-smi + HGML + /dev/alixpu*      │
└─────────────────────────────────────────────────────────────┘
```

**职责边界**：驱动负责设备与 MIG 切分；上报插件负责把设备变成 K8s Extended
Resource 并在 Allocate 时挂载设备节点；HAMi 负责调度决策。三层缺一不可，
但 HAMi 与官方/自研插件无部署顺序依赖。

**无需安装**的组件（与调度无关）：ack-ppu-exporter（监控，建议装）、
lingjun-cni（RDMA 机尾网络，多机训练才需要）、Netpila（灵骏托管版 ACK
默认已有）、ack-lingjun-aiast（PAI 故障自愈，运维增强）。

---

## 2. 前置条件检查

在**每个 PPU 节点**上执行：

```bash
# ① 驱动与 ppu-smi 正常（应列出全部 PPU 卡）
ppu-smi -L
# 预期：
# PPU 0: PPU-ZW810E (UUID: GPU-...)
# ...共 N 卡；MIG 已切的卡会带缩进的 MIG 行

# ② 设备节点存在
ls /dev/alixpu_ppu0 /dev/alixpu /dev/alixpu_ctl

# ③ K8s 节点 Ready
kubectl get nodes

# ④ kubelet device-plugin 目录存在（插件注册用）
ls -ld /var/lib/kubelet/device-plugins/
```

任一不满足先修机器；MIG 相关运维操作见 §5。

---

## 3. 部署设备上报层（先于或后于 HAMi 均可）

### 3.1 路径 A：810E —— 自研插件接管模式（推荐）

> 官方 `ack-ppu-device-plugin` v1.4.0 为 M890P 发布，在 810E 上 MIG
> 枚举失败（`error getting mig device name handle: Not Found`，HGML
> MIG device 层 API 810E 缺失）。自研插件绕过该层，直接解析
> `ppu-smi`（GI/CI 层 API 在 810E 完整可用），并同时接管整卡上报，
> 消除整卡/MIG 混布冲突。

**① 编译**（任一 Go ≥1.27 环境；国内需 GOPROXY）：

```bash
cd /path/to/hami
export GOPROXY=https://goproxy.cn,direct
go build -o /usr/local/bin/ppu-mig-device-plugin ./cmd/ppu-mig-device-plugin
go test ./cmd/ppu-mig-device-plugin/   # 9 项单测应全过
```

**② systemd 守护**（`/etc/systemd/system/ppu-mig-device-plugin.service`）：

```ini
[Unit]
Description=Alibaba PPU (ZW810E) MIG Device Plugin
After=network.target kubelet.service

[Service]
ExecStart=/usr/local/bin/ppu-mig-device-plugin --enumerate-interval=10s --report-whole-cards
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
systemctl daemon-reload
systemctl enable --now ppu-mig-device-plugin
```

**关键参数**：

| 参数 | 默认 | 说明 |
|---|---|---|
| `--report-whole-cards` | off | **接管模式**：整卡 + MIG 全量上报，MIG 已切卡自动从整卡清单剔除。810E 必开（替代官方插件） |
| `--enumerate-interval` | 30s | 枚举周期。实机 10s（MIG 变更更快反映到节点资源） |
| `--ppu-smi` | /usr/bin/ppu-smi | ppu-smi 路径 |
| `--resource-prefix` | alibabacloud.com/ | 资源名前缀，须与 HAMi values 一致 |
| `--device-plugin-dir` | /var/lib/kubelet/device-plugins | kubelet 插件注册目录 |

**③ 确认官方插件已停用**（接管模式不与之并存）：

```bash
kubectl -n kube-system delete ds ack-ppu-device-plugin   # 若在
```

**④ 验证上报**（≤30s 内生效）：

```bash
systemctl status ppu-mig-device-plugin     # active (running)
journalctl -u ppu-mig-device-plugin -f     # 应看到：
# serving alibabacloud.com/ppu on .../alibabacloud.com-ppu.sock (15 devices)
# serving alibabacloud.com/ppu-28u.4g48gb on ... (2 devices)

kubectl get node -o jsonpath='{.items[0].status.allocatable}'
# 预期含 "alibabacloud.com/ppu":"15" 与 "alibabacloud.com/ppu-28u.4g48gb":"2"
# （数字随 MIG 切分状态变化，MIG 已切卡数 = 整卡数被剔除数）
```

### 3.2 路径 B：M890P —— 官方插件

```bash
kubectl -n kube-system apply -f ack-ppu-device-plugin.yaml   # 官方 DS，镜像随 ACK 提供
kubectl -n kube-system get ds ack-ppu-device-plugin
```

官方插件同时上报整卡（`alibabacloud.com/ppu`）与 MIG 规格资源，
本模式下**不要**部署自研插件。

---

## 4. 部署 HAMi（helm）

**① 安装 chart**（在能访问集群的运维机）：

```bash
helm repo add hami https://project-hami.github.io/HAMi   # 或使用本地 chart 目录
helm upgrade --install hami hami/hami -n kube-system --create-namespace \
  -f ppu-values.yaml
```

**② 最小 values**（`ppu-values.yaml`；完整字段见
`charts/hami/values.yaml` 与 README）：

```yaml
devicePlugin:
  enabled: false        # PPU 场景不用 HAMi 内置 device plugin

scheduler:
  nodeLockExpire: 30s   # 节点锁过期。默认 5m 意味着同节点串行调
                        # 度间隔 5min，生产按吞吐显式调小（实测 30s
                        # 下背靠背调度间隔 33s，见 DESIGN.md §7.4）
  # 以下镜像按环境调整（离线环境预先推送仓库）
  kubeScheduler:
    image:
      registry: registry.aliyuncs.com
      repository: google_containers/kube-scheduler
      tag: v1.28.15     # 须与集群 kube-apiserver 次版本一致
```

PPU 设备注册项 `devices.ppu`（chart 默认已启用）：

| 字段 | 默认值 | 说明 |
|---|---|---|
| `enabled` | true | 把 PPU 资源加入 kube-scheduler extender 的 managedResources |
| `resourceCountName` | alibabacloud.com/ppu | 整卡资源名 |
| `customresources` | 预置清单 | MIG 规格清单，**已含 810E 实测规格** `ppu-28u.4g48gb`、`ppu-64u.8g96gb`（4g48gb/8g96gb GPU instance 的默认 compute instance 切分） |

> **规格不在清单 = 不受 HAMi 管理**（Pod 直接 Pending，原因码
> `insufficient alibabacloud.com/ppu-<spec>`）。若驱动层做了非默认切分，
> 把新规格资源名追加进 `customresources` 后 `helm upgrade`。
> 注意：kube-scheduler extender 的 managedResources 只在**scheduler
> 重启**时读取，upgrade 后确认 hami-scheduler 与 kube-scheduler Pod
> 已重建。

**③ 确认部署**：

```bash
helm -n kube-system list                        # deployed
kubectl -n kube-system get pods | grep hami     # scheduler/webhook Running
# extender 管理的资源已注册（ignoredByScheduler: false）
kubectl -n kube-system get cm hami-scheduler-configmap -o yaml | grep -A2 ppu
```

---

## 5. MIG 切分运维操作（810E）

**切分/取消切分前必须释放设备占用**（驱动要求独占），标准流程：

```bash
# ① 停监控 exporter（其持有 /dev/alixpu_ppu* 的 fd）
systemctl stop gpu_exporter

# ② 停官方设备插件（若走路径 B）——它会持有设备 fd
kubectl -n kube-system delete ds ack-ppu-device-plugin
# 路径 A 的自研插件只调用 ppu-smi 子进程，不持有设备 fd，可不停；
# 但 MIG 结构变化期间建议重启以立即刷新资源：
# systemctl restart ppu-mig-device-plugin

# ③ 轮询等待设备 fd 释放（实测约 35s）
while fuser /dev/alixpu_ppu0 2>/dev/null; do sleep 5; done

# ④ MIG 操作（示例：把卡 0 切成 2 个 4g48gb GPU instance + 各 1 个 CI）
ppu-smi -mig 1 -i 0                    # enable MIG
ppu-smi mig -cgi 4g48gb,4g48gb -C      # 创建 2×GI（默认各带 1×28u.4g48gb CI）

# 常用查询
ppu-smi -L                             # 卡清单 + MIG 实例（含 MIG-uuid）
ppu-smi mig -lgi                       # GPU instances
ppu-smi mig -lci                       # compute instances（GI/CI 编号）

# ⑤ 恢复监控与插件
systemctl start gpu_exporter
# （路径 A 插件每 10s 自动重枚举，无需干预；确认见下）

# ⑥ 确认资源变化已上报（≤1 枚举周期 + 30s kubelet 同步）
kubectl get node -o jsonpath='{.items[0].status.allocatable}'
```

**810E 实测 MIG 档位**（`ppu-smi mig -cgi <spec> -C`）：

| GPU instance（GI） | 每卡上限 | 默认 compute instance（CI） |
|---|---|---|
| `4g48gb` | 2 | `28u.4g48gb`（×1，可细分） |
| `8g96gb` | 1 | `64u.8g96gb`（×1，可细分） |

CI 细分档：4g48gb GI 下可切 `28u.4g48gb`；8g96gb GI 下可切
`64u.8g96gb`。资源名规则：`alibabacloud.com/ppu-<ci-spec>`。

---

## 6. 业务验证

**整卡 Pod**：

```yaml
apiVersion: v1
kind: Pod
metadata:
  name: ppu-whole-test
spec:
  restartPolicy: Never
  containers:
  - name: main
    image: <任意可用镜像>
    command: ["sleep", "600"]
    resources:
      limits:
        alibabacloud.com/ppu: 1     # 整卡；2 = 独占两卡
```

**MIG Pod**（单容器单规格，容器内所有请求须同规格）：

```yaml
    resources:
      limits:
        alibabacloud.com/ppu-28u.4g48gb: 1
```

**验证要点**：

```bash
kubectl get pod ppu-whole-test -w          # 约 10~35s Running
kubectl describe node <node> | grep -A5 Allocated
# HAMi 记账：Allocated resources 应含 ppu

# 整卡：HAMi 注解记录节点+数量
kubectl get pod ppu-whole-test -o jsonpath='{.metadata.annotations}' | grep hami
# hami.io/bind-time / vgpu-node 等注解存在

# MIG：绑定注解格式
# "hami.io/ppu-devices-allocated": "<node>-ppu-28u.4g48gb-1,ppu-28u.4g48gb,0,0"
# hami-scheduler 日志出现 "Successfully bound"

# 容器内设备注入（MIG Pod）：
#   env: CUDA_VISIBLE_DEVICES=MIG-<uuid>（NVIDIA MIG 惯例）
#        PPU_MIG_VISIBLE_DEVICES=<ppu>:<gi>:<ci>（自研约定）
#   挂载: /dev/alixpu_ppu<N> + /dev/alixpu + /dev/alixpu_ctl
```

**调度行为速查**（实测，DESIGN.md §7.4）：

| 请求 | 行为 |
|---|---|
| `ppu: 1` 与 `ppu: 2` | 计数请求，`ppu: 2` 独占 2 卡 |
| `ppu: 16`（超节点容量） | Pending，正常 |
| MIG Pod 遇规格不存在 | Pending，HAMi 优雅降级 |
| 同节点背靠背调度 | 串行，间隔 ≈ `nodeLockExpire`（30s 配置实测 33s） |
| 节点摘除后恢复 | 插件 15s 内重新注册，资源恢复 |
| Pod 被 aiast 驱逐/强删 | 锁与记账即时清理，后继 Pod 约 5s 调度（无死锁） |

---

## 7. 常见问题

### 7.1 节点 PPU 资源归零 / `Insufficient ppu`

```bash
journalctl -u ppu-mig-device-plugin --since -10m | grep -E "re-regist|exited|channel full"
```

- **历史缺陷**（v2.0，已修复）：kubelet 偶发断开 ListAndWatch 流，
  旧版无自愈导致资源僵尸归零。**v2.1 起 watchdog 自动 re-register
  自愈**，日志出现 `ListAndWatch ... exited; re-registering` 后数秒
  资源即恢复，属正常自愈过程。
- 若持续归零：确认 `systemctl status ppu-mig-device-plugin` active、
  `ppu-smi -L` 正常、kubelet 正常；重启插件
  （`systemctl restart ppu-mig-device-plugin`）强制刷新。

### 7.2 MIG Pod Pending

```bash
kubectl describe pod <pod> | tail -5
```

- `insufficient alibabacloud.com/ppu-<spec>`：规格未切或规格不在
  HAMi `customresources`。前者执行 §5 切分；后者改 values 后
  `helm upgrade` 并确认 scheduler 重建。
- `resource alibabacloud.com/ppu-<spec> not found`：上报插件未运行
  或该规格无实例（`kubectl get node -o jsonpath='{.items[0].status.allocatable}'`）。

### 7.3 Pod 卡 Pending 数十秒

大概率在等**节点锁**（同节点上一个 bind 刚发生）。锁过期时间 =
`scheduler.nodeLockExpire`。吞吐敏感时调小；无需操作会自动获得锁。

### 7.4 整卡 Pod 分到了 MIG 卡 / 混布异常

确认插件以**接管模式**运行（`--report-whole-cards`）且官方
`ack-ppu-device-plugin` DS 已删除。补位模式（无该参数）只报 MIG，
整卡由官方插件报，810E 上官方插件的整卡清单**不剔除 MIG 卡**，
存在混布冲突——810E 不要用补位模式。

### 7.5 MIG 操作报设备占用

`fuser /dev/alixpu_ppu<N>` 查持有者；依次停 `gpu_exporter`、
官方插件 DS（§5 步骤①②），等待 fd 释放后重试。

---

## 8. 升级与卸载

**升级 HAMi**：

```bash
helm -n kube-system upgrade hami hami/hami -f ppu-values.yaml
# extender managedResources 变更需 scheduler 重建（自动滚动）
```

**升级自研插件**：

```bash
go build -o /usr/local/bin/ppu-mig-device-plugin.new ./cmd/ppu-mig-device-plugin && \
go test ./cmd/ppu-mig-device-plugin/ && \
mv /usr/local/bin/ppu-mig-device-plugin.new /usr/local/bin/ppu-mig-device-plugin && \
systemctl restart ppu-mig-device-plugin
# 预期资源短暂波动后恢复（插件重启 15s 内重新注册）
```

**卸载**：

```bash
helm -n kube-system uninstall hami
systemctl disable --now ppu-mig-device-plugin   # 路径 A
# kubectl -n kube-system delete ds ack-ppu-device-plugin   # 路径 B
```
