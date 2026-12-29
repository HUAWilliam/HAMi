# HAMi 离线安装包（v2.11.0-ppu.3）

> 交付物：合并上游 `Project-HAMi:master` + PPU 后端改进（官方指标族
> 份额记账、exporter v2、节点三件套容器化 DS 化）的全量制品。含 PPU
> （阿里灵骏真武）后端，开箱支持 13+1 种异构硬件调度。

## 包内容

| 文件 | 说明 |
|---|---|
| `hami_v2.11.0-ppu.3.image.tgz` | HAMi 主镜像 `docker.io/projecthami/hami:v2.11.0-ppu.3` 与 `registry.pubdev.cloud/ai-platform/hami-ppu:v2.11.0-ppu.3`（scheduler extender / admission webhook / 各硬件 device plugin / monitor），amd64；干净 Ubuntu 24.04 基础层，不继承旧镜像层 |
| `hami-ppu-2.11.0-ppu.3.tgz` | HAMi PPU chart（`name: hami-ppu`、`appVersion: 2.11.0-ppu.3`，默认镜像指向内网仓库，支持 `-f values-ppu.yaml` 离线覆盖） |
| `values-ppu.yaml` | PPU 集群推荐值（imageTag 指离线镜像、关 nvidia DS） |
| `ppu-node-components-v2.11.0-ppu.3.tgz` | PPU 节点级组件（Pod 形态）：干净的 plugin 镜像与 manager 运行时镜像 tar + DS manifests + 宿主侧脚本 + 一键 `install.sh`；plugin/exporter/manager 全部以 DS Pod 运行 |
| `SHA256SUMS` | 制品完整性校验清单 |
| `OFFLINE-INSTALL.md` | 本文件 |

**与官方镜像的差异**：不含 `libvgpu.so`（nvidia HAMi-Core，上限流/
显存限制功能），因构建环境离线无法编译 cuda 组件。scheduler / webhook /
monitor / 全部非 nvidia 硬件插件（含 PPU）不受影响；nvidia 卡场景
请用官方镜像。

## 制品摘要（v2.11.0-ppu.3）

镜像均为干净 Ubuntu 24.04 基础层 + 最新源码编译二进制；离线部署前可用
`sha256sum -c SHA256SUMS` 校验收到的产品包。

| 制品 | tag / 文件 | digest / sha256 |
|---|---|---|
| HAMi 主镜像 | `registry.pubdev.cloud/ai-platform/hami-ppu:v2.11.0-ppu.3` | `sha256:10ce56d13238db5b5073c0b4e8f1aaebd25be33fe4dc2376e26a83ce7a5b41c6` |
| PPU plugin / exporter | `registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3` | `sha256:09bb1a0c805bb5a8332ea1e4c7728c1bb301912394b2d22fa6015982316d268f` |
| MIG manager 运行时 | `registry.pubdev.cloud/ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3` | `sha256:9aabd5624bc50b92fa11daa40b7da5caac57e9d85f280d2e87913e93a8e552c4` |
| HAMi PPU chart | `oci://registry.pubdev.cloud/ai-platform/hami-ppu:2.11.0-ppu.3` / `hami-ppu-2.11.0-ppu.3.tgz` | `sha256:c815b4673322484f5e1def1607f7ba754522f8876412a9a1f838a3db1e7974ab` |
| 离线包主镜像 tar | `hami_v2.11.0-ppu.3.image.tgz` | sha256 `431347553a7aa924fb90f1f19c6303e91d5f1e295cb6cc332489cb209af933c2` |
| 节点组件包 | `ppu-node-components-v2.11.0-ppu.3.tgz` | sha256 `e24844b3f38f470d5f578a9bc25e706347e7bcd35c65d9fff7f4fd2fbf4b8e74` |

