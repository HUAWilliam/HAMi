package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// MigComputeInstance 描述一个已创建的 MIG compute instance。
type MigComputeInstance struct {
	PPU       int    // ppu-smi 枚举序号（卡号）
	GIID      int    // GPU instance ID
	CIID      int    // Compute instance ID
	ProfileID int    // compute instance profile ID
	Spec      string // 规格名，如 "28u.4g48gb"（已剥离 "MIG " 前缀）
	Placement string // 形如 "0:28"
}

// ResourceName 返回该实例对应的 K8s extended resource 名，如 alibabacloud.com/ppu-28u.4g48gb。
func (m MigComputeInstance) ResourceName(prefix string) string {
	return prefix + "ppu-" + strings.ToLower(m.Spec)
}

// DeviceID 返回 device plugin 设备 ID。
func (m MigComputeInstance) DeviceID() string {
	return fmt.Sprintf("ppu%d-gi%d-ci%d", m.PPU, m.GIID, m.CIID)
}

// EnvValue 返回 PPU_MIG_VISIBLE_DEVICES 约定值 "ppu:gi:ci"。
func (m MigComputeInstance) EnvValue() string {
	return fmt.Sprintf("%d:%d:%d", m.PPU, m.GIID, m.CIID)
}

// Enumerator 通过 ppu-smi 子进程枚举 MIG compute instances。
type Enumerator struct {
	PPUSmiPath string
}

// ListComputeInstances 执行 `ppu-smi mig -lci` 并解析全部卡的 compute instances。
func (e *Enumerator) ListComputeInstances(ctx context.Context) ([]MigComputeInstance, error) {
	cmd := exec.CommandContext(ctx, e.PPUSmiPath, "mig", "-lci")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("run %s mig -lci: %w: %s", e.PPUSmiPath, err, strings.TrimSpace(stderr.String()))
	}
	return ParseComputeInstances(stdout.String()), nil
}

// fieldSplitter 按两个及以上连续空白切分字段（ppu-smi 表格列间为多空格，
// 字段内如 "MIG 4g48gb" 只有单空格）。
var fieldSplitter = regexp.MustCompile(`\s{2,}`)

// ParseComputeInstances 解析 `ppu-smi mig -lci` 表格输出。
// 数据行形如：
//
//	| 0       0      MIG 28u.4g48gb          9        0         0:28    |
//	| PPU | GPU Instance ID | Name | Profile ID | Instance ID | Placement |
//
// 表头、分隔线、标题行均通过"首字段必须是卡号"过滤。
func ParseComputeInstances(out string) []MigComputeInstance {
	var result []MigComputeInstance
	scanner := bufio.NewScanner(strings.NewReader(out))
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		line = strings.TrimPrefix(line, "|")
		line = strings.TrimSuffix(line, "|")
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "+") {
			continue
		}
		fields := fieldSplitter.Split(line, -1)
		if len(fields) < 6 {
			continue
		}
		ppu, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil {
			continue
		}
		gi, err := strconv.Atoi(strings.TrimSpace(fields[1]))
		if err != nil {
			continue
		}
		name := strings.TrimSpace(fields[2])
		name = strings.TrimPrefix(name, "MIG ")
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		profileID, err := strconv.Atoi(strings.TrimSpace(fields[3]))
		if err != nil {
			continue
		}
		ci, err := strconv.Atoi(strings.TrimSpace(fields[4]))
		if err != nil {
			continue
		}
		placement := strings.TrimSpace(fields[5])
		result = append(result, MigComputeInstance{
			PPU:       ppu,
			GIID:      gi,
			CIID:      ci,
			ProfileID: profileID,
			Spec:      name,
			Placement: placement,
		})
	}
	return result
}
