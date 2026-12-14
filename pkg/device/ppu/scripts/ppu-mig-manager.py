#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""ppu-mig-manager — annotation 驱动的 MIG 重切分 watcher（810E 版 MIG Manager）。

对齐 NVIDIA GPU Operator MIG Manager 的形态：运维/上层只改一个
annotation，manager 自动 reconcile（planner 算最小变更集 →
ppu-mig-ctl 执行 drain/disable/enable/verify/restore 全链）。

annotations（kubectl annotate --overwrite）:
  alibabacloud.com/ppu-mig-config          目标（planner demand 语法）
  alibabacloud.com/ppu-mig-state           disabled|applying|success[:shortage=N]|error:<msg>
  alibabacloud.com/ppu-mig-applied-config  已成功应用的目标值

用法:
  ppu-mig-manager.py --node <node> [--interval 30] [--once] [--dry-run]
  ppu-mig-manager.py --self-test

reconcile 状态机（每个 interval）:
  1. config 缺失/disabled → state=disabled，跳过
  2. state=applying → 跳过（本进程单线程同步执行；启动时清理残留）
  3. state=error → 跳过（人工 `kubectl annotate node <node>
     alibabacloud.com/ppu-mig-state-` 删除后重试）
  4. config == applied-config 且 state=success → 已达成，跳过
  5. 其余 → planner 算变更集：
     无变更 → 直接写 applied+success
     有变更 → state=applying → drain → disable(回收) → enable(新切)
     → verify → restore → applied=config, state=success
     失败 → state=error:<msg>（restore 兜底 uncordon）

安全约束:
  - 变更期间整节点 cordon（drain 语义），执行链同步，无重入
  - manager 崩溃 → systemd 重启 → 清理 applying 残留 → 按现状重算
    变更集继续（reconcile 幂等自愈）
  - 需求有缺口时继续执行最优可达布局，state 标注 shortage=N
