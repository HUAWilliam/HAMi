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
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/Project-HAMi/HAMi/pkg/device"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/klog/v2"
)

// LayoutAnnotationKey 是自研 ppu-mig-device-plugin 发布到节点的布局注解键。
// 插件把 MIG 布局（设备 → 卡/NUMA/规格）与卡间拓扑分数写入该注解；
// 本后端在 GetNodeDevices 中解析它，为 DeviceInfo 填充卡归属，使 Fit 能
// 执行卡亲和（binpack 同卡 / spread 跨卡）与 topology-aware 选择。
// 注解缺失或损坏时设备退化为无卡归属的纯独占调度（v2.1 行为），
// 不会失败。该协议同时是动态 MIG（预留 placement 模型）的数据前置。
const LayoutAnnotationKey = "alibabacloud.com/ppu-mig-layout"

// CustomInfo 键：DeviceInfo/DeviceUsage 上承载布局信息。
const (
	// CustomInfoCard 是设备的 PPU 卡号（int）。
	CustomInfoCard = "ppuCard"
	// CustomInfoDeviceID 是 device plugin 上报的真实设备 ID（string），
	// 如 ppu3 或 ppu0-gi4-ci0。
	CustomInfoDeviceID = "ppuDeviceID"
)

// sameCardScore 是同卡设备对的分数。同卡 MIG 实例共享卡内路径，分数
// 高于任何卡间互联（ICN2=200），使 topology-aware 组合在同卡有空闲
// 实例时优先聚合同卡。
const sameCardScore = 300

// maxTopologyCombinations 限制 topology-aware 组合枚举规模；超过时
// 退化为贪心（最高分对起步，逐个加入总分最高的候选）。
const maxTopologyCombinations = 100000

// LayoutAnnotation 是 LayoutAnnotationKey 的 JSON 载荷。
type LayoutAnnotation struct {
	Version   int            `json:"version"`
	Node      string         `json:"node"`
	UpdatedAt string         `json:"updatedAt"`
	Devices   []LayoutDevice `json:"devices"`
	Topology  LayoutTopology `json:"topology"`
}

// LayoutDevice 描述一个上报设备：整卡（GI/CI 省略）或 MIG 实例。
type LayoutDevice struct {
	// ID 是 device plugin 上报的设备 ID：整卡 ppu<N>，MIG ppu<N>-gi<G>-ci<C>。
	ID string `json:"id"`
	// Card 是 PPU 卡号。
	Card int `json:"card"`
	// Numa 是卡所在 NUMA 节点。
	Numa int `json:"numa"`
	// Spec 是资源规格标识：整卡 "ppu"，MIG "ppu-<N>u.<M>g<K>gb"。
	Spec string `json:"spec"`
	// GI/CI 是 MIG 的 GPU Instance / Compute Instance 编号，整卡省略。
	GI int `json:"gi,omitempty"`
	CI int `json:"ci,omitempty"`
}

// LayoutTopology 承载卡级拓扑。
type LayoutTopology struct {
	// Pairs 是卡间拓扑分数表。分数对齐 ppu-smi topo 惯例：ICN 聚合链路
	// 得分最高，PCIe 同 switch 次之，跨 NUMA 最低；值越大带宽越高。
	Pairs []LayoutPair `json:"pairs"`
}

// LayoutPair 是一条卡间拓扑分数（无向，A/B 为整卡设备 ID）。
type LayoutPair struct {
	A     string `json:"a"`
	B     string `json:"b"`
	Score int    `json:"score"`
}

// layoutIndex 是布局注解的调度侧索引。
type layoutIndex struct {
	// bySpec 按规格分组设备，保持注解声明顺序，供 GetNodeDevices 与
	// node allocatable 的实例序号对齐。
	bySpec map[string][]LayoutDevice
	// pairScore 以卡号对（升序）为键的两两拓扑分数。
	pairScore map[[2]int]int
}