本地兼容镜像名（离线包导入后直接使用）：
`docker.io/projecthami/hami:v2.11.0-ppu.3`、
`docker.io/library/hami-ppu-device-plugin:v2.11.0-ppu.3`、
`docker.io/library/hami-ppu-manager-runtime:v2.11.0-ppu.3`。

## 内网镜像仓库交付（registry.pubdev.cloud）

v2.11.0-ppu.3 内网仓库交付目标为 `registry.pubdev.cloud/ai-platform`
（Harbor 私有，拉取需凭证）；有 registry 的环境推荐直接按仓库拉取/部署
（与离线包二选一，勿混用版本）：

| 组件 | 仓库 tag | 部署方式 |
|---|---|---|
| HAMi 控制面 | `hami-ppu:v2.11.0-ppu.3` | Helm OCI：`oci://registry.pubdev.cloud/ai-platform/hami-ppu --version 2.11.0-ppu.3`（release `hami`，`kube-system`） |
| PPU plugin / exporter | `hami-ppu-device-plugin:v2.11.0-ppu.3` | DS `ppu-mig-device-plugin-ds` + `ppu-smi-exporter-ds`（复用同镜像） |
| MIG manager 运行时 | `hami-ppu-manager-runtime:v2.11.0-ppu.3` | DS `ppu-mig-manager`（`ppu-mig-ds-deploy.sh`） |
| Qwen4 推理镜像 | `asllm-ppu:2.2.1-post.qwen4.devel-pytorch2.13.0-ubuntu24.04-sail2.2.0-cuda13.0-sglang0.5.22-vllm0.27.0-py312` | `examples/ppu/qwen4-*.yaml` 业务 Pod |

> Harbor 为私有仓库，拉取需凭证；完整 tag、digest、Helm OCI 安装命令、
> 节点镜像映射与 DS 部署/验收步骤见
> [pkg/device/ppu/REGISTRY.md](../../pkg/device/ppu/REGISTRY.md)。
> 本离线包章节继续适用于无 registry 环境。

## 前置条件

1. Kubernetes ≥ 1.23，containerd 运行时；
2. 离线环境预存镜像（拉取策略 IfNotPresent，本地命中不访问网络）：
   - `registry.aliyuncs.com/google_containers/kube-scheduler:<集群版本>`
   - `registry.aliyuncs.com/google_containers/kube-webhook-certgen:v1.6.9`
   - 至少在所有可能运行 `hami-scheduler` 的节点导入 `hami_v2.11.0-ppu.3.image.tgz`
3. PPU 节点驱动正常（`ppu-smi -L` 可列出全部卡）；需用 MIG 时
   宿主需存在驱动标准 SDK lib 目录 `/opt/pg1/targets/x86_64-linux/lib`
   （DS 挂入容器 `/opt/ppu-sdk/lib`，否则 MIG profile 输出 `Not Found`）；
4. 节点侧需存在受限 kubeconfig `/etc/kubernetes/ppu-node.conf`
   （组装方法见 `pkg/device/ppu/NODE-ADD.md §C.0`）。

## 集群侧安装（控制平面一次）

```bash
# 0) 校验离线包完整性
sha256sum -c SHA256SUMS

# 1) 导入主镜像（k8s.io namespace，kubelet 与 helm 均使用该存储）
ctr -n k8s.io images import hami_v2.11.0-ppu.3.image.tgz
ctr -n k8s.io images ls | grep -E 'projecthami/hami|ai-platform/hami-ppu'
#   期望：docker.io/projecthami/hami  v2.11.0-ppu.3
#         registry.pubdev.cloud/ai-platform/hami-ppu  v2.11.0-ppu.3

# 2) 安装 / 升级（新装与升级同一命令；PPU 建议 30s 节点锁）
helm upgrade --install hami hami-ppu-2.11.0-ppu.3.tgz -n kube-system \
  -f values-ppu.yaml \
  --set scheduler.nodeLockExpire=30s \
  --wait --timeout 10m
# 或不用 values 文件：
# helm upgrade --install hami hami-ppu-2.11.0-ppu.3.tgz -n kube-system \
#   --set global.imageTag=v2.11.0-ppu.3 --set devicePlugin.enabled=false --wait

# 3) 验收
helm status hami -n kube-system | head -20
kubectl get pods -n kube-system | grep hami
#   期望：hami-scheduler-<pod> 2/2 Running（kube-scheduler + vgpu-scheduler-extender；
#         admission webhook 由同一 scheduler 服务提供，不单独部署 Pod）
kubectl get mutatingwebhookconfiguration | grep -i hami
kubectl get validatingadmissionpolicy hami-webhook 2>/dev/null || true
```

