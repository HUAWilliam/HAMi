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

package ppu

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"gotest.tools/v3/assert"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/Project-HAMi/HAMi/pkg/device"
)

// allMIGSpecs is the official MIG spec list of ack-ppu-device-plugin
// v1.4.0 (M890P). Every entry must parse as a valid request and node resource.
var allMIGSpecs = []string{
	"ppu-1u.2g24gb",
	"ppu-12u.2g24gb",
	"ppu-16u.2g24gb",
	"ppu-4u.1g12gb",
	"ppu-8u.1g12gb",
	"ppu-1u.4g48gb",
	"ppu-2u.4g48gb",
	"ppu-3u.4g48gb",
	"ppu-4u.4g48gb",
	"ppu-8u.4g48gb",
	"ppu-16u.4g48gb",
	"ppu-24u.4g48gb",
	"ppu-32u.4g48gb",
	"ppu-64u.4g48gb",
}

const (
	testResourceCount = "alibabacloud.com/ppu"
	testMIGPrefix     = "alibabacloud.com/ppu-"
)

// migResourceName builds the full resource name of a MIG spec:
// ppu-1u.2g24gb -> alibabacloud.com/ppu-1u.2g24gb.
func migResourceName(spec string) corev1.ResourceName {
	return corev1.ResourceName(testMIGPrefix + strings.TrimPrefix(spec, "ppu-"))
}

func testConfig() PPUConfig {
	return PPUConfig{
		ResourceCountName: testResourceCount,
		MIGResourcePrefix: testMIGPrefix,
	}
}

func newTestDevices(t *testing.T) *PPUDevices {
	t.Helper()
	dev, err := InitPPUDevice(testConfig())
	assert.NilError(t, err)
	ppuDev, ok := dev.(*PPUDevices)
	assert.Assert(t, ok, "InitPPUDevice must return *PPUDevices")
	return ppuDev
}

func Test_InitPPUDevice(t *testing.T) {
	t.Run("unconfigured ppu block returns no device", func(t *testing.T) {
		dev, err := InitPPUDevice(PPUConfig{})
		assert.NilError(t, err)
		assert.Assert(t, dev == nil, "an unset ppu block must skip registration")
	})

	t.Run("empty resourceCountName is rejected", func(t *testing.T) {
		_, err := InitPPUDevice(PPUConfig{MIGResourcePrefix: testMIGPrefix})
		assert.ErrorContains(t, err, "resourceCountName")
	})

	t.Run("empty migResourcePrefix is rejected", func(t *testing.T) {
		_, err := InitPPUDevice(PPUConfig{ResourceCountName: testResourceCount})
		assert.ErrorContains(t, err, "migResourcePrefix")
	})

	t.Run("prefix must extend resourceCountName", func(t *testing.T) {
		_, err := InitPPUDevice(PPUConfig{
			ResourceCountName: testResourceCount,
			MIGResourcePrefix: "alibabacloud.com/xpu-",
		})
		assert.ErrorContains(t, err, "must start with")
	})

	t.Run("valid config returns devices", func(t *testing.T) {
		dev, err := InitPPUDevice(testConfig())
		assert.NilError(t, err)
		assert.Equal(t, dev.CommonWord(), PPUCommonWord)
		names := dev.GetResourceNames()
		assert.Equal(t, names.ResourceCountName, testResourceCount)
	})

	t.Run("annotation keys are registered lowercase", func(t *testing.T) {
		_, err := InitPPUDevice(testConfig())
		assert.NilError(t, err)
		assert.Equal(t, device.InRequestDevices[PPUCommonWord], PPUInRequestDevices)
		assert.Equal(t, device.SupportDevices[PPUCommonWord], PPUSupportDevices)
	})
}

