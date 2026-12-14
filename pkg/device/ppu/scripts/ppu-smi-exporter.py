#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""ppu-smi-exporter: 810E ZW810E PPU Prometheus exporter（ppu-smi 数据源版）.

背景：官方 ack-ppu-exporter（ppu-v4.5.3，M890P 面向）在 810E 不可用：
  - 需要 PPU DCGM 4.x（libdcgm.so.4），810E 出厂为 gpu-manager 3.0.25（.so.3）
  - 镜像自带 NVIDIA DCGM 3.0.41 shim 无效（exporter 在 dlopen 前置失败）
本 exporter 直接轮询 ppu-smi v1.22（810E 官方接口），零外部依赖。

数据面（实测 2026-12-14，driver 2.1.1-rbd / HGGC 13.0 / ppu-smi 1.22）：
  整卡：temperature.gpu / power.draw / utilization.gpu / memory.*（CSV query）
  MIG：-L（实例 UUID/profile/Device 序号）+ mig -lgi / -lci（GI/CI 结构）
  限制：MIG 卡整卡 utilization=N/A（per-GI util 驱动不暴露）；进程级可用
       pmon 降级判定实例忙闲（画像场景"有无负载"比精确 util 更关键）。

指标（Prometheus 文本，/metrics）：
  ppu_up                                   exporter 自身采集健康
  ppu_card_count                           810E=16
  ppu_driver_info{driver,hggc,sdk}         build_info 风格
  ppu_card_info{index,uuid,name,mig_mode}  1
  ppu_card_temperature_celsius{...}
  ppu_card_power_watts{...}
  ppu_card_utilization_percent{...}        MIG 卡不输出（N/A）
  ppu_card_memory_used_mib{...} / ppu_card_memory_total_mib{...}
  ppu_card_ecc_uncorrected{...}            字段可用时输出
  ppu_mig_instance_count{index}            卡内 MIG 实例数
  ppu_mig_instance_info{card,gi,ci,profile,uuid,device}  1
用法：
  ppu-smi-exporter.py [--port 9402] [--ttl 15] [--ppu-smi /opt/pg1/ppu-smi/bin/ppu-smi]
  curl localhost:9402/metrics