// parseLayoutIndex 解析节点布局注解。返回 nil 表示无可用布局（缺失、
// 损坏或版本不识别），调用方按无布局调度。
func parseLayoutIndex(n *corev1.Node) *layoutIndex {
	if n == nil {
		return nil
	}
	raw, ok := n.Annotations[LayoutAnnotationKey]
	if !ok || raw == "" {
		return nil
	}
	var anno LayoutAnnotation
	if err := json.Unmarshal([]byte(raw), &anno); err != nil {
		klog.V(4).InfoS("ignoring malformed ppu layout annotation", "node", n.Name, "error", err)
		return nil
	}
	if anno.Version != 1 {
		klog.V(4).InfoS("ignoring unsupported ppu layout annotation version", "node", n.Name, "version", anno.Version)
		return nil
	}
	idx := &layoutIndex{
		bySpec:    make(map[string][]LayoutDevice),
		pairScore: make(map[[2]int]int),
	}
	for _, d := range anno.Devices {
		if d.ID == "" || d.Spec == "" {
			continue
		}
		idx.bySpec[d.Spec] = append(idx.bySpec[d.Spec], d)
	}
	for _, p := range anno.Topology.Pairs {
		ca, aok := parseCardNumber(p.A)
		cb, bok := parseCardNumber(p.B)
		if !aok || !bok || ca == cb {
			continue
		}
		key := [2]int{min(ca, cb), max(ca, cb)}
		// 同一对重复出现时取最高分（插件侧已合并非对称矩阵，此处防御）。
		if p.Score > idx.pairScore[key] {
			idx.pairScore[key] = p.Score
		}
	}
	if len(idx.bySpec) == 0 {
		return nil
	}
	return idx
}

// parseCardNumber 解析整卡设备 ID "ppu<N>" 的卡号。
func parseCardNumber(id string) (int, bool) {
	rest, ok := strings.CutPrefix(id, "ppu")
	if !ok || rest == "" {
		return 0, false
	}
	n, err := strconv.Atoi(rest)
	if err != nil || n < 0 {
		return 0, false
	}
	return n, true
}

// cardPairScore 返回卡间拓扑分数；未记录的对按 0 处理（拓扑缺失时
// 组合选择自然退化为贪心起点无关的均匀分）。
func (idx *layoutIndex) cardPairScore(a, b int) int {
	if idx == nil || a == b {
		return 0
	}
	return idx.pairScore[[2]int{min(a, b), max(a, b)}]
}

// fitCandidate 是 Fit 的一个空闲候选实例。
type fitCandidate struct {
	usage *device.DeviceUsage
	card  int // PPU 卡号；-1 表示布局缺失
}

// deviceCard 从 DeviceUsage 的 CustomInfo 读卡号；缺失返回 -1。
func deviceCard(d *device.DeviceUsage) int {
	if d == nil || d.CustomInfo == nil {
		return -1
	}
	if v, ok := d.CustomInfo[CustomInfoCard].(int); ok {
		return v
	}
	return -1
}

// pickBinpack 是默认策略（含 mutex 链上的隐式默认）：优先把请求装入
// 单张卡（tightest fit，空闲数最小但 >= nums 的卡，避免大块空闲被切
// 碎），单卡放不下时跨最少卡数取。卡内与跨卡的候选顺序均保持候选
// 构建时的倒序（卡号大优先），与 v2.1 语义一致。
func pickBinpack(candidates []fitCandidate, nums int64) []fitCandidate {
	byCard := make(map[int][]fitCandidate, len(candidates))
	for _, c := range candidates {
		byCard[c.card] = append(byCard[c.card], c)
	}
	cards := make([]int, 0, len(byCard))
	for card := range byCard {
		cards = append(cards, card)
	}
	sort.Sort(sort.Reverse(sort.IntSlice(cards)))
	bestCard := -1
	for _, card := range cards {
		if int64(len(byCard[card])) >= nums && (bestCard == -1 || len(byCard[card]) < len(byCard[bestCard])) {
			bestCard = card
		}
	}
	if bestCard >= 0 {
		return byCard[bestCard][:nums]
	}
	sort.Slice(cards, func(i, j int) bool {
		if len(byCard[cards[i]]) != len(byCard[cards[j]]) {
			return len(byCard[cards[i]]) > len(byCard[cards[j]])
		}
		return cards[i] > cards[j]
	})
	picked := make([]fitCandidate, 0, nums)
	for _, card := range cards {
		picked = append(picked, byCard[card]...)
		if int64(len(picked)) >= nums {
			return picked[:nums]
		}
	}
	return picked[:nums]
}

// pickSpread 跨卡分散：每卡最多一个实例。空闲卡数不足时返回 false。
func pickSpread(candidates []fitCandidate, nums int64) ([]fitCandidate, bool) {
	seen := make(map[int]bool, len(candidates))
	picked := make([]fitCandidate, 0, nums)
	for _, c := range candidates {
		if seen[c.card] {
			continue
		}
		seen[c.card] = true
		picked = append(picked, c)
		if int64(len(picked)) == nums {
			return picked, true
		}
	}
	return nil, false
}