## 节点级组件安装（PPU 节点，Pod 形态）

> 三件套全部 DS 化：plugin（镜像内二进制）、exporter（nsenter 宿主
> python）、manager（nsenter 宿主 python）。宿主侧只放脚本，不装二进制、
> 不注册 systemd。升级 = 准备新镜像 + 更新 DS 镜像/清单 + `rollout restart`；
> 已跑 Pod 无损（kubelet checkpoint 保留设备注入）。

```bash
# 0) 解包（每台 PPU 节点）
mkdir -p /root/ppu-node && tar xzf ppu-node-components-v2.11.0-ppu.3.tgz -C /root/ppu-node
cd /root/ppu-node/node

# 1) 一键安装 plugin + exporter 与宿主脚本（推荐；会检查 ppu-node.conf）
bash install.sh

# ---- 分步展开（等价于 install.sh）----

# 1a) 导入 plugin / manager 运行时镜像
ctr -n k8s.io images import images/hami-ppu-device-plugin-v2.11.0-ppu.3.tar
ctr -n k8s.io images import images/hami-ppu-manager-runtime-v2.11.0-ppu.3.tar

# 1b) 宿主侧脚本（DS nsenter 跑这些路径，勿改）
install -d /root/ppu-test
install -m 755 scripts/ppu-smi-exporter.py /root/ppu-test/
install -m 755 scripts/ppu-mig-manager.py    /root/ppu-test/
install -m 755 scripts/ppu-mig-planner.py    /root/ppu-test/
install -m 755 scripts/ppu-mig-ctl.sh        /root/ppu-test/
ln -sf /root/ppu-test/ppu-mig-ctl.sh /usr/local/bin/ppu-mig-ctl.sh

# 1c) 受限 kubeconfig（worker 节点必做；逐步说明见 pkg/device/ppu/NODE-ADD.md §C.0）
#     最终节点须有 /etc/kubernetes/ppu-node.conf，权限 600

# 1d) 部署 plugin / exporter DS（集群级，一次 apply 覆盖全节点）
kubectl apply -f manifests/ppu-device-plugin-ds.yaml
kubectl apply -f manifests/ppu-smi-exporter-ds.yaml

# 2) 可观测性 label（整卡显存记账，强烈建议随节点加入时打）
kubectl label node <node> aliyun.accelerator/ppu_mem=98304MiB --overwrite
```

### MIG manager（可选，自动重切分）

`install.sh` 只部署 plugin 与 exporter；需要按节点 annotation/ConfigMap
自动切分 MIG 时，在控制平面执行 manager 部署编排（会创建 SA/RBAC/Secret/
DS 并生成 `/root/ppu-test/.ppu-mig-kubeconfig`）：

```bash
bash pkg/device/ppu/scripts/ppu-mig-ds-deploy.sh
# 离线包已提供 manifests/ppu-mig-manager-ds.yaml 与 manager runtime tar；
# 无仓库源码时，可在控制平面 apply 该 manifest，并按 DEPLOY.md §A.4 生成
# 各节点 /root/ppu-test/.ppu-mig-kubeconfig（权限 600）。
kubectl -n kube-system rollout status ds/ppu-mig-manager --timeout=120s
```

**验收**：

