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

package config

import (
	"maps"
	"slices"
	"testing"

	"gotest.tools/v3/assert"

	"github.com/Project-HAMi/HAMi/pkg/device"
	"github.com/Project-HAMi/HAMi/pkg/device/nvidia"
	"github.com/Project-HAMi/HAMi/pkg/device/ppu"
)

// A deployment that carries no ppu block must keep starting: the backend
// skips registration instead of failing scheduler startup. One that opts in
// gets the PPU backend registered with the configured resource names.
func Test_InitDevicesWithConfig_PPUOptIn(t *testing.T) {
	oldDevicesMap := device.DevicesMap
	oldDevicesToHandle := device.DevicesToHandle
	oldInRequestDevices := maps.Clone(device.InRequestDevices)
	oldSupportDevices := maps.Clone(device.SupportDevices)
	t.Cleanup(func() {
		device.DevicesMap = oldDevicesMap
		device.DevicesToHandle = oldDevicesToHandle
		device.InRequestDevices = oldInRequestDevices
		device.SupportDevices = oldSupportDevices
	})

	baseConfig := func() *Config {
		return &Config{
			NvidiaConfig: nvidia.NvidiaConfig{
				ResourceCountName:            "hami.io/gpu",
				ResourceMemoryName:           "hami.io/gpumem",
				ResourceMemoryPercentageName: "hami.io/gpumem-percentage",
				ResourceCoreName:             "hami.io/gpucores",
				DefaultGPUNum:                1,
			},
		}
	}

	t.Run("unconfigured ppu block skips registration", func(t *testing.T) {
		assert.NilError(t, InitDevicesWithConfig(baseConfig()))
		assert.Assert(t, device.DevicesMap[ppu.PPUCommonWord] == nil,
			"an unset ppu block must not register the backend")
		assert.Assert(t, !slices.Contains(device.DevicesToHandle, ppu.PPUCommonWord),
			"an unset ppu block must not handle PPU pods")
	})

	t.Run("configured ppu block registers the backend", func(t *testing.T) {
		sConfig := baseConfig()
		sConfig.PPUConfig = ppu.PPUConfig{
			ResourceCountName: "alibabacloud.com/ppu",
			MIGResourcePrefix: "alibabacloud.com/ppu-",
		}
		assert.NilError(t, InitDevicesWithConfig(sConfig))
		assert.Assert(t, device.DevicesMap[ppu.PPUCommonWord] != nil,
			"a configured ppu block must register the backend")
		assert.Assert(t, slices.Contains(device.DevicesToHandle, ppu.PPUCommonWord))
	})

	t.Run("partially configured ppu block fails startup", func(t *testing.T) {
		sConfig := baseConfig()
		sConfig.PPUConfig = ppu.PPUConfig{ResourceCountName: "alibabacloud.com/ppu"}
		assert.Assert(t, InitDevicesWithConfig(sConfig) != nil,
			"a partially configured ppu block must fail instead of dropping PPU pods")
	})
}
