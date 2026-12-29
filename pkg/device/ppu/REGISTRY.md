# PPU 镜像仓库交付与部署映射（v2.11.0-ppu.3）

> 适用范围：内网镜像仓库 `registry.pubdev.cloud/ai-platform`。本文固化
> PPU 发行版各镜像/chart 的仓库 tag、digest、来源本地名与 K8s 部署对象；
> 离线包安装见 [charts/hami/OFFLINE-INSTALL.md](../../../charts/hami/OFFLINE-INSTALL.md)，
> 新节点纳管见 [NODE-ADD.md](NODE-ADD.md)。

## 1. 仓库与认证

- 仓库根：`registry.pubdev.cloud/ai-platform`（Harbor，私有项目，匿名
  拉取返回 `401 Bearer ... scope="repository:...:pull"`）。
- 凭证使用占位符 `<user>` / `<password>`，**禁止把真实密码写入仓库、
  清单、Helm values 或日志**：
  - Helm：`helm registry login registry.pubdev.cloud -u <user> --password-stdin`
  - 节点 containerd：配置该仓库凭证后 `ctr -n k8s.io images pull ...`；
    或创建 K8s `docker-registry` Secret：
    ```bash
    kubectl -n kube-system create secret docker-registry regcred \
      --docker-server=registry.pubdev.cloud \
      --docker-username=<user> --docker-password=<password>
    ```
  - chart Pod 通过 `global.imagePullSecrets` 引用 Secret；独立 DS 清单
    在 Pod spec 中加 `imagePullSecrets: [{name: regcred}]`。
- 节点网络：`registry.pubdev.cloud` 需在每台节点可解析且可达。本环境
  810E DNS 解析公网入口 `14.18.99.238`；若节点默认解析到不可达内网
  入口 `172.16.4.16`（node2 曾出现），需在节点 `/etc/hosts` 写入实际
  可达入口（或使用内网可达的 registry 入口）。
- 版本号约定：镜像/Chart appVersion 统一为 `v2.11.0-ppu.3`，Chart
  version 为不带 `v` 的 `2.11.0-ppu.3`；`asllm-ppu` 推理镜像使用完整
  版本链 tag（见下表）。
- v2.11.0-ppu.3 发布时已清理 Harbor 中无 tag 的旧构建残留（旧主镜像与
  旧 chart digest）；当前有效制品以 §2 表和 digest 为准，部署后建议
  用实际拉取 digest 核对。

## 2. Tag 总表

| 组件 | 仓库 tag（`registry.pubdev.cloud/` 后路径） | digest | 来源本地名 / 离线包 | 部署对象与方式 |
|---|---|---|---|---|
| HAMi 控制面（scheduler extender + admission webhook） | `ai-platform/hami-ppu:v2.11.0-ppu.3` | `sha256:10ce56d13238db5b5073c0b4e8f1aaebd25be33fe4dc2376e26a83ce7a5b41c6` | 本地 `docker.io/projecthami/hami:v2.11.0-ppu.3`；离线包 `hami_v2.11.0-ppu.3.image.tgz` | Helm Release `hami`（`kube-system`），部署 chart `oci://registry.pubdev.cloud/ai-platform/hami-ppu:2.11.0-ppu.3` |
| PPU device plugin / exporter | `ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3` | `sha256:09bb1a0c805bb5a8332ea1e4c7728c1bb301912394b2d22fa6015982316d268f` | 本地 `docker.io/library/hami-ppu-device-plugin:v2.11.0-ppu.3`；离线包 `images/hami-ppu-device-plugin-v2.11.0-ppu.3.tar` | DS `ppu-mig-device-plugin-ds`（`plugin` 容器）+ DS `ppu-smi-exporter-ds`（`exporter` 容器复用同一镜像） |
| MIG manager 运行时（仅 nsenter 启动器） | `ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3` | `sha256:9aabd5624bc50b92fa11daa40b7da5caac57e9d85f280d2e87913e93a8e552c4` | 本地 `docker.io/library/hami-ppu-manager-runtime:v2.11.0-ppu.3` | DS `ppu-mig-manager`，由 `pkg/device/ppu/scripts/ppu-mig-ds-deploy.sh` 部署 |
| Qwen4 推理镜像（sglang/vllm） | `ai-platform/asllm-ppu:2.2.1-post.qwen4.devel-pytorch2.13.0-ubuntu24.04-sail2.2.0-cuda13.0-sglang0.5.22-vllm0.27.0-py312` | `sha256:c0539838149479c11ee1f90147b497570f8bf5bdd55586ce6ae309677ea0dcaa` | 本地别名 `docker.io/library/asllm:qwen4-devel`；OSS `asllm_2.2.1-post.qwen4.devel-...tar` | 业务推理 Pod/Deployment（`examples/ppu/qwen4-*.yaml`、`qwen3next-*.yaml`），非 HAMi chart/节点组件 |
| HAMi PPU Helm Chart | `ai-platform/hami-ppu`（OCI tag `2.11.0-ppu.3`） | `sha256:c815b4673322484f5e1def1607f7ba754522f8876412a9a1f838a3db1e7974ab` | 由 `charts/hami` 重打包（`hami-ppu-2.11.0-ppu.3.tgz`） | Helm OCI 安装/升级，见 §3 |