func Test_MutateAdmission(t *testing.T) {
	dev := newTestDevices(t)

	container := func(limits corev1.ResourceList) *corev1.Container {
		return &corev1.Container{
			Name:       "main",
			Resources: corev1.ResourceRequirements{Limits: limits},
		}
	}

	pod := func(containers ...corev1.Container) *corev1.Pod {
		return &corev1.Pod{Spec: corev1.PodSpec{Containers: containers}}
	}

	singleCtr := container(corev1.ResourceList{testResourceCount: resource.MustParse("1")})

	tests := []struct {
		name    string
		ctr     *corev1.Container
		pod     *corev1.Pod
		want    bool
		wantErr bool
	}{
		{
			name: "no ppu resource",
			ctr: container(corev1.ResourceList{
				"nvidia.com/gpu": resource.MustParse("1"),
			}),
			pod:  pod(*singleCtr),
			want: false,
		},
		{
			name: "whole card",
			ctr:  singleCtr,
			pod:  pod(*singleCtr),
			want: true,
		},
		{
			name: "mig spec",
			ctr: container(corev1.ResourceList{
				testMIGPrefix + "1u.2g24gb": resource.MustParse("1"),
			}),
			pod: pod(*container(corev1.ResourceList{
				testMIGPrefix + "1u.2g24gb": resource.MustParse("1"),
			})),
			want: true,
		},
		{
			name: "explicit zero means no device",
			ctr: container(corev1.ResourceList{
				testResourceCount: resource.MustParse("0"),
			}),
			pod:  pod(),
			want: false,
		},
		{
			name: "negative count is rejected",
			ctr: container(corev1.ResourceList{
				testResourceCount: resource.MustParse("-1"),
			}),
			pod:     pod(),
			want:    false,
			wantErr: true,
		},
		{
			name: "mixed specs in one container are rejected",
			ctr: container(corev1.ResourceList{
				testResourceCount:                   resource.MustParse("1"),
				testMIGPrefix + "1u.2g24gb":         resource.MustParse("1"),
			}),
			pod:     pod(),
			want:    false,
			wantErr: true,
		},
		{
			name: "pod containers requesting different specs are rejected",
			ctr:  singleCtr,
			pod: pod(
				*singleCtr,
				*container(corev1.ResourceList{
					testMIGPrefix + "1u.2g24gb": resource.MustParse("1"),
				}),
			),
			want:    false,
			wantErr: true,
		},
		{
			name: "pod containers requesting the same spec pass",
			ctr: singleCtr,
			pod: pod(
				*singleCtr,
				*container(corev1.ResourceList{
					testResourceCount: resource.MustParse("2"),
				}),
			),
			want: true,
		},
		{
			name: "explicit zero containers do not join the spec check",
			ctr: singleCtr,
			pod: pod(
				*singleCtr,
				*container(corev1.ResourceList{
					testResourceCount: resource.MustParse("0"),
				}),
			),
			want: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			found, err := dev.MutateAdmission(test.ctr, test.pod)
			if test.wantErr {
				assert.Assert(t, err != nil, "expected an error")
				var invalid *device.ErrInvalidDeviceRequest
				assert.Assert(t, errors.As(err, &invalid), "expected ErrInvalidDeviceRequest, got %T", err)
			} else {
				assert.NilError(t, err)
			}
			assert.Equal(t, found, test.want)
		})
	}
}