// pickTopology 实现 topology-aware 选择：解析节点布局注解取拓扑分数
//（同卡 sameCardScore > ICN2 > ICN1 > ...）。单实例选与其他空闲实例
// 总分最低者（把高带宽组合留给多实例任务）；多实例枚举组合选两两
// 总分最高，组合数超上限时退化为贪心。注解解析失败时降级 binpack。
//
// 第二返回值是决策分数，供 Fit picked 日志解释选择依据：
//   - 单实例：被选实例与其他候选的总分（越低越好）；
//   - 多实例：被选组合的两两总分（越高越好）；
//   - 注解缺失/解析失败降级 binpack 时为 -1（区别于真 0 分组合）。
func pickTopology(candidates []fitCandidate, nums int64, nodeInfo *device.NodeInfo) ([]fitCandidate, int) {
	idx := (*layoutIndex)(nil)
	if nodeInfo != nil {
		idx = parseLayoutIndex(nodeInfo.Node)
	}
	if idx == nil {
		return pickBinpack(candidates, nums), -1
	}
	score := func(a, b fitCandidate) int {
		if a.card == b.card {
			return sameCardScore
		}
		return idx.cardPairScore(a.card, b.card)
	}
	if nums == 1 {
		best, bestSum := 0, -1
		for i := range candidates {
			sum := 0
			for j := range candidates {
				if i != j {
					sum += score(candidates[i], candidates[j])
				}
			}
			if bestSum == -1 || sum < bestSum {
				best, bestSum = i, sum
			}
		}
		return candidates[best : best+1], bestSum
	}
	if combos := combinationCount(len(candidates), int(nums)); combos <= maxTopologyCombinations {
		if best := bestTopologyCombination(candidates, nums, score); best != nil {
			return best, combinationTotal(best, score)
		}
	}
	picked := greedyTopologyCombination(candidates, nums, score)
	if picked == nil {
		return nil, -1
	}
	return picked, combinationTotal(picked, score)
}

// combinationTotal 返回 picked 组合的两两总分（i<j 每对一次）。
func combinationTotal(picked []fitCandidate, score func(a, b fitCandidate) int) int {
	total := 0
	for i := 0; i < len(picked); i++ {
		for j := i + 1; j < len(picked); j++ {
			total += score(picked[i], picked[j])
		}
	}
	return total
}

// combinationCount 返回 C(n, k)；k 越界返回 0，溢出上限返回
// 大于 maxTopologyCombinations 的哨兵值触发贪心降级。
func combinationCount(n, k int) int64 {
	if k < 0 || k > n {
		return 0
	}
	if k > n-k {
		k = n - k
	}
	var c int64 = 1
	for i := 1; i <= k; i++ {
		c = c * int64(n-k+i) / int64(i)
		if c > maxTopologyCombinations {
			return c
		}
	}
	return c
}

// bestTopologyCombination 枚举全部 C(n,k) 组合，返回两两总分最高且
// 字典序优先（组合枚举顺序，即候选倒序偏好）的一组。
func bestTopologyCombination(candidates []fitCandidate, nums int64, score func(a, b fitCandidate) int) []fitCandidate {
	n := len(candidates)
	k := int(nums)
	pick := make([]fitCandidate, k)
	best := make([]fitCandidate, k)
	bestTotal := math.MinInt
	var walk func(start, depth, total int)
	walk = func(start, depth, total int) {
		if depth == k {
			if total > bestTotal {
				bestTotal = total
				copy(best, pick)
			}
			return
		}
		for i := start; i <= n-(k-depth); i++ {
			add := 0
			for j := 0; j < depth; j++ {
				add += score(candidates[i], pick[j])
			}
			pick[depth] = candidates[i]
			walk(i+1, depth+1, total+add)
		}
	}
	walk(0, 0, 0)
	if bestTotal == math.MinInt {
		return nil
	}
	return best
}

// greedyTopologyCombination 是组合数超上限时的降级：从最高分对起步，
// 每轮加入与已选集合总分最高的候选。
func greedyTopologyCombination(candidates []fitCandidate, nums int64, score func(a, b fitCandidate) int) []fitCandidate {
	n := len(candidates)
	k := int(nums)
	used := make([]bool, n)
	bestI, bestJ, bestPair := -1, -1, -1
	for i := 0; i < n; i++ {
		for j := i + 1; j < n; j++ {
			if s := score(candidates[i], candidates[j]); s > bestPair {
				bestI, bestJ, bestPair = i, j, s
			}
		}
	}
	if bestI < 0 {
		return nil
	}
	used[bestI], used[bestJ] = true, true
	picked := make([]fitCandidate, 0, k)
	picked = append(picked, candidates[bestI], candidates[bestJ])
	for len(picked) < k {
		next, nextTotal := -1, -1
		for i := 0; i < n; i++ {
			if used[i] {
				continue
			}
			total := 0
			for _, p := range picked {
				total += score(candidates[i], p)
			}
			if nextTotal == -1 || total > nextTotal {
				next, nextTotal = i, total
			}
		}
		if next < 0 {
			return nil
		}
		used[next] = true
		picked = append(picked, candidates[next])
	}
	return picked
}
