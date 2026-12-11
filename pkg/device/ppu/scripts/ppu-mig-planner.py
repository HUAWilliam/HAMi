#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""ppu-mig-planner — 810E PPU MIG 静态布局规划器（B 层）。

分层路线：A 层运维协议强化（ppu-mig-ctl + annotator 事件化，已落地）；
本工具是 B 层——把"每张卡切什么"从运维经验变成数据驱动：给定负载
画像（需求向量），枚举 16 卡切分组合，输出最优布局与 ppu-mig-ctl
执行序列。C 层（运行时实例级增删）等阿里 SDK 支持，不在本工具范围。

用法：
  ./ppu-mig-planner.py --demand "ppu=4,ppu-28u.4g48gb=6" [--cards 16]
  ./ppu-mig-planner.py --demand-file demand.txt
  ./ppu-mig-planner.py --demo          # 内置场景演示
  ./ppu-mig-planner.py --self-test     # 内置断言自检

需求向量取值（HAMi 记账口径，一 Pod 只请求单规格）：
  ppu                整卡 Pod 并发数（每 Pod 占一整卡）
  ppu-28u.4g48gb     4g48gb GI 的默认 CI 实例并发数
  ppu-64u.8g96gb     8g96gb GI 的默认 CI 实例并发数

每卡切分约束（810E 实测档位，DEPLOY.md 附录 A）：
  2x4g48gb   每卡 2 个 4g48gb GI（各带 1 个 28u.4g48gb CI）→ 2 实例/卡
  1x8g96gb   每卡 1 个 8g96gb GI（带 1 个 64u.8g96gb CI）  → 1 实例/卡
  整卡        不切分（alibabacloud.com/ppu）

规划目标（按序）：
  1. 最小化缺口（shortage）：需求不可完全满足时缺口最少；
  2. 最小化浪费（waste）：满足需求时空闲实例最少；
  3. 保留整卡（-W）：空闲产能尽量保持整卡形态（保留大节点语义）；
  4. 聚集切分（-F）：MIG 需求相同时用最少卡承载（便于 binpack 同卡
     聚合，也减少碎片卡数）。