func Test_GenerateResourceRequests(t *testing.T) {
	dev := newTestDevices(t)

	t.Run("every official MIG spec parses", func(t *testing.T) {
		for _, spec := range allMIGSpecs {
			ctr := &corev1.Container{
				Name: "main",
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{
						migResourceName(spec): resource.MustParse("1"),
					},
				},
			}
			result, err := dev.GenerateResourceRequests(ctr)
			assert.NilError(t, err, "spec %s", spec)
			assert.Equal(t, result.Nums, int64(1), "spec %s", spec)
			assert.Equal(t, result.Type, PPUDevice, "spec %s", spec)
		}
	})

	t.Run("whole card in limits", func(t *testing.T) {
		result, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{testResourceCount: resource.MustParse("2")},
			},
		})
		assert.NilError(t, err)
		assert.Equal(t, result.Nums, int64(2))
		assert.Equal(t, result.Type, PPUDevice)
	})

	t.Run("requests only", func(t *testing.T) {
		result, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					testMIGPrefix + "4u.4g48gb": resource.MustParse("1"),
				},
			},
		})
		assert.NilError(t, err)
		assert.Equal(t, result.Nums, int64(1))
		assert.Equal(t, result.Type, PPUDevice)
	})

	t.Run("limits win over requests", func(t *testing.T) {
		result, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits:   corev1.ResourceList{testResourceCount: resource.MustParse("3")},
				Requests: corev1.ResourceList{testResourceCount: resource.MustParse("1")},
			},
		})
		assert.NilError(t, err)
		assert.Equal(t, result.Nums, int64(3))
	})

	t.Run("no ppu resource is a zero request", func(t *testing.T) {
		result, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{"nvidia.com/gpu": resource.MustParse("1")},
			},
		})
		assert.NilError(t, err)
		assert.Equal(t, result.Nums, int64(0))
	})

	t.Run("explicit zero means no device", func(t *testing.T) {
		result, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{testResourceCount: resource.MustParse("0")},
			},
		})
		assert.NilError(t, err)
		assert.Equal(t, result.Nums, int64(0))
	})

	t.Run("zeroed spec next to a requested spec still resolves", func(t *testing.T) {
		result, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					testResourceCount:                   resource.MustParse("0"),
					testMIGPrefix + "1u.2g24gb":         resource.MustParse("1"),
				},
			},
		})
		assert.NilError(t, err)
		assert.Equal(t, result.Nums, int64(1))
	})

	t.Run("unrecognized specs stay with the native scheduler", func(t *testing.T) {
		for _, name := range []string{
			"alibabacloud.com/ppu-test",
			"alibabacloud.com/ppu-1u",
			"alibabacloud.com/ppu-x",
		} {
			result, err := dev.GenerateResourceRequests(&corev1.Container{
				Resources: corev1.ResourceRequirements{
					Limits: corev1.ResourceList{corev1.ResourceName(name): resource.MustParse("1")},
				},
			})
			assert.NilError(t, err, "resource %s", name)
			assert.Equal(t, result.Nums, int64(0), "resource %s", name)
		}
	})

	t.Run("negative count is rejected", func(t *testing.T) {
		_, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{testResourceCount: resource.MustParse("-1")},
			},
		})
		var invalid *device.ErrInvalidDeviceRequest
		assert.Assert(t, errors.As(err, &invalid), "expected ErrInvalidDeviceRequest, got %T", err)
	})

	t.Run("quantity too large for int64 is rejected", func(t *testing.T) {
		_, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{testResourceCount: resource.MustParse("16Ei")},
			},
		})
		var invalid *device.ErrInvalidDeviceRequest
		assert.Assert(t, errors.As(err, &invalid), "expected ErrInvalidDeviceRequest, got %T", err)
	})

	t.Run("mixed specs in one container are rejected", func(t *testing.T) {
		_, err := dev.GenerateResourceRequests(&corev1.Container{
			Resources: corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					testResourceCount:           resource.MustParse("1"),
					testMIGPrefix + "1u.2g24gb": resource.MustParse("1"),
				},
			},
		})
		var invalid *device.ErrInvalidDeviceRequest
		assert.Assert(t, errors.As(err, &invalid), "expected ErrInvalidDeviceRequest, got %T", err)
	})
}

func testNode(mutate func(*corev1.Node)) *corev1.Node {
	n := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{
			Name:        "node1",
			Labels:      map[string]string{PPUMemoryLabel: "98304MiB"},
			Annotations: map[string]string{},
		},
		Status: corev1.NodeStatus{Allocatable: corev1.ResourceList{}},
	}
	if mutate != nil {
		mutate(n)
	}
	return n
}

