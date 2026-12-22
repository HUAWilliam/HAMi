# HAMi 离线安装包（v2.11.0-ppu.1）

> 交付物：合并上游 `Project-HAMi:master`（至 #3870）+ PPU 后端改进
> （官方指标族份额记账、exporter v2 等）的全量制品。含 PPU（阿里灵骏
> 真武）后端，开箱支持 13+1 种异构硬件调度。

## 包内容

| 文件 | 说明 |
|---|---|
| `hami_v2.11.0-ppu.1.image.tgz` | HAMi 主镜像（scheduler extender / webhook / 各硬件 device plugin / monitor 单镜像多用途），完整名 `docker.io/projecthami/hami:v2.11.0-ppu.1`，amd64，242MB |
| `hami-2.11.0.tgz` | 官方 helm chart 2.11.0（未修改，参数化安装） |
| `values-ppu.yaml` | PPU 集群推荐值（imageTag 指离线镜像、关 nvidia DS） |
| `bin/` | 裸二进制制品（scheduler / vGPUmonitor / remoteGPUmonitor / nvidia-device-plugin），供 systemd 直部署场景 |
| `INSTALL.md` | 本文件 |

**与官方镜像的差异**：不含 `libvgpu.so`（nvidia HAMi-Core，上限流/
显存限制功能），因构建环境离线无法编译 cuda 组件。scheduler / webhook /
monitor / 全部非 nvidia 硬件插件（含 PPU）不受影响；nvidia 卡场景
请用官方镜像。

## 前置条件

1. Kubernetes ≥ 1.23，containerd 运行时；
2. 离线环境预存镜像（拉取策略 IfNotPresent，本地命中不访问网络）：
   - `registry.aliyuncs.com/google_containers/kube-scheduler:<集群版本>`
     （chart 自动匹配集群版本 tag）
   - `registry.aliyuncs.com/google_containers/kube-webhook-certgen:v1.6.9`
3. PPU 节点已部署自研 `ppu-mig-device-plugin`（节点上报
   `alibabacloud.com/ppu` 系列资源，见 `pkg/device/ppu/DEPLOY.md §2.4`）；
   非 PPU 硬件对应各自的 device plugin。

## 安装步骤

```bash
# 1) 导入主镜像（k8s.io namespace，kubelet 与 helm 均使用该存储）
ctr -n k8s.io images import hami_v2.11.0-ppu.1.image.tgz

# 验证
ctr -n k8s.io images ls | grep projecthami/hami
# 期望：docker.io/projecthami/hami  v2.11.0-ppu.1

# 2) 安装（两种方式二选一）
# 方式 A：推荐值文件
helm install hami hami-2.11.0.tgz -n kube-system -f values-ppu.yaml

# 方式 B：命令行覆盖
helm install hami hami-2.11.0.tgz -n kube-system \
  --set imageTag=v2.11.0-ppu.1 \
  --set devicePlugin.enabled=false

# 3) 验收
kubectl get pods -n kube-system | grep hami
# 期望：hami-scheduler-<pod> 2/2 Running（kube-scheduler + vgpu-scheduler-extender）
#       hami-webhook-<pod>   1/1 Running

# 4) PPU 调度冒烟（节点已有 ppu 资源时）
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: ppu-smoke
spec:
  restartPolicy: Never
  containers:
  - name: c
    image: <任意本地镜像>
    command: ["sleep", "30"]
    resources:
      limits:
        alibabacloud.com/ppu: "1"        # 整卡；MIG 用 ppu-28u.4g48gb 等
EOF
kubectl get pod ppu-smoke -o jsonpath='{.metadata.annotations.hami\.io/ppu-devices-allocated}'
# 期望：<node>-ppu-0,ppu,98304,100（份额非 0,0 即记账生效）
```

## 可观测性对接

- **分配视图**（官方指标族）：`kubectl -n kube-system port-forward
  svc/hami-scheduler 31993:31993` 后抓 `:31993/metrics`——
  `hami_vgpu_memory_allocated_bytes` / `hami_gpu_shared_count` /
  `hami_gpu_core_allocated_ratio` 等已含 PPU 份额；
- **使用视图**（设备级）：节点级 `ppu-smi-exporter`（:9402，33 族，
  见 DEPLOY.md §A.5）；
- Prometheus 示例（离线集群内）：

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
   （如 `98304MiB`），缺失仅影响整卡 memory 指标不影响调度，补打后
   须重启 plugin 触发重注册（DEPLOY.md §A.7）；
3. **使用视图 per-container 指标**（`hami_vgpu_*_used_*`）依赖
   HAMi-Core 运行时，PPU 裸直通 + MIG 硬隔离天然不适用，由设备级
   exporter 覆盖（独占模式容器↔设备 1:1）。