局限（如实声明）：静态规划只保证容量供给与聚集形态；瞬时拓扑亲和
（哪个 Pod 落哪张卡）仍由 HAMi Fit 在调度时决定。
"""

import argparse
import json
import subprocess
import sys

# 切分档位：键 → (ppu-smi -cgi 档位串, 供给的资源名, 每卡实例数)
PROFILES = {
    '2x4g48gb': ('4g48gb,4g48gb', 'ppu-28u.4g48gb', 2),
    '1x8g96gb': ('8g96gb', 'ppu-64u.8g96gb', 1),
}
WHOLE = 'ppu'
ALL_SPECS = [WHOLE, 'ppu-28u.4g48gb', 'ppu-64u.8g96gb']


def parse_demand(text):
    """解析 "ppu=4,ppu-28u.4g48gb=6" → dict。未知规格报错。"""
    demand = {}
    if not text or not text.strip():
        raise ValueError('empty demand')
    for part in text.split(','):
        key, sep, val = part.partition('=')
        if not sep:
            raise ValueError('bad demand item %r (want spec=count)' % part)
        key = key.strip()
        if key not in ALL_SPECS:
            raise ValueError('unknown spec %r; valid: %s' % (key, ', '.join(ALL_SPECS)))
        n = int(val)
        if n < 0:
            raise ValueError('negative count for %r' % key)
        demand[key] = demand.get(key, 0) + n
    return demand


def evaluate(partition, demand, cards):
    """给定 (W, F, E) 切分与需求，返回排序键（越小越好）。

    shortage：各规格缺口之和；waste：无缺口时空闲实例之和。
    """
    W, F, E = partition
    supply = {WHOLE: W, 'ppu-28u.4g48gb': 2 * F, 'ppu-64u.8g96gb': E}
    shortage = sum(max(0, demand.get(k, 0) - v) for k, v in supply.items())
    waste = 0
    if shortage == 0:
        waste = sum(max(0, v - demand.get(k, 0)) for k, v in supply.items())
    return (shortage, waste, -W, -F)


def solve(demand, cards):
    """枚举全部 W+F+E=cards 组合，返回最优 (W, F, E)。"""
    best, best_key = None, None
    for W in range(cards + 1):
        for F in range(cards + 1 - W):
            E = cards - W - F
            key = evaluate((W, F, E), demand, cards)
            if best_key is None or key < best_key:
                best, best_key = (W, F, E), key
    return best, best_key


def render(demand, cards, plan, key):
    W, F, E = plan
    shortage, waste = key[0], key[1]
    supply = {WHOLE: W, 'ppu-28u.4g48gb': 2 * F, 'ppu-64u.8g96gb': E}
    lines = []
    lines.append('需求（并发）: ' + ', '.join('%s=%d' % (k, v) for k, v in sorted(demand.items())))
    lines.append('建议布局（共 %d 卡）: 整卡 %d + 2x4g48gb %d 卡 + 1x8g96gb %d 卡' % (cards, W, F, E))
    for spec in ALL_SPECS:
        s, d = supply[spec], demand.get(spec, 0)
        mark = '满足' if s >= d else '缺 %d' % (d - s)
        lines.append('  %-18s 供给 %2d / 需求 %2d  %s' % (spec, s, d, mark))
    if shortage:
        lines.append('!! 存在缺口（合计 %d 实例）：需扩卡或降并发；以下命令仅逼近最优。' % shortage)
    else:
        lines.append('缺口 0，浪费 %d 空闲实例。' % waste)

    # 命令序列：MIG 卡取低卡号（0..F+E-1），整卡留给高卡号；可按现场
    # 现状调整卡号，命令结构不变。
    lines.append('')
    lines.append('ppu-mig-ctl 执行序列（MIG 卡取低卡号，可按现场现状改）：')
    mig_cards = list(range(F + E))
    if mig_cards:
        lines.append('  ./ppu-mig-ctl.sh drain %s' % ' '.join(str(c) for c in mig_cards))
        for c in range(F):
            lines.append('  ./ppu-mig-ctl.sh enable %d 4g48gb,4g48gb' % c)
        for c in range(F, F + E):
            lines.append('  ./ppu-mig-ctl.sh enable %d 8g96gb' % c)
        lines.append('  ./ppu-mig-ctl.sh verify')
        lines.append('  ./ppu-mig-ctl.sh restore')
    else:
        lines.append('  （无需 MIG：全部保持整卡）')
    return '\n'.join(lines)


def self_test():
    # 现状场景：14 整卡 + 4×28u → W=14, F=2 精确命中。
    plan, key = solve({'ppu': 14, 'ppu-28u.4g48gb': 4}, 16)
    assert plan == (14, 2, 0) and key[0] == 0 and key[1] == 0, plan
    # 28u 聚集：12×28u → F=6（每卡满 2），不是 F=12 碎片。
    plan, _ = solve({'ppu-28u.4g48gb': 12}, 16)
    assert plan[1] == 6 and plan[0] == 10, plan
    # 保留整卡：需求 10 整卡 + 2×64u 用 12 卡，剩 4 卡补整卡
    # （-W 轴）→ W=14, E=2，浪费 4 空闲整卡而非切成 MIG。
    plan, key = solve({'ppu': 10, 'ppu-64u.8g96gb': 2}, 16)
    assert plan == (14, 0, 2) and key[1] == 4, (plan, key)
    # 过量需求：40×28u 最多 32 → 缺 8，提示而非崩溃。
    plan, key = solve({'ppu-28u.4g48gb': 40}, 16)
    assert key[0] == 8 and plan == (0, 16, 0), (plan, key)
    # 混合：4 整卡 + 10×28u + 3×64u → F=5, E=3，剩 8 卡补整卡。
    plan, key = solve({'ppu': 4, 'ppu-28u.4g48gb': 10, 'ppu-64u.8g96gb': 3}, 16)
    assert plan == (8, 5, 3) and key == (0, 4, -8, -5), (plan, key)
    d = parse_demand('ppu=4,ppu-28u.4g48gb=10,ppu-64u.8g96gb=3')
    assert d == {'ppu': 4, 'ppu-28u.4g48gb': 10, 'ppu-64u.8g96gb': 3}
    try:
        parse_demand('bogus=1')
        raise SystemExit('self-test: unknown spec not rejected')
    except ValueError:
        pass
    # 变更集：现状 ppu0/ppu1 已 2×28u，目标 12 整卡 + 8×28u →
    # 复用 [0,1]，新增 2 张整卡（低卡号），不改已有 MIG 卡。
    diff = plan_changes((12, 4, 0), {0, 1}, set(), set(range(2, 16)))
    assert diff == ([2, 3], [], [], []), diff
    # 无变更：目标与现状一致。
    diff = plan_changes((14, 2, 0), {0, 1}, set(), set(range(2, 16)))
    assert diff == ([], [], [], []), diff
    # 缩减：现状 4 张 4g48gb（0-3）+ 1 张 8g96gb（5），目标全整卡 →
    # 全部回收（4g48gb 高卡号先收）。
    diff = plan_changes((16, 0, 0), {0, 1, 2, 3}, {5}, set(range(6, 16)) | {4})
    assert diff == ([], [], [3, 2, 1, 0], [5]), diff
    # 转换：现状 2 张 4g48gb + 1 张 8g96gb + 1 整卡（4 卡节点），目标
    # 全部 4g48gb → 回收的 8g96gb 卡并入候选池供新切分。
    diff = plan_changes((0, 4, 0), {0, 1}, {2}, {3})
    assert diff == ([2, 3], [], [], [2]), diff
    print('self-test OK')


def read_current(node):
    """kubectl 读节点布局注解，解析现状卡分组。

    返回 (updatedAt, m4_cards, m8_cards, whole_cards)。jsonpath 用
    escaped-dot 写法（quoted-key 在 kubectl v1.28 返回空，演练实锤）。
    """
    jp = '{.metadata.annotations.alibabacloud\\.com/ppu-mig-layout}'
    raw = subprocess.check_output(
        ['kubectl', 'get', 'node', node, '-o', 'jsonpath=' + jp],
        stderr=subprocess.STDOUT).decode()
    anno = json.loads(raw)
    m4, m8, whole = set(), set(), set()
    for d in anno['devices']:
        spec, card = d['spec'], d['card']
        if spec == 'ppu':
            whole.add(card)
        elif spec == 'ppu-28u.4g48gb':
            m4.add(card)
        elif spec == 'ppu-64u.8g96gb':
            m8.add(card)
    return anno['updatedAt'], m4, m8, whole


def plan_changes(plan, m4_now, m8_now, whole_now):
    """目标 (W, F, E) 对现状分组求最小变更集。

    复用已有同档位 MIG 卡（保留低卡号）；缩减回收高卡号；新增从
    整卡池选（低卡号优先），回收释放的卡并入候选池（支持跨档位
    转换，如 8g96gb 卡转 4g48gb）。返回 (add4, add8, del4, del8)。
    """
    W, F, E = plan
    keep4 = m4_now if F >= len(m4_now) else set(sorted(m4_now)[:F])
    keep8 = m8_now if E >= len(m8_now) else set(sorted(m8_now)[:E])
    del4 = sorted(m4_now - keep4, reverse=True)
    del8 = sorted(m8_now - keep8, reverse=True)
    pool = sorted(whole_now | set(del4) | set(del8))
    need4 = max(0, F - len(keep4))
    need8 = max(0, E - len(keep8))
    add4 = pool[:need4]
    add8 = pool[need4:need4 + need8]
    return add4, add8, del4, del8


def render_diff(anno_updated, m4_now, m8_now, whole_now, plan, cards):
    W, F, E = plan
    add4, add8, del4, del8 = plan_changes(plan, m4_now, m8_now, whole_now)
    lines = []
    lines.append('现状（注解 %s）: 整卡 %d 张 %s + 2x4g48gb %s + 8g96gb %s' % (
        anno_updated, len(whole_now), sorted(whole_now), sorted(m4_now), sorted(m8_now)))
    lines.append('目标: 整卡 %d + 2x4g48gb %d 卡 + 8g96gb %d 卡（共 %d 卡）' % (W, F, E, cards))
    changed = bool(add4 or add8 or del4 or del8)
    if not changed:
        lines.append('变更集: 无（现状已满足目标布局）')
        return '\n'.join(lines)
    lines.append('变更集（保持不动: 4g48gb %s / 8g96gb %s）：' % (
        sorted(set(m4_now) - set(del4)), sorted(set(m8_now) - set(del8))))
    if del4 or del8:
        lines.append('  # 回收（先收再切，释放的卡可复用）')
        if del4:
            lines.append('  ./ppu-mig-ctl.sh drain %s' % ' '.join(map(str, del4)))
            for c in del4:
                lines.append('  ./ppu-mig-ctl.sh disable %d' % c)
        if del8:
            lines.append('  ./ppu-mig-ctl.sh drain %s' % ' '.join(map(str, del8)))
            for c in del8:
                lines.append('  ./ppu-mig-ctl.sh disable %d' % c)
        lines.append('  ./ppu-mig-ctl.sh verify')
        lines.append('  ./ppu-mig-ctl.sh restore')
    if add4 or add8:
        lines.append('  # 新切分')
        lines.append('  ./ppu-mig-ctl.sh drain %s' % ' '.join(map(str, add4 + add8)))
        for c in add4:
            lines.append('  ./ppu-mig-ctl.sh enable %d 4g48gb,4g48gb' % c)
        for c in add8:
            lines.append('  ./ppu-mig-ctl.sh enable %d 8g96gb' % c)
        lines.append('  ./ppu-mig-ctl.sh verify')
        lines.append('  ./ppu-mig-ctl.sh restore')
    return '\n'.join(lines)


def main():
    ap = argparse.ArgumentParser(description='810E PPU MIG 静态布局规划器（B 层）')
    ap.add_argument('--demand', help='需求向量，如 "ppu=4,ppu-28u.4g48gb=6"')
    ap.add_argument('--demand-file', help='从文件读需求（同 --demand 格式，# 注释行忽略）')
    ap.add_argument('--current', metavar='NODE', help='读节点 %s 注解解析现状，输出最小变更集（kubectl 须可用）' % '布局')
    ap.add_argument('--cards', type=int, default=16, help='节点卡数（默认 16）')
    ap.add_argument('--demo', action='store_true', help='内置场景演示')
    ap.add_argument('--self-test', action='store_true', help='内置断言自检')
    args = ap.parse_args()

    if args.self_test:
        self_test()
        return
    if args.demo:
        cases = [
            ('现状（14 整卡 + 4×28u 测试场）', 'ppu=14,ppu-28u.4g48gb=4'),
            ('推理为主（10 整卡 + 12×28u）', 'ppu=10,ppu-28u.4g48gb=12'),
            ('混合（4 整卡 + 10×28u + 3×64u；需求为下限，空闲产能自动补整卡）', 'ppu=4,ppu-28u.4g48gb=10,ppu-64u.8g96gb=3'),
            ('过量（40×28u，缺口提示）', 'ppu-28u.4g48gb=40'),
        ]
        for title, d in cases:
            print('=== %s ===' % title)
            print(render(parse_demand(d), args.cards, *solve(parse_demand(d), args.cards)))
            print()
        return

    if args.demand_file:
        text = ''
        with open(args.demand_file, encoding='utf-8') as f:
            for line in f:
                line = line.strip()
                if line and not line.startswith('#'):
                    text += line + ','
        text = text.strip(',')
    else:
        text = args.demand
    if not text:
        ap.error('需要 --demand 或 --demand-file（或 --demo/--self-test）')

    try:
        demand = parse_demand(text)
    except ValueError as e:
        print('ERROR: %s' % e, file=sys.stderr)
        sys.exit(2)
    plan, key = solve(demand, args.cards)

    if args.current:
        try:
            anno_updated, m4_now, m8_now, whole_now = read_current(args.current)
        except Exception as e:
            print('ERROR: 读节点 %s 布局注解失败: %s（export KUBECONFIG?）' % (args.current, e), file=sys.stderr)
            sys.exit(2)
        print(render_diff(anno_updated, m4_now, m8_now, whole_now, plan, args.cards))
        return

    print(render(demand, args.cards, plan, key))


if __name__ == '__main__':
    main()