func Test_GetNodeDevices(t *testing.T) {
	dev := newTestDevices(t)

	t.Run("no ppu resources returns error", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable["nvidia.com/gpu"] = resource.MustParse("8")
		})
		devices, err := dev.GetNodeDevices(*n)
		assert.Assert(t, err != nil)
		assert.Equal(t, len(devices), 0)
	})

	t.Run("whole card devices carry the label memory", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testResourceCount] = resource.MustParse("8")
		})
		devices, err := dev.GetNodeDevices(*n)
		assert.NilError(t, err)
		assert.Equal(t, len(devices), 8)
		for i, info := range devices {
			assert.Equal(t, info.ID, fmt.Sprintf("node1-ppu-%d", i))
			assert.Equal(t, info.Type, "ppu")
			assert.Equal(t, info.Devmem, int64(98304))
			// 独占算力百分比全量：hami_gpu_core_limit_ratio 读取 Devcore。
			assert.Equal(t, info.Devcore, int64(100))
			assert.Equal(t, info.Count, int64(1))
			assert.Equal(t, info.Index, uint(i))
			assert.Equal(t, info.Health, true)
			assert.Equal(t, info.DeviceVendor, PPUCommonWord)
		}
	})

	t.Run("mig devices carry the spec memory", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testMIGPrefix+"1u.2g24gb"] = resource.MustParse("3")
			n.Status.Allocatable[testMIGPrefix+"4u.4g48gb"] = resource.MustParse("2")
		})
		devices, err := dev.GetNodeDevices(*n)
		assert.NilError(t, err)
		assert.Equal(t, len(devices), 5)
		// specs sort deterministically across map iteration
		assert.Equal(t, devices[0].Type, "ppu-1u.2g24gb")
		assert.Equal(t, devices[0].Devmem, int64(24576))
		assert.Equal(t, devices[0].ID, "node1-ppu-1u.2g24gb-0")
		assert.Equal(t, devices[1].ID, "node1-ppu-1u.2g24gb-1")
		assert.Equal(t, devices[2].ID, "node1-ppu-1u.2g24gb-2")
		assert.Equal(t, devices[3].Type, "ppu-4u.4g48gb")
		assert.Equal(t, devices[3].Devmem, int64(49152))
		assert.Equal(t, devices[3].ID, "node1-ppu-4u.4g48gb-0")
		assert.Equal(t, devices[4].ID, "node1-ppu-4u.4g48gb-1")
		for i, info := range devices {
			assert.Equal(t, info.Index, uint(i))
		}
	})

	t.Run("whole card and mig devices coexist", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testResourceCount] = resource.MustParse("2")
			n.Status.Allocatable[testMIGPrefix+"8u.1g12gb"] = resource.MustParse("4")
		})
		devices, err := dev.GetNodeDevices(*n)
		assert.NilError(t, err)
		assert.Equal(t, len(devices), 6)
	})

	t.Run("missing memory label reports zero memory", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			delete(n.Labels, PPUMemoryLabel)
			n.Status.Allocatable[testResourceCount] = resource.MustParse("1")
		})
		devices, err := dev.GetNodeDevices(*n)
		assert.NilError(t, err)
		assert.Equal(t, len(devices), 1)
		assert.Equal(t, devices[0].Devmem, int64(0))
	})

	t.Run("invalid memory label reports zero memory", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Labels[PPUMemoryLabel] = "garbage"
			n.Status.Allocatable[testResourceCount] = resource.MustParse("1")
		})
		devices, err := dev.GetNodeDevices(*n)
		assert.NilError(t, err)
		assert.Equal(t, devices[0].Devmem, int64(0))
	})

	t.Run("non positive or non integer counts are skipped", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testResourceCount] = resource.MustParse("0")
			n.Status.Allocatable[testMIGPrefix+"1u.2g24gb"] = resource.MustParse("1.5")
		})
		_, err := dev.GetNodeDevices(*n)
		assert.Assert(t, err != nil)
	})
}