部署：systemd ppu-smi-exporter.service（见同目录 unit 模板）。
"""
import argparse
import csv
import io
import re
import subprocess
import sys
import threading
import time
import socketserver
from http.server import BaseHTTPRequestHandler, HTTPServer

try:
    from http.server import ThreadingHTTPServer  # py>=3.7
except ImportError:  # 810E 系统 python3.6 无此类
    class ThreadingHTTPServer(socketserver.ThreadingMixIn, HTTPServer):
        """py3.6 fallback：threaded HTTP server。"""
        daemon_threads = True

DEFAULT_PPU_SMI = "/opt/pg1/ppu-smi/bin/ppu-smi"
CARD_FIELDS = [
    "index", "name", "uuid", "temperature.gpu", "power.draw",
    "utilization.gpu", "memory.total", "memory.used",
]


def log(msg):
    sys.stderr.write("ppu-smi-exporter: %s\n" % msg)
    sys.stderr.flush()


def run_smi(ppu_smi, args, timeout=20):
    """跑 ppu-smi 子命令，返回 (rc, stdout)。失败返回 (rc, '')。"""
    try:
        p = subprocess.run([ppu_smi] + args,
                           stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                           universal_newlines=True, timeout=timeout)
        return p.returncode, p.stdout or ""
    except Exception as exc:  # noqa: BLE001
        log("ppu-smi %s failed: %s" % (args, exc))
        return 1, ""


def parse_cards(ppu_smi):
    """--query-ppu CSV → 卡列表（dict）。[N/A] 值原样保留由调用方处理。"""
    rc, out = run_smi(ppu_smi, [
        "--query-ppu=" + ",".join(CARD_FIELDS),
        "--format=csv,noheader,nounits",
    ])
    if rc != 0:
        return []
    cards = []
    for row in csv.reader(io.StringIO(out)):
        if len(row) != len(CARD_FIELDS):
            continue
        cards.append(dict(zip(CARD_FIELDS, [c.strip() for c in row])))
    return cards


def parse_mig_structure(ppu_smi):
    """-L → {卡index: [MIG 实例行 dict]}。

    -L 输出（实测）：
      PPU 0: PPU-ZW810E (UUID: GPU-xxx)
          MIG 28u.4g48gb, Device 0 (UUID: MIG-xxx)
    """
    rc, out = run_smi(ppu_smi, ["-L"])
    if rc != 0:
        return {}
    migs = {}
    cur = None
    for line in out.splitlines():
        m = re.match(r"\s*PPU\s+(\d+):\s+(\S+)\s+\(UUID:\s+(GPU-[0-9a-f-]+)\)", line)
        if m:
            cur = int(m.group(1))
            migs.setdefault(cur, [])
            continue
        m = re.match(r"\s*MIG\s+(\S+),\s+Device\s+(\d+)\s+\(UUID:\s+(MIG-[0-9a-f-]+)\)", line)
        if m and cur is not None:
            migs[cur].append({
                "profile": m.group(1), "device": m.group(2), "uuid": m.group(3),
            })
    return migs


def parse_driver_info(ppu_smi):
    """-q header 抓 driver/hggc/sdk 版本。

    注意：无参 summary 的 header 在 clean env（systemd）下 HGGC 显示
    N/A（810E 实锤），故用 -q header（稳定源，实测恒定）。
    """
    rc, out = run_smi(ppu_smi, ["-q", "-i", "0"])
    if rc != 0:
        return {}
    info = {}
    m = re.search(r"Driver Version\s*:\s*(\S+)", out)
    if m:
        info["driver"] = m.group(1)
    m = re.search(r"HGGC Version\s*:\s*(\S+)", out)
    if m:
        info["hggc"] = m.group(1)
    m = re.search(r"SDK Version\s*:\s*(\S+)", out)
    if m:
        info["sdk"] = m.group(1)
    return info


def num(value):
    """'[N/A]'/'N/A'/'--' → None；其余 float。"""
    v = (value or "").strip().strip("[]")
    if v in ("N/A", "", "--", "Not Found"):
        return None
    try:
        return float(v)
    except ValueError:
        return None


def render_metrics(cards, migs, driver, up):
    lines = []

    def emit(name, labels, value):
        label = ",".join("%s=\"%s\"" % (k, v) for k, v in sorted(labels.items()))
        lines.append("%s{%s} %s" % (name, label, value) if label else "%s %s" % (name, value))

    lines.append("# HELP ppu_up ppu-smi collection health (1=ok)")
    lines.append("# TYPE ppu_up gauge")
    lines.append("ppu_up %d" % (1 if up else 0))

    lines.append("# HELP ppu_card_count number of PPUs attached")
    lines.append("# TYPE ppu_card_count gauge")
    lines.append("ppu_card_count %d" % len(cards))

    if driver:
        lines.append("# HELP ppu_driver_info driver/hggc build info")
        lines.append("# TYPE ppu_driver_info gauge")
        emit("ppu_driver_info", driver, 1)

    lines.append("# HELP ppu_card_temperature_celsius card temperature (C)")
    lines.append("# TYPE ppu_card_temperature_celsius gauge")
    lines.append("# HELP ppu_card_power_watts card power draw (W)")
    lines.append("# TYPE ppu_card_power_watts gauge")
    lines.append("# HELP ppu_card_utilization_percent card utilization (0-100); MIG-enabled cards report N/A and are omitted")
    lines.append("# TYPE ppu_card_utilization_percent gauge")
    lines.append("# HELP ppu_card_memory_used_mib memory used (MiB)")
    lines.append("# TYPE ppu_card_memory_used_mib gauge")
    lines.append("# HELP ppu_card_memory_total_mib memory total (MiB)")
    lines.append("# TYPE ppu_card_memory_total_mib gauge")

    for c in cards:
        base = {"index": c["index"], "uuid": c["uuid"], "name": c["name"]}
        mig_on = "1" if migs.get(int(float(c["index"]))) else "0"
        emit("ppu_card_info", dict(base, mig_mode=mig_on), 1)
        t = num(c["temperature.gpu"])
        if t is not None:
            emit("ppu_card_temperature_celsius", base, t)
        p = num(c["power.draw"])
        if p is not None:
            emit("ppu_card_power_watts", base, p)
        u = num(c["utilization.gpu"])
        if u is not None:
            emit("ppu_card_utilization_percent", base, u)
        mu = num(c["memory.used"])
        if mu is not None:
            emit("ppu_card_memory_used_mib", base, mu)
        mt = num(c["memory.total"])
        if mt is not None:
            emit("ppu_card_memory_total_mib", base, mt)

    lines.append("# HELP ppu_mig_instance_count MIG instances on card")
    lines.append("# TYPE ppu_mig_instance_count gauge")
    for idx, insts in sorted(migs.items()):
        if insts:
            emit("ppu_mig_instance_count", {"index": str(idx)}, len(insts))
    lines.append("# HELP ppu_mig_instance_info MIG instance (card,gi,ci,profile,uuid,device)")
    lines.append("# TYPE ppu_mig_instance_info gauge")
    for idx, insts in sorted(migs.items()):
        for inst in insts:
            emit("ppu_mig_instance_info", {
                "card": str(idx), "profile": inst["profile"],
                "uuid": inst["uuid"], "device": inst["device"],
            }, 1)
    return "\n".join(lines) + "\n"


class Collector:
    """TTL 缓存采集：scrape 高频时复用上次结果。"""

    def __init__(self, ppu_smi, ttl):
        self.ppu_smi = ppu_smi
        self.ttl = ttl
        self.lock = threading.Lock()
        self.expiry = 0
        self.body = ""
        self.up = False

    def snapshot(self, force=False):
        with self.lock:
            now = time.time()
            if force or now >= self.expiry:
                cards = parse_cards(self.ppu_smi)
                up = bool(cards)
                migs = parse_mig_structure(self.ppu_smi) if up else {}
                driver = parse_driver_info(self.ppu_smi) if up else {}
                self.body = render_metrics(cards, migs, driver, up)
                self.up = up
                self.expiry = now + self.ttl
                log("collected: cards=%d mig_cards=%d up=%s"
                    % (len(cards), sum(1 for v in migs.values() if v), up))
            return self.body


def make_handler(collector):
    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            if self.path == "/metrics":
                body = collector.snapshot().encode("utf-8")
                self.send_response(200)
                self.send_header("Content-Type",
                                 "text/plain; version=0.0.4; charset=utf-8")
                self.send_header("Content-Length", str(len(body)))
                self.end_headers()
                self.wfile.write(body)
            elif self.path == "/healthz":
                body = b"ok\n" if collector.up else b"degraded\n"
                self.send_response(200 if collector.up else 503)
                self.send_header("Content-Type", "text/plain")
                self.end_headers()
                self.wfile.write(body)
            else:
                self.send_response(404)
                self.end_headers()

        def log_message(self, fmt, *args):  # 静默访问日志
            pass

    return Handler


def main():
    ap = argparse.ArgumentParser(description="810E PPU Prometheus exporter (ppu-smi source)")
    ap.add_argument("--port", type=int, default=9402)
    ap.add_argument("--ttl", type=int, default=15,
                    help="collection cache TTL seconds (default 15, ARMS default)")
    ap.add_argument("--ppu-smi", default=DEFAULT_PPU_SMI)
    args = ap.parse_args()

    collector = Collector(args.ppu_smi, args.ttl)
    collector.snapshot(force=True)  # 启动即验证采集

    server = ThreadingHTTPServer(("0.0.0.0", args.port), make_handler(collector))
    log("listening on :%d (ttl=%ds ppu-smi=%s)" % (args.port, args.ttl, args.ppu_smi))
    try:
        server.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