**关键点**：

- v2.11.0-ppu.3 全部镜像采用**干净 Ubuntu 24.04 基础层 + 最新源码编译
  二进制**的构建，不依赖旧 HAMi 基础镜像；镜像解压体积：
  主镜像 322.8MB（压缩 91.4MiB）、plugin 镜像 146.5MB（压缩 44.7MiB）、
  manager 运行时 87.65MB，离线导入体积小。
- exporter **无独立镜像**：`ppu-smi-exporter-ds` 复用
  `hami-ppu-device-plugin` 镜像，通过 `hostPID`+`privileged`+`nsenter`
  在宿主 PID 1 命名空间执行 `/root/ppu-test/ppu-smi-exporter.py`；宿主
  脚本不在镜像内，必须随节点脚本一并落盘。
- manager 镜像只提供带完整 `util-linux nsenter` 的启动环境；manager /
  planner / ctl 脚本仍在宿主 `/root/ppu-test/`。
- 推理镜像 `asllm-ppu` 为 36.69 GiB 大镜像，首次经 10Mbps 出口推送
  耗时约 5 小时；manifest 未提交前 registry 查询返回 404，使用前按上表
  digest 校验。

## 3. 控制面部署（Helm OCI）

推送的 `hami-ppu:2.11.0-ppu.3` 由仓库 `charts/hami` 重打包而来，固化默认值：

- `Chart.yaml`：`name: hami-ppu`、`version: 2.11.0-ppu.3`、
  `appVersion: 2.11.0-ppu.3`；
- `values.yaml`：
  - `nameOverride: hami`（保持资源名 `hami-scheduler`、webhook 配置名与
    `app.kubernetes.io/name: hami` 标签，ServiceMonitor 选择器不变）；
  - `devicePlugin.enabled: false`（PPU 设备上报由独立
    `hami-ppu-device-plugin` DS 承担）；
  - `scheduler.extender.image`：
    `registry.pubdev.cloud/ai-platform/hami-ppu:v2.11.0-ppu.3`；
  - `scheduler.kubeScheduler.image`：
    `registry.aliyuncs.com/google_containers/kube-scheduler:v1.28.15`；
  - `scheduler.patch.imageNew`：
    `registry.aliyuncs.com/google_containers/kube-webhook-certgen:v1.6.9`。