func Test_CheckHealth(t *testing.T) {
	dev := newTestDevices(t)

	t.Run("no ppu resources is unhealthy", func(t *testing.T) {
		n := testNode(nil)
		health, needUpdate := dev.CheckHealth(PPUCommonWord, n)
		assert.Equal(t, health, false)
		assert.Equal(t, needUpdate, false)
	})

	t.Run("allocatable registers then stays cached", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testResourceCount] = resource.MustParse("4")
		})
		health, needUpdate := dev.CheckHealth(PPUCommonWord, n)
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, true)

		health, needUpdate = dev.CheckHealth(PPUCommonWord, n)
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, false)
	})

	t.Run("fingerprint change triggers re-register", func(t *testing.T) {
		before := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testMIGPrefix+"1u.2g24gb"] = resource.MustParse("4")
		})
		health, needUpdate := dev.CheckHealth(PPUCommonWord, before)
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, true)

		after := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testMIGPrefix+"4u.4g48gb"] = resource.MustParse("2")
		})
		health, needUpdate = dev.CheckHealth(PPUCommonWord, after)
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, true)
	})

	t.Run("layout annotation update re-registers with unchanged allocatable", func(t *testing.T) {
		// 810E 64u first-cut regression: allocatable settles long before the
		// 5-minute annotator cycle patches the layout, so the new spec's
		// CustomInfo card numbers would otherwise stay empty until the next
		// allocatable change.
		base := func(updatedAt string) *corev1.Node {
			return testNode(func(n *corev1.Node) {
				n.Status.Allocatable[testResourceCount] = resource.MustParse("13")
				n.Status.Allocatable[testMIGPrefix+"64u.8g96gb"] = resource.MustParse("1")
				n.Annotations[LayoutAnnotationKey] = `{"version":1,"node":"n","updatedAt":"` + updatedAt + `","devices":[],"topology":{"pairs":[]}}`
			})
		}
		health, needUpdate := dev.CheckHealth(PPUCommonWord, base("2026-12-11T09:00:22Z"))
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, true)

		// Same fingerprint twice: cached, no update.
		health, needUpdate = dev.CheckHealth(PPUCommonWord, base("2026-12-11T09:00:22Z"))
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, false)

		// Annotator patches a new updatedAt with identical allocatable.
		health, needUpdate = dev.CheckHealth(PPUCommonWord, base("2026-12-11T09:05:22Z"))
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, true)

		// Annotation removed (layout lost): fingerprint changes again.
		removed := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testResourceCount] = resource.MustParse("13")
			n.Status.Allocatable[testMIGPrefix+"64u.8g96gb"] = resource.MustParse("1")
		})
		health, needUpdate = dev.CheckHealth(PPUCommonWord, removed)
		assert.Equal(t, health, true)
		assert.Equal(t, needUpdate, true)
	})

	t.Run("zero total after re-partition is unhealthy", func(t *testing.T) {
		n := testNode(func(n *corev1.Node) {
			n.Status.Allocatable[testResourceCount] = resource.MustParse("0")
		})
		health, needUpdate := dev.CheckHealth(PPUCommonWord, n)
		assert.Equal(t, health, false)
		assert.Equal(t, needUpdate, false)
	})
}

func migPod(t *testing.T, spec string, count string, annos map[string]string) *corev1.Pod {
	t.Helper()
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Annotations: annos},
		Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							migResourceName(spec): resource.MustParse(count),
						},
					},
				},
			},
		},
	}
}