```bash
kubectl get ds -n kube-system | grep ppu
#   期望：ppu-mig-device-plugin-ds / ppu-smi-exporter-ds
#         （+ ppu-mig-manager 可选）全部 READY（节点数即副本数）
kubectl -n kube-system rollout status ds/ppu-mig-device-plugin-ds --timeout=120s
kubectl -n kube-system rollout status ds/ppu-smi-exporter-ds --timeout=120s

kubectl logs -n kube-system -l app.kubernetes.io/component=hami-ppu-device-plugin --tail=3 | grep serving
#   期望：serving alibabacloud.com/ppu on .../alibabacloud.com-ppu.sock (N devices)

kubectl describe node <node> | grep -A4 Allocatable | grep ppu
#   期望：alibabacloud.com/ppu: N（+已切 MIG 规格）

curl -s 127.0.0.1:9402/metrics | grep ppu_up   # 期望 1
```

**PPU 调度冒烟**：

```bash
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: ppu-smoke
spec:
  restartPolicy: Never
  containers:
  - name: c
    image: docker.io/projecthami/hami:v2.11.0-ppu.3
    imagePullPolicy: IfNotPresent
    command: ["sleep", "60"]
    resources:
      limits:
        alibabacloud.com/ppu: "1"        # 整卡；MIG 用 ppu-28u.4g48gb 等
EOF
kubectl get pod ppu-smoke -w
#   期望：Running
kubectl get pod ppu-smoke -o jsonpath='{.metadata.annotations.hami\.io/ppu-devices-allocated}{"\n"}'
#   期望：<node>-ppu-N,ppu,98304,100:;（份额非 0,0 即记账生效）
kubectl delete pod ppu-smoke --wait=true
```

> **节点锁说明**：`hami.io/mutex.lock` 是带过期时间的节点级租约（推荐
> 30s），Pod 删除后注解保留到租约过期，下一次调度自动清理/接管；若某
> Pod 长期 Pending 且 `hami.io/bind-phase=allocating`，修复或删除该异常
> Pod 后才能释放其占用的节点锁。

## 升级 / 回滚

### 控制面（Helm）

```bash
# 升级：导入/准备新 chart 与主镜像后执行
helm upgrade --install hami hami-ppu-2.11.0-ppu.3.tgz -n kube-system \
  -f values-ppu.yaml --set scheduler.nodeLockExpire=30s \
  --wait --timeout 10m

# 回滚（需本地保留旧 chart；或从 registry 拉取上一版本）
helm history hami -n kube-system
helm rollback hami <上一revision> -n kube-system --wait --timeout 10m
```

### 节点级组件

```bash
# 1) 每节点导入新版本镜像（离线包 images/，或 ctr pull 后 retag）
ctr -n k8s.io images import images/hami-ppu-device-plugin-v2.11.0-ppu.3.tar
ctr -n k8s.io images import images/hami-ppu-manager-runtime-v2.11.0-ppu.3.tar

# 2) 同步宿主脚本（重新执行包内 install.sh 或手工替换 /root/ppu-test/）
bash install.sh

# 3) 更新 DS 镜像引用并滚动重启（离线本地名）
kubectl -n kube-system set image ds/ppu-mig-device-plugin-ds \
  plugin=docker.io/library/hami-ppu-device-plugin:v2.11.0-ppu.3
kubectl -n kube-system set image ds/ppu-smi-exporter-ds \
  exporter=docker.io/library/hami-ppu-device-plugin:v2.11.0-ppu.3
# 已部署 manager 时：
kubectl -n kube-system set image ds/ppu-mig-manager \
  manager=docker.io/library/hami-ppu-manager-runtime:v2.11.0-ppu.3

kubectl -n kube-system rollout restart ds/ppu-mig-device-plugin-ds
kubectl -n kube-system rollout restart ds/ppu-smi-exporter-ds
kubectl -n kube-system rollout restart ds/ppu-mig-manager 2>/dev/null || true
kubectl -n kube-system rollout status ds/ppu-mig-device-plugin-ds --timeout=120s
kubectl -n kube-system rollout status ds/ppu-smi-exporter-ds --timeout=120s

# 4) 节点级回滚：导入旧镜像 tar + set image 回旧 tag + rollout status；
#    或 kubectl -n kube-system rollout undo ds/<ds-name>
```