```bash
# 1) 登录 registry（OCI 拉取同样需要凭证）
helm registry login registry.pubdev.cloud -u <user> --password-stdin

# 2) 安装/升级（release 名固定 hami，保持与存量资源及监控标签一致；
#    PPU 建议 nodeLockExpire=30s，默认 5m 会拉长同节点串行绑定间隔）
helm upgrade --install hami \
  oci://registry.pubdev.cloud/ai-platform/hami-ppu \
  --version 2.11.0-ppu.3 -n kube-system \
  --set scheduler.nodeLockExpire=30s \
  --wait --timeout 10m

# 3) 如节点不能直接拉私有仓库，加 imagePullSecrets
helm upgrade --install hami \
  oci://registry.pubdev.cloud/ai-platform/hami-ppu \
  --version 2.11.0-ppu.3 -n kube-system \
  --set global.imagePullSecrets[0]=regcred \
  --set scheduler.nodeLockExpire=30s \
  --wait --timeout 10m

# 4) 验收
helm get manifest hami -n kube-system | grep -E 'image:'
# 期望含 hami-ppu:v2.11.0-ppu.3、kube-scheduler:v1.28.15、kube-webhook-certgen:v1.6.9
kubectl -n kube-system get deploy/hami-scheduler
kubectl -n kube-system get pods | grep hami-scheduler
# 期望 hami-scheduler-* 2/2 Running（容器 kube-scheduler + vgpu-scheduler-extender；
# admission webhook 由同一 scheduler 服务提供，不单独部署 Pod）
# 同时确认 webhook 配置与准入策略已注册
kubectl get mutatingwebhookconfiguration | grep -i hami
kubectl get validatingadmissionpolicy hami-webhook 2>/dev/null || true
```

> 完全离线环境仍可使用离线包 `hami-ppu-2.11.0-ppu.3.tgz` + `values-ppu.yaml`
> （流程见 `charts/hami/OFFLINE-INSTALL.md`）；两种方式不要混用不同版本。

## 4. 节点级三件套部署（PPU 节点）

**前置**（每台 PPU 节点；新节点见 `NODE-ADD.md §C.0/C.14`）：

- 宿主 `/root/ppu-test/` 脚本：
  `ppu-smi-exporter.py`、`ppu-mig-manager.py`、`ppu-mig-planner.py`、
  `ppu-mig-ctl.sh`（离线包 `install.sh` 安装到 `/root/ppu-test/` 并软链
  `/usr/local/bin/ppu-mig-ctl.sh`）；
- `/etc/kubernetes/ppu-node.conf` 受限 kubeconfig（plugin annotator 必需）；
- 宿主 PPU SDK lib `/opt/pg1/targets/x86_64-linux/lib`（MIG 识别必需，
  DS 挂入容器 `/opt/ppu-sdk/lib`）。

**镜像准备**（两种方式二选一）：

**方式 A：直接使用 registry 完整镜像名（联网环境推荐）**

```bash
# 在 kube-system 创建私有仓库拉取凭证（节点不能匿名拉取时必需）
kubectl -n kube-system create secret docker-registry regcred \
  --docker-server=registry.pubdev.cloud \
  --docker-username=<user> --docker-password=<password> || true

# 先按仓库样例创建 DS，再把镜像切换到新版本 registry 完整名
kubectl apply -f examples/ppu/ppu-device-plugin-ds.yaml
kubectl apply -f examples/ppu/ppu-smi-exporter-ds.yaml
kubectl -n kube-system set image ds/ppu-mig-device-plugin-ds \
  plugin=registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3
kubectl -n kube-system set image ds/ppu-smi-exporter-ds \
  exporter=registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3

# 为上述 Pod 补充 imagePullSecrets（已配置节点级 registry 凭证可跳过）
for ds in ppu-mig-device-plugin-ds ppu-smi-exporter-ds; do
  kubectl -n kube-system patch ds "$ds" --type=merge \
    -p '{"spec":{"template":{"spec":{"imagePullSecrets":[{"name":"regcred"}]}}}}'
done

# manager（先执行部署编排，再切到新运行时镜像）
bash pkg/device/ppu/scripts/ppu-mig-ds-deploy.sh
kubectl -n kube-system set image ds/ppu-mig-manager \
  manager=registry.pubdev.cloud/ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3
# 若脚本生成时 Pod 还引用本地名且未导入，可补拉取凭证后 rollout restart
kubectl -n kube-system rollout restart ds/ppu-mig-manager
```

**方式 B：使用本地兼容名（离线包 / 拉取后 retag）**