"""

import argparse
import importlib.util
import os
import subprocess
import sys
import time

BASE = os.path.dirname(os.path.abspath(__file__))
_spec = importlib.util.spec_from_file_location(
    'planner', os.path.join(BASE, 'ppu-mig-planner.py'))
planner = importlib.util.module_from_spec(_spec)
if _spec.loader is None:
    raise SystemExit('ppu-mig-planner.py not found in %s' % BASE)
_spec.loader.exec_module(planner)

CONFIG_KEY = 'alibabacloud.com/ppu-mig-config'
STATE_KEY = 'alibabacloud.com/ppu-mig-state'
APPLIED_KEY = 'alibabacloud.com/ppu-mig-applied-config'
CTL = os.path.join(BASE, 'ppu-mig-ctl.sh')
CARDS = 16


def kubectl(*args, check=True, timeout=120):
    cmd = ['kubectl'] + list(args)
    # PIPE 风格兼容远端 python3.6（capture_output/text 需 3.7+）
    r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                       universal_newlines=True, timeout=timeout)
    if check and r.returncode != 0:
        raise RuntimeError('kubectl %s failed: %s' % (
            ' '.join(args), r.stderr.strip()[:300]))
    return r.stdout


def get_anno(node, key):
    jp = '{.metadata.annotations.' + key.replace('.', '\\.') + '}'
    out = kubectl('get', 'node', node, '-o', 'jsonpath=' + jp, check=False).strip()
    return out if out else None


def set_anno(node, key, value):
    kubectl('annotate', 'node', node, '%s=%s' % (key, value), '--overwrite')


def log(msg):
    print('[manager] %s' % msg, flush=True)


def run_ctl(*args, timeout=900):
    cmd = ['bash', CTL] + [str(a) for a in args]
    log('$ %s' % ' '.join(cmd))
    r = subprocess.run(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                       universal_newlines=True, timeout=timeout)
    out = (r.stdout + r.stderr).strip()
    if out:
        for line in out.splitlines():
            log('  | %s' % line)
    if r.returncode != 0:
        raise RuntimeError('ppu-mig-ctl %s failed (rc=%d)' % (
            ' '.join(str(a) for a in args), r.returncode))
    return out


def change_cards(add4, add8, del4, del8):
    return sorted(set(add4) | set(add8) | set(del4) | set(del8))


def apply_changes(add4, add8, del4, del8):
    cards = change_cards(add4, add8, del4, del8)
    run_ctl('drain', *cards)
    try:
        for c in del4 + del8:
            run_ctl('disable', c)
        for c in add4:
            run_ctl('enable', c, '4g48gb,4g48gb')
        for c in add8:
            run_ctl('enable', c, '8g96gb')
        run_ctl('verify', '--timeout', 360)
    finally:
        run_ctl('restore')


def reconcile(node, dry_run=False):
    config = get_anno(node, CONFIG_KEY)
    state = get_anno(node, STATE_KEY)
    if not config or config == 'disabled':
        if state not in (None, 'disabled'):
            set_anno(node, STATE_KEY, 'disabled')
            log('config removed/disabled -> state=disabled')
        return 'disabled'
    if state == 'applying':
        return 'skip-applying'
    if state and state.startswith('error'):
        return 'skip-error (retry: kubectl annotate node %s %s-)' % (node, STATE_KEY)
    applied = get_anno(node, APPLIED_KEY)
    if config == applied and state and state.startswith('success'):
        return 'idle'

    demand = planner.parse_demand(config)
    plan, key = planner.solve(demand, CARDS)
    _, m4, m8, whole = planner.read_current(node)
    add4, add8, del4, del8 = planner.plan_changes(plan, m4, m8, whole)
    log('config=%r plan=%s shortage=%d waste=%d' % (config, plan, key[0], key[1]))
    log('current: m4=%s m8=%s whole=%s' % (sorted(m4), sorted(m8), sorted(whole)))
    if not (add4 or add8 or del4 or del8):
        set_anno(node, APPLIED_KEY, config)
        set_anno(node, STATE_KEY, 'success')
        log('no changes needed -> applied+success')
        return 'already-satisfied'
    log('changes: add4=%s add8=%s del4=%s del8=%s' % (add4, add8, del4, del8))
    if dry_run:
        return 'dry-run'
    if key[0] > 0:
        log('!! demand shortage=%d, applying best-effort layout' % key[0])
    set_anno(node, STATE_KEY, 'applying')
    try:
        apply_changes(add4, add8, del4, del8)
        set_anno(node, APPLIED_KEY, config)
        set_anno(node, STATE_KEY,
                 'success' if key[0] == 0 else 'success:shortage=%d' % key[0])
        log('applied config=%r' % config)
        return 'applied'
    except Exception as e:
        msg = str(e).replace('\n', ' ')[:160]
        set_anno(node, STATE_KEY, 'error:%s' % msg)
        log('FAILED: %s' % msg)
        return 'failed:%s' % msg


def system_active(unit):
    r = subprocess.run(['systemctl', 'is-active', unit], stdout=subprocess.PIPE,
                       stderr=subprocess.PIPE, universal_newlines=True, timeout=30)
    return r.returncode == 0


def recover_interrupted(node):
    """启动自愈：上次硬中断（stop/kill/OOM）时 restore 没跑，
    检测 cordon/exporter 残留并兜底恢复。ppu-mig-ctl restore 幂等。"""
    if get_anno(node, STATE_KEY) != 'applying':
        return
    set_anno(node, STATE_KEY, 'error:stale-applying (recovered by restart)')
    log('cleared stale applying state from previous run')
    try:
        unsched = kubectl('get', 'node', node,
                          '-o', 'jsonpath={.spec.unschedulable}', check=False).strip()
        exporter = system_active('gpu_exporter')
        if unsched == 'true' or not exporter:
            log('interrupted apply detected (cordoned=%s exporter=%s), running restore'
                % (unsched, exporter))
            run_ctl('restore')
    except Exception as e:
        log('restore fallback failed: %s' % e)


def detect_node():
    out = kubectl('get', 'nodes', '-o', 'name').strip().splitlines()
    if len(out) != 1:
        raise SystemExit('multiple nodes found; specify --node')
    return out[0].split('/', 1)[1]


def self_test():
    jp = '{.metadata.annotations.' + CONFIG_KEY.replace('.', '\\.') + '}'
    assert jp == '{.metadata.annotations.alibabacloud\\.com/ppu-mig-config}'
    assert change_cards([2, 3], [], [], []) == [2, 3]
    assert change_cards([], [], [3, 2, 1, 0], [5]) == [0, 1, 2, 3, 5]
    assert change_cards([2, 3], [], [], [2]) == [2, 3]
    assert change_cards([], [4], [], []) == [4]
    assert planner.parse_demand('ppu=12,ppu-28u.4g48gb=8') == {
        'ppu': 12, 'ppu-28u.4g48gb': 8}
    plan, key = planner.solve({'ppu': 12, 'ppu-28u.4g48gb': 8}, CARDS)
    assert plan == (12, 4, 0) and key[0] == 0, (plan, key)
    add4, add8, del4, del8 = planner.plan_changes(plan, {0, 1}, set(), set(range(2, 16)))
    assert (add4, add8, del4, del8) == ([2, 3], [], [], []), (add4, add8, del4, del8)
    add4, add8, del4, del8 = planner.plan_changes(
        (16, 0, 0), {0, 1, 2, 3}, {5}, set(range(6, 16)) | {4})
    assert (add4, add8, del4, del8) == ([], [], [3, 2, 1, 0], [5]), (add4, add8, del4, del8)
    print('self-test OK')


def main():
    ap = argparse.ArgumentParser(description='PPU MIG Manager (annotation-driven)')
    ap.add_argument('--node', help='node name (default: auto-detect single node)')
    ap.add_argument('--interval', type=int, default=30)
    ap.add_argument('--once', action='store_true', help='run reconcile once and exit')
    ap.add_argument('--dry-run', action='store_true', help='print changes only')
    ap.add_argument('--self-test', action='store_true')
    args = ap.parse_args()
    if args.self_test:
        self_test()
        return
    node = args.node or detect_node()
    log('managing node %s (interval=%ds)' % (node, args.interval))
    recover_interrupted(node)
    while True:
        try:
            r = reconcile(node, args.dry_run)
            log('reconcile: %s' % r)
        except Exception as e:
            log('reconcile crashed: %s' % e)
        if args.once:
            break
        time.sleep(args.interval)


if __name__ == '__main__':
    main()