func Test_Fit(t *testing.T) {
	dev := newTestDevices(t)

	migDevice := func(id string, index uint, used int64, health bool) *device.DeviceUsage {
		return &device.DeviceUsage{
			ID:     id,
			Index:  index,
			Used:   used,
			Count:  1,
			Type:   "ppu-1u.2g24gb",
			Health: health,
			// 独占分配按设备全量记账：Fit 输出的 Usedmem/Usedcores 源自这里。
			Totalmem:  24576,
			Totalcore: 100,
		}
	}

	t.Run("fit success derives the spec from the pod", func(t *testing.T) {
		devices := []*device.DeviceUsage{
			{ID: "node1-ppu-4u.4g48gb-0", Index: 0, Count: 1, Type: "ppu-4u.4g48gb", Health: true},
			migDevice("node1-ppu-1u.2g24gb-0", 1, 0, true),
			migDevice("node1-ppu-1u.2g24gb-1", 2, 0, true),
		}
		pod := migPod(t, "ppu-1u.2g24gb", "1", nil)
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, result, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, true)
		assert.Equal(t, reason, "")
		assert.Equal(t, len(result[PPUDevice]), 1)
		// Fit walks the list backward, so the last matching device is served first.
		assert.Equal(t, result[PPUDevice][0].UUID, "node1-ppu-1u.2g24gb-1")
		assert.Equal(t, result[PPUDevice][0].Idx, 2)
		assert.Equal(t, result[PPUDevice][0].Type, "ppu-1u.2g24gb")
		// 独占分配携带设备全量份额：annotation 第 3/4 段，恢复后供
		// hami_gpu_memory_allocated_bytes / core_allocated_ratio 记账。
		assert.Equal(t, result[PPUDevice][0].Usedmem, int64(24576))
		assert.Equal(t, result[PPUDevice][0].Usedcores, int64(100))
	})

	t.Run("a request whose type is a spec is honored directly", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true)}
		request := device.ContainerDeviceRequest{Nums: 1, Type: "ppu-1u.2g24gb"}
		fit, result, reason := dev.Fit(devices, request, nil, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, true)
		assert.Equal(t, reason, "")
		// Fit keys the result map by the request type, which here is the
		// spec itself rather than the backend common word.
		assert.Equal(t, result["ppu-1u.2g24gb"][0].UUID, "node1-ppu-1u.2g24gb-0")
	})

	t.Run("type mismatch", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true)}
		pod := migPod(t, "ppu-4u.4g48gb", "1", nil)
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, result, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, false)
		assert.Equal(t, len(result[PPUDevice]), 0)
		assert.Equal(t, reason, "1/1 CardTypeMismatch")
	})

	t.Run("unhealthy device is skipped", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 0, false)}
		pod := migPod(t, "ppu-1u.2g24gb", "1", nil)
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, _, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, false)
		assert.Equal(t, reason, "1/1 CardNotHealth")
	})

	t.Run("in-use device is exclusive", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 1, true)}
		pod := migPod(t, "ppu-1u.2g24gb", "1", nil)
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, _, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, false)
		assert.Equal(t, reason, "1/1 CardTimeSlicingExhausted")
	})

	t.Run("use uuid filter", func(t *testing.T) {
		devices := []*device.DeviceUsage{
			migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true),
			migDevice("node1-ppu-1u.2g24gb-1", 1, 0, true),
		}
		pod := migPod(t, "ppu-1u.2g24gb", "1", map[string]string{PPUUseUUID: "node1-ppu-1u.2g24gb-1"})
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, result, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, true)
		assert.Equal(t, reason, "")
		assert.Equal(t, result[PPUDevice][0].UUID, "node1-ppu-1u.2g24gb-1")
	})

	t.Run("nouse uuid filter", func(t *testing.T) {
		devices := []*device.DeviceUsage{
			migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true),
			migDevice("node1-ppu-1u.2g24gb-1", 1, 0, true),
		}
		pod := migPod(t, "ppu-1u.2g24gb", "1", map[string]string{PPUNoUseUUID: "node1-ppu-1u.2g24gb-1"})
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, result, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, true)
		assert.Equal(t, reason, "")
		assert.Equal(t, result[PPUDevice][0].UUID, "node1-ppu-1u.2g24gb-0")
	})

	t.Run("uuid mismatch reports CardUuidMismatch", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true)}
		pod := migPod(t, "ppu-1u.2g24gb", "1", map[string]string{PPUUseUUID: "node1-ppu-1u.2g24gb-9"})
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, _, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, false)
		assert.Equal(t, reason, "1/1 CardUuidMismatch")
	})

	t.Run("insufficient devices are reported", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true)}
		pod := migPod(t, "ppu-1u.2g24gb", "2", nil)
		request := device.ContainerDeviceRequest{Nums: 2, Type: PPUDevice}
		fit, result, reason := dev.Fit(devices, request, pod, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, false)
		// Insufficient candidates abort before any allocation, so no device
		// is carried out of Fit.
		assert.Equal(t, len(result[PPUDevice]), 0)
		assert.Equal(t, reason, "1/1 AllocatedCardsInsufficientRequest")
	})

	t.Run("pod without ppu resources fails closed", func(t *testing.T) {
		devices := []*device.DeviceUsage{migDevice("node1-ppu-1u.2g24gb-0", 0, 0, true)}
		request := device.ContainerDeviceRequest{Nums: 1, Type: PPUDevice}
		fit, _, reason := dev.Fit(devices, request, &corev1.Pod{}, &device.NodeInfo{}, &device.PodDevices{})
		assert.Equal(t, fit, false)
		assert.Equal(t, reason, "1/1 CardTypeMismatch")
	})
}

