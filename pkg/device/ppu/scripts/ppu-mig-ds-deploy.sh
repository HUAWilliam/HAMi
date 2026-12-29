#!/bin/bash
# ppu-mig-ds-deploy.sh — ppu-mig-manager DaemonSet 部署编排（master 跑一次）
#
# 步骤：
#   1. apply SA/ClusterRole/Binding/Secret/DaemonSet（ppu-mig-ds.yaml）
#   2. 等待 Secret token 就绪 → 生成宿主 kubeconfig（写到本机
#      /root/ppu-test/.ppu-mig-kubeconfig，600 权限）
#   3. 打印多节点分发指引（worker 需 kubeconfig + 脚本目录 + 镜像）
#
# 前置：
#   - /root/ppu-test/ 已有 ppu-mig-manager.py / ppu-mig-planner.py /
#     ppu-mig-ctl.sh
#   - 节点本地已有 DaemonSet 镜像（docker.io/library/hami-ppu-manager-runtime:
#     v2.11.0-ppu.3，IfNotPresent）。多节点分发见 ds.yaml 注释。
#   - 节点要跑 manager 的宿主目录就绪（DaemonSet 覆盖所有节点）
#
# 单节点注意：manager 双跑冲突（systemd + DaemonSet 同时 reconcile）。
# DaemonSet 上线前停 systemd 单元：systemctl disable --now ppu-mig-manager
set -euo pipefail
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PPU_TEST_DIR="${PPU_TEST_DIR:-/root/ppu-test}"
KUBECONFIG_FILE="$PPU_TEST_DIR/.ppu-mig-kubeconfig"

[ -d "$PPU_TEST_DIR" ] || { echo "ERROR: $PPU_TEST_DIR not found" >&2; exit 1; }
[ -f "$PPU_TEST_DIR/ppu-mig-manager.py" ] || {
  echo "ERROR: ppu-mig-manager.py not in $PPU_TEST_DIR" >&2; exit 1; }

echo '== 1/3 apply SA/RBAC/Secret/DaemonSet =='
kubectl apply -f "$SCRIPT_DIR/ppu-mig-ds.yaml"

echo '== 2/3 wait token & write kubeconfig =='
for i in $(seq 1 30); do
  TOKEN=$(kubectl -n kube-system get secret ppu-mig-manager-token \
    -o 'jsonpath={.data.token}' 2>/dev/null || true)
  [ -n "$TOKEN" ] && break
  sleep 1
done
[ -n "$TOKEN" ] || { echo 'ERROR: token secret not ready' >&2; exit 1; }
APISERVER=$(kubectl config view --minify -o 'jsonpath={.clusters[0].cluster.server}')
umask 077
{
  echo 'apiVersion: v1'
  echo 'kind: Config'
  echo 'clusters:'
  echo '- name: ppu-mig'
  echo '  cluster:'
  echo "    server: $APISERVER"
  echo '    certificate-authority: /etc/kubernetes/pki/ca.crt'
  echo 'users:'
  echo '- name: ppu-mig-manager'
  echo '  user:'
  echo "    token: $(echo "$TOKEN" | base64 -d)"
  echo 'contexts:'
  echo '- name: ppu-mig'
  echo '  context:'
  echo '    cluster: ppu-mig'
  echo '    user: ppu-mig-manager'
  echo 'current-context: ppu-mig'
} > "$KUBECONFIG_FILE"
chmod 600 "$KUBECONFIG_FILE"
echo "kubeconfig written: $KUBECONFIG_FILE (apiserver=$APISERVER)"

echo '== 3/3 verify (this node) =='
KUBECONFIG="$KUBECONFIG_FILE" kubectl get nodes >/dev/null \
  && echo 'RBAC token OK' \
  || { echo 'ERROR: kubeconfig token verify failed' >&2; exit 1; }

cat <<EOF

多节点分发（每台 worker）：
  1. 脚本目录： scp $PPU_TEST_DIR/ppu-mig-*.py $PPU_TEST_DIR/ppu-mig-ctl.sh \\
       <worker>:$PPU_TEST_DIR/
  2. kubeconfig：scp $KUBECONFIG_FILE <worker>:$PPU_TEST_DIR/
     （worker 需 /etc/kubernetes/pki/ca.crt，kubeadm 节点自带；
       apiserver $APISERVER 需网络可达）
  3. DaemonSet 镜像：ctr -n k8s.io images export <tar> 后 scp +
     import（见 ppu-mig-ds.yaml 注释；或推内网 registry 改 image）
  4. DaemonSet 自动覆盖新节点（tolerations 全容忍）。

单节点切换提示：DaemonSet 与 systemd manager 双跑会冲突，
上线前执行 systemctl disable --now ppu-mig-manager。
EOF