> 若存量节点仍残留旧 systemd 单元，启用 DS 前先停止并禁用，避免双跑：
> `systemctl disable --now ppu-mig-device-plugin ppu-smi-exporter ppu-mig-manager`。

## 可观测性对接

- **分配视图**（官方指标族）：`kubectl -n kube-system port-forward
  svc/hami-scheduler 31993:31993` 后抓 `:31993/metrics`——
  `hami_vgpu_memory_allocated_bytes` / `hami_gpu_shared_count` /
  `hami_gpu_core_allocated_ratio` 等已含 PPU 份额；
- **使用视图**（设备级）：`ppu-smi-exporter`（:9402，33 族）；
- **Prometheus Operator（推荐，810E 2026-12-25 实测）**：集群安装
  kube-prometheus-stack（58.1.0 / operator v0.73.0，Grafana 可关闭）后，
  apply 仓库 `examples/ppu/ppu-monitoring-servicemonitor.yaml`：在
  `kube-system` 创建 `hami-scheduler-metrics` ServiceMonitor 以及
  `ppu-smi-exporter` Service + ServiceMonitor（无需手工修改 Prometheus
  配置；`serviceMonitorSelector` 为空 `{}` 时全集群匹配）。安装参数、离线
  镜像（kube-state-metrics 走 `m.daocloud.io` 镜像源、certgen）与 20/20
  Targets 实测见 `pkg/device/ppu/DEPLOY.md §A.9`。
- 未装 Prometheus Operator 时可退回静态抓取（仅演示）：

```yaml
scrape_configs:
- job_name: hami-scheduler
  kubernetes_sd_configs: [{role: endpoints}]
  relabel_configs:
  - source_labels: [__meta_kubernetes_service_name]
    regex: hami-scheduler
    action: keep
- job_name: ppu-node
  static_configs: [{targets: ['<node-ip>:9402']}]
```

## 已知边界

1. **nvidia vGPU 上限流不可用**（无 libvgpu.so）——纯 nvidia 整卡
   （`nvidia.com/gpu`）场景可用官方镜像或本镜像不做限制场景；
2. **PPU 整卡显存记账**依赖节点 label `aliyun.accelerator/ppu_mem`
   （如 `98304MiB`），缺失仅影响整卡 memory 指标不影响调度；
3. **使用视图 per-container 指标**（`hami_vgpu_*_used_*`）依赖
   HAMi-Core 运行时，PPU 裸直通 + MIG 硬隔离天然不适用，由设备级
   exporter 覆盖（独占模式容器↔设备 1:1）；
4. **无 registry 环境**：新节点接入前必须先 `ctr import` plugin 与
   manager runtime 镜像并放好脚本，否则 DS Pod `ImagePullBackOff`/
   `CrashLoop`（自愈：补齐后 kubelet 自动重试）；
5. **MIG 识别依赖 PPU SDK lib**：DS 默认 hostPath 挂载宿主
   `/opt/pg1/targets/x86_64-linux/lib` → 容器 `/opt/ppu-sdk/lib` 并设
   `LD_LIBRARY_PATH=/opt/ppu-sdk/lib`（810E 驱动标准路径）；驱动装在其
   他目录时需同步改 `ppu-device-plugin-ds.yaml`，否则容器内 `ppu-smi`
   对 MIG profile 输出 `Not Found`；
6. **MIG manager 需要宿主 kubeconfig**：`/root/ppu-test/.ppu-mig-kubeconfig`
   由控制平面部署编排生成并分发；仅导入镜像不会自动创建该文件。
