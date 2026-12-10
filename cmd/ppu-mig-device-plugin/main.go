package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"k8s.io/klog/v2"

	dpapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// manager 周期枚举 MIG 实例，为每种出现的资源规格维护一个 device plugin server。
type manager struct {
	enumerator *Enumerator
	prefix     string
	devDirPath string
	interval   time.Duration

	servers map[string]*server
}

func (m *manager) run(ctx context.Context) {
	ticker := time.NewTicker(m.interval)
	defer ticker.Stop()
	m.reconcile(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			m.reconcile(ctx)
		}
	}
}

// reconcile 枚举实例并为每种资源规格创建/更新 server。
// 枚举失败时保留上次清单，避免 ppu-smi 抖动导致资源清零。
func (m *manager) reconcile(ctx context.Context) {
	instances, err := m.enumerator.ListComputeInstances(ctx)
	if err != nil {
		klog.Errorf("enumerate: %v, keeping %d known instance(s)", err, m.totalInstances())
		return
	}
	if len(instances) == 0 && len(m.servers) > 0 {
		klog.Warning("no MIG compute instances found; zeroing known resources")
	}
	byResource := map[string][]MigComputeInstance{}
	for _, inst := range instances {
		byResource[inst.ResourceName(m.prefix)] = append(byResource[inst.ResourceName(m.prefix)], inst)
	}
	for resName, insts := range byResource {
		if srv, ok := m.servers[resName]; ok {
			srv.Update(insts)
			continue
		}
		srv := newServer(resName, m.devDirPath, insts)
		if err := srv.Serve(ctx); err != nil {
			klog.Errorf("serve %s: %v", resName, err)
			srv.Stop()
			continue
		}
		m.servers[resName] = srv
	}
	for resName, srv := range m.servers {
		if _, ok := byResource[resName]; !ok {
			klog.Infof("resource %s no longer present, zeroing", resName)
			srv.Update(nil)
		}
	}
}

func (m *manager) totalInstances() int {
	total := 0
	for _, srv := range m.servers {
		total += srv.instanceCount()
	}
	return total
}

func (m *manager) shutdown() {
	for name, srv := range m.servers {
		klog.Infof("stopping %s", name)
		srv.Stop()
		delete(m.servers, name)
	}
}

func main() {
	klog.InitFlags(nil)
	ppuSmiPath := flag.String("ppu-smi", "/usr/bin/ppu-smi", "ppu-smi 路径")
	devDir := flag.String("device-plugin-dir", dpapi.DevicePluginPath, "kubelet device plugin socket 目录")
	prefix := flag.String("resource-prefix", "alibabacloud.com/", "extended resource 前缀")
	interval := flag.Duration("enumerate-interval", 30*time.Second, "枚举间隔")
	flag.Parse()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	go func() {
		sig := <-sigCh
		klog.Infof("received %s, shutting down", sig)
		cancel()
	}()

	m := &manager{
		enumerator: &Enumerator{PPUSmiPath: *ppuSmiPath},
		prefix:     *prefix,
		devDirPath: *devDir,
		interval:   *interval,
		servers:    map[string]*server{},
	}
	if _, err := os.Stat(*devDir); err != nil {
		fmt.Fprintf(os.Stderr, "device plugin dir %s not accessible: %v\n", *devDir, err)
		os.Exit(1)
	}
	klog.Infof("ppu-mig-device-plugin starting: ppu-smi=%s interval=%s prefix=%s", *ppuSmiPath, *interval, *prefix)
	m.run(ctx)
	m.shutdown()
	klog.Info("stopped")
}
