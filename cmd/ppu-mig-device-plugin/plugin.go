package main

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"k8s.io/klog/v2"

	dpapi "k8s.io/kubelet/pkg/apis/deviceplugin/v1beta1"
)

// server 实现单个 MIG 资源规格的 device plugin server。
// 每个资源名（如 alibabacloud.com/ppu-28u.4g48gb）对应一个独立 socket。
type server struct {
	dpapi.UnimplementedDevicePluginServer

	resourceName string
	socketPath   string
	devDirPath   string

	mu        sync.RWMutex
	instances []MigComputeInstance
	updates   chan []*dpapi.Device

	listener net.Listener
	grpcSrv  *grpc.Server
	// stop 关闭后 server 退出。
	stop chan struct{}
	// done 在 server 完全退出后关闭。
	done chan struct{}
}

func newServer(resourceName, devDirPath string, instances []MigComputeInstance) *server {
	socketName := strings.ReplaceAll(resourceName, "/", "-") + ".sock"
	return &server{
		resourceName: resourceName,
		socketPath:   filepath.Join(devDirPath, socketName),
		devDirPath:   devDirPath,
		instances:    instances,
		updates:      make(chan []*dpapi.Device, 4),
		stop:         make(chan struct{}),
		done:         make(chan struct{}),
	}
}

func (s *server) devicesLocked() []*dpapi.Device {
	devs := make([]*dpapi.Device, 0, len(s.instances))
	for _, inst := range s.instances {
		devs = append(devs, &dpapi.Device{
			ID:     inst.DeviceID(),
			Health: dpapi.Healthy,
		})
	}
	return devs
}

// Update 刷新实例清单并推送给 ListAndWatch 订阅者。
func (s *server) Update(instances []MigComputeInstance) {
	s.mu.Lock()
	s.instances = instances
	devs := s.devicesLocked()
	s.mu.Unlock()
	select {
	case s.updates <- devs:
	default:
		klog.Warningf("update channel full for %s, dropping update", s.resourceName)
	}
}

// Serve 启动 gRPC server 并注册到 kubelet。返回后 server 已在服务。
func (s *server) Serve(ctx context.Context) error {
	_ = os.Remove(s.socketPath)
	listener, err := net.Listen("unix", s.socketPath)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.socketPath, err)
	}
	s.listener = listener
	s.grpcSrv = grpc.NewServer()
	dpapi.RegisterDevicePluginServer(s.grpcSrv, s)

	go func() {
		defer close(s.done)
		<-s.stop
		s.grpcSrv.Stop()
	}()

	go func() {
		if err := s.grpcSrv.Serve(listener); err != nil {
			klog.Errorf("grpc serve %s: %v", s.resourceName, err)
		}
	}()

	if err := s.registerWithKubelet(ctx); err != nil {
		s.grpcSrv.Stop()
		return fmt.Errorf("register %s: %w", s.resourceName, err)
	}
	klog.Infof("serving %s on %s (%d devices)", s.resourceName, s.socketPath, len(s.instances))
	return nil
}

func (s *server) registerWithKubelet(ctx context.Context) error {
	kubeletSocket := "unix://" + filepath.Join(s.devDirPath, "kubelet.sock")
	conn, err := grpc.NewClient(kubeletSocket, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("dial kubelet: %w", err)
	}
	defer conn.Close()
	client := dpapi.NewRegistrationClient(conn)
	req := &dpapi.RegisterRequest{
		Version:     dpapi.Version,
		Endpoint:    filepath.Base(s.socketPath),
		ResourceName: s.resourceName,
	}
	regCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err := client.Register(regCtx, req); err != nil {
		return fmt.Errorf("kubelet register rpc: %w", err)
	}
	return nil
}

// Stop 关闭 server 并清理 socket 文件。
func (s *server) Stop() {
	select {
	case <-s.stop:
		return
	default:
		close(s.stop)
	}
	<-s.done
	_ = os.Remove(s.socketPath)
}