func Test_PatchAnnotations(t *testing.T) {
	dev := newTestDevices(t)

	pd := device.PodDevices{
		PPUDevice: device.PodSingleDevice{
			{
				{
					UUID:      "node1-ppu-1u.2g24gb-0",
					Type:      "ppu-1u.2g24gb",
					Usedmem:   int64(0),
					Usedcores: int64(0),
				},
			},
		},
	}

	t.Run("writes both annotation keys", func(t *testing.T) {
		annoinput := map[string]string{}
		result := dev.PatchAnnotations(&corev1.Pod{}, &annoinput, pd)
		assert.Equal(t, result[PPUInRequestDevices], "node1-ppu-1u.2g24gb-0,ppu-1u.2g24gb,0,0:;")
		assert.Equal(t, result[PPUSupportDevices], "node1-ppu-1u.2g24gb-0,ppu-1u.2g24gb,0,0:;")
	})

	t.Run("annotation round-trips through DecodePodDevices", func(t *testing.T) {
		annoinput := map[string]string{}
		result := dev.PatchAnnotations(&corev1.Pod{}, &annoinput, pd)
		checklist := map[string]string{PPUCommonWord: PPUInRequestDevices}
		decoded, err := device.DecodePodDevices(checklist, result)
		assert.NilError(t, err)
		// The shared encoder appends a trailing ";" per container while the
		// decoder keeps empty segments for container-index alignment, so the
		// decoded list carries one trailing empty container entry. The
		// device-bearing entries must round-trip unchanged.
		assert.Assert(t, len(decoded[PPUDevice]) >= 1)
		assert.DeepEqual(t, decoded[PPUDevice][0], pd[PPUDevice][0])
	})

	t.Run("no device writes nothing", func(t *testing.T) {
		annoinput := map[string]string{}
		result := dev.PatchAnnotations(&corev1.Pod{}, &annoinput, device.PodDevices{})
		assert.Equal(t, len(result), 0)
	})
}

func Test_AddResourceUsage(t *testing.T) {
	dev := newTestDevices(t)
	usage := &device.DeviceUsage{ID: "node1-ppu-0", Count: 1}
	ctr := &device.ContainerDevice{UUID: "node1-ppu-0", Usedmem: 98304, Usedcores: 100}
	err := dev.AddResourceUsage(&corev1.Pod{}, usage, ctr)
	assert.NilError(t, err)
	assert.Equal(t, usage.Used, int64(1))
	// 份额累加与 nvidia 对齐：分配视图指标从 DeviceUsage 读取。
	assert.Equal(t, usage.Usedmem, int64(98304))
	assert.Equal(t, usage.Usedcores, int64(100))

	// 旧格式 annotation（份额 0，修复前的在册 pod）仍可记账，只是值为 0。
	legacy := &device.DeviceUsage{ID: "node1-ppu-1", Count: 1}
	err = dev.AddResourceUsage(&corev1.Pod{}, legacy, &device.ContainerDevice{UUID: "node1-ppu-1"})
	assert.NilError(t, err)
	assert.Equal(t, legacy.Used, int64(1))
	assert.Equal(t, legacy.Usedmem, int64(0))
}