```bash
# 离线包节点目录 images/ 下导入（k8s.io namespace，kubelet 可见）
ctr -n k8s.io images import images/hami-ppu-device-plugin-v2.11.0-ppu.3.tar
ctr -n k8s.io images import images/hami-ppu-manager-runtime-v2.11.0-ppu.3.tar

# 或从 registry 拉取后映射到仓库样例默认的本地名
ctr -n k8s.io images pull --user <user>:<password> \
  registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3
ctr -n k8s.io images tag \
  registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3 \
  docker.io/library/hami-ppu-device-plugin:v2.11.0-ppu.3

ctr -n k8s.io images pull --user <user>:<password> \
  registry.pubdev.cloud/ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3
ctr -n k8s.io images tag \
  registry.pubdev.cloud/ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3 \
  docker.io/library/hami-ppu-manager-runtime:v2.11.0-ppu.3
```

**部署与验收**（首次 apply 前确保存量节点旧 systemd 单元已停用，防双跑；
方式 A 已在上节 apply，方式 B / 离线包按下面执行）：

```bash
# device plugin + ppu-smi-exporter（两者都复用 device-plugin 镜像）
kubectl apply -f examples/ppu/ppu-device-plugin-ds.yaml
kubectl apply -f examples/ppu/ppu-smi-exporter-ds.yaml

# MIG manager（SA/RBAC/Secret/DS + 宿主 kubeconfig；控制平面跑一次）
bash pkg/device/ppu/scripts/ppu-mig-ds-deploy.sh
# 方式 A 需把 manager 切到 registry 完整名（方式 B 使用导入的本地名则跳过）：
kubectl -n kube-system set image ds/ppu-mig-manager \
  manager=registry.pubdev.cloud/ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3

# 等待滚动完成
kubectl -n kube-system rollout status ds/ppu-mig-device-plugin-ds --timeout=120s
kubectl -n kube-system rollout status ds/ppu-smi-exporter-ds --timeout=120s
kubectl -n kube-system rollout status ds/ppu-mig-manager --timeout=120s

# 验收
kubectl -n kube-system get ds | grep -E 'ppu-mig-device-plugin-ds|ppu-smi-exporter-ds|ppu-mig-manager'
kubectl -n kube-system get pods -o wide | grep -E 'ppu-mig-device-plugin|ppu-smi-exporter|ppu-mig-manager'
kubectl logs -n kube-system -l app.kubernetes.io/component=hami-ppu-device-plugin --tail=3 | grep serving
kubectl describe node <node> | grep -A4 Allocatable | grep ppu
curl -s 127.0.0.1:9402/metrics | grep ppu_up   # 每节点期望 1
```

**升级/回滚**：先在每节点准备新版本镜像（方式 A 直接指向 registry；
方式 B 导入新 tar 或拉取后 retag），再滚动并验收：

```bash
# 方式 A：切换 DS 到新版本 registry 完整名
kubectl -n kube-system set image ds/ppu-mig-device-plugin-ds \
  plugin=registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3
kubectl -n kube-system set image ds/ppu-smi-exporter-ds \
  exporter=registry.pubdev.cloud/ai-platform/hami-ppu-device-plugin:v2.11.0-ppu.3
kubectl -n kube-system set image ds/ppu-mig-manager \
  manager=registry.pubdev.cloud/ai-platform/hami-ppu-manager-runtime:v2.11.0-ppu.3

# 方式 B：导入新版本 tar（清单本身已引用 ppu.3 本地名时无需 set image）
# ctr -n k8s.io images import images/hami-ppu-device-plugin-v2.11.0-ppu.3.tar
# ctr -n k8s.io images import images/hami-ppu-manager-runtime-v2.11.0-ppu.3.tar

# 宿主脚本同步更新后滚动重启（install.sh 或手工替换 /root/ppu-test/）
kubectl -n kube-system rollout restart ds/ppu-mig-device-plugin-ds
kubectl -n kube-system rollout restart ds/ppu-smi-exporter-ds
kubectl -n kube-system rollout restart ds/ppu-mig-manager

# 单组件回滚（镜像需已在节点存在或 registry 可达）
kubectl -n kube-system rollout undo ds/ppu-mig-device-plugin-ds
```

**调度冒烟（升级/部署后建议执行）**：