// instanceCount 返回当前实例数。
func (s *server) instanceCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.instances)
}

// ListAndWatch 周期推送设备清单。
func (s *server) ListAndWatch(_ *dpapi.Empty, stream dpapi.DevicePlugin_ListAndWatchServer) error {
	s.mu.RLock()
	devs := s.devicesLocked()
	s.mu.RUnlock()
	if err := stream.Send(&dpapi.ListAndWatchResponse{Devices: devs}); err != nil {
		return err
	}
	for {
		select {
		case devs := <-s.updates:
			if err := stream.Send(&dpapi.ListAndWatchResponse{Devices: devs}); err != nil {
				return err
			}
		case <-s.stop:
			return nil
		case <-stream.Context().Done():
			return nil
		}
	}
}

// Allocate 返回 env 与挂载：整卡设备节点 + MIG 实例标识。
// HAMi 场景下 HAMi 亦会 patch pod 挂载，重复挂载同一设备无害。
func (s *server) Allocate(ctx context.Context, req *dpapi.AllocateRequest) (*dpapi.AllocateResponse, error) {
	resp := &dpapi.AllocateResponse{}
	for _, cr := range req.ContainerRequests {
		car := &dpapi.ContainerAllocateResponse{
			Envs:   map[string]string{},
			Mounts: []*dpapi.Mount{},
		}
		for _, id := range cr.DevicesIds {
			inst, ok := s.findInstance(id)
			if !ok {
				return nil, fmt.Errorf("unknown device %q on %s", id, s.resourceName)
			}
			car.Envs["PPU_MIG_VISIBLE_DEVICES"] = inst.EnvValue()
			car.Envs[fmt.Sprintf("PPU_MIG_GI_%s", id)] = strconv.Itoa(inst.GIID)
			car.Envs[fmt.Sprintf("PPU_MIG_CI_%s", id)] = strconv.Itoa(inst.CIID)
			car.Mounts = append(car.Mounts,
				&dpapi.Mount{
					HostPath:      fmt.Sprintf("/dev/alixpu_ppu%d", inst.PPU),
					ContainerPath: fmt.Sprintf("/dev/alixpu_ppu%d", inst.PPU),
				},
				&dpapi.Mount{
					HostPath:      "/dev/alixpu",
					ContainerPath: "/dev/alixpu",
				},
				&dpapi.Mount{
					HostPath:      "/dev/alixpu_ctl",
					ContainerPath: "/dev/alixpu_ctl",
				},
			)
		}
		resp.ContainerResponses = append(resp.ContainerResponses, car)
	}
	return resp, nil
}

func (s *server) findInstance(id string) (MigComputeInstance, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, inst := range s.instances {
		if inst.DeviceID() == id {
			return inst, true
		}
	}
	return MigComputeInstance{}, false
}

// GetDevicePluginOptions 声明无需 PreStartContainer。
func (s *server) GetDevicePluginOptions(_ context.Context, _ *dpapi.Empty) (*dpapi.DevicePluginOptions, error) {
	return &dpapi.DevicePluginOptions{}, nil
}

// PreStartContainer 无操作。
func (s *server) PreStartContainer(_ context.Context, _ *dpapi.PreStartContainerRequest) (*dpapi.PreStartContainerResponse, error) {
	return &dpapi.PreStartContainerResponse{}, nil
}

// GetPreferredAllocation 全选请求的设备 ID（无拓扑偏好）。
func (s *server) GetPreferredAllocation(_ context.Context, req *dpapi.PreferredAllocationRequest) (*dpapi.PreferredAllocationResponse, error) {
	resp := &dpapi.PreferredAllocationResponse{}
	for _, cr := range req.ContainerRequests {
		resp.ContainerResponses = append(resp.ContainerResponses, &dpapi.ContainerPreferredAllocationResponse{
			DeviceIDs: cr.MustIncludeDeviceIDs,
		})
	}
	return resp, nil
}
