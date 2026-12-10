package main

import (
	"reflect"
	"testing"
)

// 实机 810E `ppu-smi mig -lci` 原样输出（card0: 2×28u.4g48gb）。
const realLCIOutput = `+-------------------------------------------------------------------+
| Compute instances:                                                |
| PPU    GPU     Name                 Profile  Instance  Placement  |
|      Instance                         ID        ID     Start:Size |
|         ID                                                        |
+===================================================================+
| 0       0      MIG 28u.4g48gb          9        0         0:28    |
+-------------------------------------------------------------------+
| 0       4      MIG 28u.4g48gb          9        0         0:28    |
+-------------------------------------------------------------------+
`

func TestParseComputeInstancesRealOutput(t *testing.T) {
	got := ParseComputeInstances(realLCIOutput)
	want := []MigComputeInstance{
		{PPU: 0, GIID: 0, CIID: 0, ProfileID: 9, Spec: "28u.4g48gb", Placement: "0:28"},
		{PPU: 0, GIID: 4, CIID: 0, ProfileID: 9, Spec: "28u.4g48gb", Placement: "0:28"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestParseComputeInstancesEmpty(t *testing.T) {
	if got := ParseComputeInstances(""); len(got) != 0 {
		t.Fatalf("expected empty, got %+v", got)
	}
	if got := ParseComputeInstances("+--------+\n| Compute instances: |\n+========+\n"); len(got) != 0 {
		t.Fatalf("expected empty for header-only, got %+v", got)
	}
}

func TestParseComputeInstancesMixedSpecs(t *testing.T) {
	// 810E：4g48gb 与 8g96gb 档位混合（多卡）。
	in := `+-------------------------------------------------------------------+
| 1       0      MIG 64u.8g96gb         18        0        0:64    |
+-------------------------------------------------------------------+
| 2       0      MIG 28u.4g48gb          9        0        0:28    |
+-------------------------------------------------------------------+
`
	got := ParseComputeInstances(in)
	if len(got) != 2 {
		t.Fatalf("expected 2, got %+v", got)
	}
	if got[0].Spec != "64u.8g96gb" || got[0].PPU != 1 || got[0].ProfileID != 18 {
		t.Fatalf("first mismatch: %+v", got[0])
	}
	if got[1].Spec != "28u.4g48gb" || got[1].PPU != 2 {
		t.Fatalf("second mismatch: %+v", got[1])
	}
}

func TestInstanceHelpers(t *testing.T) {
	inst := MigComputeInstance{PPU: 0, GIID: 4, CIID: 0, Spec: "28u.4g48gb"}
	if got := inst.ResourceName("alibabacloud.com/"); got != "alibabacloud.com/ppu-28u.4g48gb" {
		t.Fatalf("ResourceName: got %s", got)
	}
	if got := inst.DeviceID(); got != "ppu0-gi4-ci0" {
		t.Fatalf("DeviceID: got %s", got)
	}
	if got := inst.EnvValue(); got != "0:4:0" {
		t.Fatalf("EnvValue: got %s", got)
	}
}