```bash
kubectl apply -f - <<'EOF'
apiVersion: v1
kind: Pod
metadata:
  name: ppu-smoke-ppu3
spec:
  restartPolicy: Never
  containers:
  - name: c
    image: registry.pubdev.cloud/ai-platform/hami-ppu:v2.11.0-ppu.3
    imagePullPolicy: IfNotPresent
    command: ["sleep", "60"]
    resources:
      limits:
        alibabacloud.com/ppu: "1"
EOF
kubectl get pod ppu-smoke-ppu3 -w
kubectl get pod ppu-smoke-ppu3 -o jsonpath='{.metadata.annotations.hami\.io/ppu-devices-allocated}{"\n"}'
# 期望 Running 且输出 <node>-ppu-N,ppu,98304,100:;
# 离线环境/节点未预置该镜像时：改用节点已有本地镜像，或在 default namespace 配置拉取凭证
kubectl delete pod ppu-smoke-ppu3 --wait=true
```

> **节点锁说明**：`hami.io/mutex.lock` 是带过期时间的节点级租约（本发行
> 推荐 `scheduler.nodeLockExpire=30s`）。已调度完成的 Pod 删除后锁注解会
> 保留到租约过期，下一次调度自动清理/接管；若某 Pod 长期卡在 Pending
> 且 `hami.io/bind-phase=allocating`（如卷挂载失败），会持有过期锁并导致
> 同节点新 Pod 报 `node lock contention`，应先修复或清理该异常 Pod。

## 5. 推理镜像部署（asllm-ppu）

`asllm-ppu` 是业务推理镜像，不参与 HAMi 控制面/节点三件套的 Helm/DS
部署，按业务 Pod 清单消费：

```bash
# 拉取并按清单别名映射（或直接把 Pod image 改成 registry 完整名）
ctr -n k8s.io images pull --user <user>:<password> \
  registry.pubdev.cloud/ai-platform/asllm-ppu:2.2.1-post.qwen4.devel-pytorch2.13.0-ubuntu24.04-sail2.2.0-cuda13.0-sglang0.5.22-vllm0.27.0-py312
ctr -n k8s.io images tag \
  registry.pubdev.cloud/ai-platform/asllm-ppu:2.2.1-post.qwen4.devel-pytorch2.13.0-ubuntu24.04-sail2.2.0-cuda13.0-sglang0.5.22-vllm0.27.0-py312 \
  docker.io/library/asllm:qwen4-devel

# 示例：选一个与硬件/MIG 布局匹配的清单
kubectl apply -f examples/ppu/qwen4-35b-a3b-int8-mig-pod.yaml
# 其他形态：qwen4-35b-mig2-tp2-pod.yaml、qwen4-35b-a3b-int8-tp2pp2-cross-node*.yaml、
#           qwen4-35b-a3b-int8-tp4-cross-node-rdma.yaml、qwen3next-*.yaml
```

要点：Pod 通过 `limits: alibabacloud.com/ppu`（或 MIG 资源名）向 HAMi
申请设备，按示例挂载模型 `/bmcp/models`、`/dev/alixpu-caps*`、
`/dev/alixpu_sep`；sglang/vllm 的启动参数、模型路径与资源规格以对应
`examples/ppu/*.yaml` 为准。tag 中 `pytorch2.13.0`、`cuda13.0`、
`sail2.2.0`、`sglang0.5.22`、`vllm0.27.0`、`py312` 与镜像内环境严格对应，
升级任一组件需同时更新镜像 tag 并重新校验 digest。

## 6. 发布/校验命令（运维复现）

```bash
# 推送节点级/控制面镜像（ctr；--platform 固定 amd64）
ctr -n k8s.io images push --user <user>:<password> --platform linux/amd64 \
  --max-concurrent-uploaded-layers 8 \
  registry.pubdev.cloud/ai-platform/hami-ppu:v2.11.0-ppu.3 \
  docker.io/projecthami/hami:v2.11.0-ppu.3

# 推送 Helm chart（OCI artifact）
helm push hami-ppu-2.11.0-ppu.3.tgz oci://registry.pubdev.cloud/ai-platform

# 查询/校验（需凭证；私有仓库未带凭证返回 401）
helm show chart oci://registry.pubdev.cloud/ai-platform/hami-ppu --version 2.11.0-ppu.3
```

已完成推送并校验的 digest 见 §2 总表；如重新推送，需同步更新本表与
对应离线包说明中的 digest，避免文档与仓库不一致。
