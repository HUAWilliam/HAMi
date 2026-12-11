/*
Copyright 2026 The HAMi Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package scheduler

import (
	"fmt"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Project-HAMi/HAMi/pkg/device"
	"github.com/Project-HAMi/HAMi/pkg/device/common"
	"github.com/Project-HAMi/HAMi/pkg/device/ppu"
	"github.com/Project-HAMi/HAMi/pkg/scheduler/policy"
	"github.com/Project-HAMi/HAMi/pkg/util"
)

const (
	ppuTestMIGSpec     = "ppu-1u.2g24gb"
	ppuTestMIGResource = "alibabacloud.com/ppu-1u.2g24gb"
)

func registerPPUBackend(t *testing.T) {
	t.Helper()
	dev, err := ppu.InitPPUDevice(ppu.PPUConfig{
		ResourceCountName: "alibabacloud.com/ppu",
		MIGResourcePrefix: "alibabacloud.com/ppu-",
	})
	assert.NilError(t, err)
	device.DevicesMap[dev.CommonWord()] = dev
}

// ppuMigNode builds one node whose PPU MIG devices carry the per-instance
// card identity the layout annotation would provide. usedPerInstance seeds
// the pre-existing occupancy of each instance.
func ppuMigNode(usedPerInstance ...int64) *map[string]*NodeUsage {
	node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "node1"}}
	lists := make([]*policy.DeviceListsScore, 0, len(usedPerInstance))
	for i, used := range usedPerInstance {
		lists = append(lists, &policy.DeviceListsScore{
			Device: &device.DeviceUsage{
				ID:           fmt.Sprintf("mig-%d", i),
				Index:        uint(i),
				Type:         ppuTestMIGSpec,
				Count:        1,
				Used:         used,
				Health:       true,
				DeviceVendor: ppu.PPUCommonWord,
				CustomInfo:   map[string]any{ppu.CustomInfoCard: i},
			},
		})
	}
	return &map[string]*NodeUsage{
		"node1": {
			Node:     node,
			NodeInfo: &device.NodeInfo{ID: node.Name, Node: node},
			Devices: policy.DeviceUsageList{
				Policy:      util.GPUSchedulerPolicyBinpack.String(),
				DeviceLists: lists,
			},
		},
	}
}

func ppuMigContainer(name string, count int64) corev1.Container {
	return corev1.Container{
		Name: name,
		Resources: corev1.ResourceRequirements{
			Limits: corev1.ResourceList{
				ppuTestMIGResource: resource.MustParse(fmt.Sprintf("%d", count)),
			},
		},
	}
}

func ppuMigRequest(nums int64) map[string]device.ContainerDeviceRequest {
	return map[string]device.ContainerDeviceRequest{
		ppu.PPUDevice: {Nums: nums, Type: ppu.PPUDevice},
	}
}

func ppuMigPod(inits, apps []corev1.Container) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: "ppu-init-accounting", Namespace: "default"},
		Spec:       corev1.PodSpec{InitContainers: inits, Containers: apps},
	}
}

func runPPUCalcScore(t *testing.T, nodes *map[string]*NodeUsage, pod *corev1.Pod, reqs device.PodDeviceRequests) (*policy.NodeScoreList, map[string]string) {
	t.Helper()
	failedNodes := map[string]string{}
	got, err := (&Scheduler{}).calcScoreWithOptions(nodes, reqs, pod, failedNodes, false, false)
	assert.NilError(t, err)
	return got, failedNodes
}

func deviceUsed(nodes *map[string]*NodeUsage, id string) int64 {
	for _, dl := range (*nodes)["node1"].Devices.DeviceLists {
		if dl.Device.ID == id {
			return dl.Device.Used
		}
	}
	return -1
}

// Test_calcScore_PPUInitContainerAccounting pins the init/sidecar accounting
// contract of the official init-container and sidecar-container designs onto
// the PPU MIG backend: an ordinary init container allocates on a private node
// copy and only its peak reaches steady state, while a sidecar allocates on
// the shared copy and keeps holding its instance beside the app containers.
func Test_calcScore_PPUInitContainerAccounting(t *testing.T) {
	always := corev1.ContainerRestartPolicyAlways
	registerPPUBackend(t)

	t.Run("init peak replaces the init plus app sum", func(t *testing.T) {
		// Two idle instances; init asks for two and the app for one. Sum
		// accounting would demand three instances and reject the pod, the
		// peak needs only two.
		nodes := ppuMigNode(0, 0)
		pod := ppuMigPod(
			[]corev1.Container{ppuMigContainer("warmup", 2)},
			[]corev1.Container{ppuMigContainer("main", 1)},
		)

		got, failed := runPPUCalcScore(t, nodes, pod, device.PodDeviceRequests{ppuMigRequest(2), ppuMigRequest(1)})
		assert.Equal(t, len(failed), 0)
		assert.Equal(t, len(got.NodeList), 1)

		rows := got.NodeList[0].Devices[ppu.PPUDevice]
		assert.Equal(t, len(rows), 2, "init row plus app row")
		assert.Equal(t, len(rows[0]), 2, "init holds both instances")
		assert.Equal(t, rows[0][0].UUID, "mig-1")
		assert.Equal(t, rows[0][1].UUID, "mig-0")
		assert.Equal(t, len(rows[1]), 1, "app holds one instance")
		assert.Equal(t, rows[1][0].UUID, "mig-1")

		assert.Equal(t, deviceUsed(nodes, "mig-0"), int64(1))
		assert.Equal(t, deviceUsed(nodes, "mig-1"), int64(1))
	})

	t.Run("init allocation on its private copy does not block the app", func(t *testing.T) {
		// One instance is already busy. The init container fits the
		// remaining instance on its own copy, and the app must still see
		// the same instance free on the shared copy.
		nodes := ppuMigNode(1, 0)
		pod := ppuMigPod(
			[]corev1.Container{ppuMigContainer("warmup", 1)},
			[]corev1.Container{ppuMigContainer("main", 1)},
		)

		got, failed := runPPUCalcScore(t, nodes, pod, device.PodDeviceRequests{ppuMigRequest(1), ppuMigRequest(1)})
		assert.Equal(t, len(failed), 0)
		assert.Equal(t, len(got.NodeList), 1)

		rows := got.NodeList[0].Devices[ppu.PPUDevice]
		assert.Equal(t, rows[0][0].UUID, "mig-1")
		assert.Equal(t, rows[1][0].UUID, "mig-1")

		assert.Equal(t, deviceUsed(nodes, "mig-0"), int64(1), "pre-existing occupancy")
		assert.Equal(t, deviceUsed(nodes, "mig-1"), int64(1), "init and app share the peak")
	})

	t.Run("sidecar holds its instance beside the app", func(t *testing.T) {
		// A sidecar runs for the whole pod lifetime, so it allocates on the
		// shared copy and the app must take the other instance.
		nodes := ppuMigNode(0, 0)
		sidecar := ppuMigContainer("sc", 1)
		sidecar.RestartPolicy = &always
		pod := ppuMigPod(
			[]corev1.Container{sidecar},
			[]corev1.Container{ppuMigContainer("main", 1)},
		)

		got, failed := runPPUCalcScore(t, nodes, pod, device.PodDeviceRequests{ppuMigRequest(1), ppuMigRequest(1)})
		assert.Equal(t, len(failed), 0)
		assert.Equal(t, len(got.NodeList), 1)

		rows := got.NodeList[0].Devices[ppu.PPUDevice]
		assert.Equal(t, len(rows), 2)
		assert.Equal(t, rows[0][0].UUID, "mig-1", "sidecar instance")
		assert.Equal(t, rows[1][0].UUID, "mig-0", "app takes the remaining instance")

		assert.Equal(t, deviceUsed(nodes, "mig-0"), int64(1))
		assert.Equal(t, deviceUsed(nodes, "mig-1"), int64(1))
	})

	t.Run("oversubscribed init is rejected", func(t *testing.T) {
		// Only one instance is idle; an init container asking for two must
		// fail on its private copy and reject the node.
		nodes := ppuMigNode(1, 0)
		pod := ppuMigPod(
			[]corev1.Container{ppuMigContainer("warmup", 2)},
			[]corev1.Container{ppuMigContainer("main", 1)},
		)

		got, failed := runPPUCalcScore(t, nodes, pod, device.PodDeviceRequests{ppuMigRequest(2), ppuMigRequest(1)})
		assert.Equal(t, len(got.NodeList), 0)
		assert.Equal(t, len(failed), 1)
		assert.Assert(t, strings.Contains(failed["node1"], common.AllocatedCardsInsufficientRequest))
	})

	t.Run("sidecar plus app beyond capacity is rejected", func(t *testing.T) {
		// A single instance cannot host both a sidecar and the app.
		nodes := ppuMigNode(0)
		sidecar := ppuMigContainer("sc", 1)
		sidecar.RestartPolicy = &always
		pod := ppuMigPod(
			[]corev1.Container{sidecar},
			[]corev1.Container{ppuMigContainer("main", 1)},
		)

		got, failed := runPPUCalcScore(t, nodes, pod, device.PodDeviceRequests{ppuMigRequest(1), ppuMigRequest(1)})
		assert.Equal(t, len(got.NodeList), 0)
		assert.Equal(t, len(failed), 1)
	})
}
