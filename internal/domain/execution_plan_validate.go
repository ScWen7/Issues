package domain

import (
	"fmt"
	"sort"
	"strings"
)

// PlanCatalogSOPItem describes one selectable implement sub-SOP in the plan catalog.
type PlanCatalogSOPItem struct {
	SOPKey     string `json:"sopKey"`
	Name       string `json:"name"`
	WhenToUse  string `json:"whenToUse,omitempty"`
	TargetRepo string `json:"targetRepo,omitempty"`
}

// PlanCatalogRepoItem describes one repository selectable in a project's ExecutionPlan.
type PlanCatalogRepoItem struct {
	Name    string `json:"name"`
	Role    string `json:"role,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// PlanCatalog supplies project-level constraints for static ExecutionPlan validation
// (shared by GateMCPServer and workflow stage confirmation).
type PlanCatalog struct {
	ProjectID    string                `json:"projectId,omitempty"`
	SubSOPs      []PlanCatalogSOPItem  `json:"subSops"`
	HasFinalGate bool                  `json:"hasFinalGate,omitempty"`
	Repos        []PlanCatalogRepoItem `json:"repos,omitempty"`
	ACIDs        []string              `json:"acIds,omitempty"`
	MaxParallel  int                   `json:"maxParallel,omitempty"`
}

// PlanValidationIssue reports a non-blocking warning or structural diagnostic from ValidateExecutionPlan.
type PlanValidationIssue struct {
	Severity string `json:"severity"` // warning | error
	Code     string `json:"code"`
	NodeID   string `json:"nodeId,omitempty"`
	Message  string `json:"message"`
}

// ComputePlanBatches runs topological sorting over needs edges and assigns each node
// a parallel batch index (0 for root nodes, max(batch(need))+1 for downstream nodes).
func ComputePlanBatches(nodes []PlanNodeSpec) (map[string]int, error) {
	nodeMap := make(map[string]PlanNodeSpec, len(nodes))
	inDegree := make(map[string]int, len(nodes))
	adj := make(map[string][]string, len(nodes))
	order := make([]string, 0, len(nodes))

	for _, n := range nodes {
		if _, dup := nodeMap[n.ID]; dup {
			return nil, fmt.Errorf("存在重复的工作包 id: %q", n.ID)
		}
		nodeMap[n.ID] = n
		inDegree[n.ID] = 0
		order = append(order, n.ID)
	}
	for _, n := range nodes {
		seenNeed := make(map[string]bool, len(n.Needs))
		for _, dep := range n.Needs {
			if dep == n.ID {
				return nil, fmt.Errorf("工作包 %q 不能通过 needs 依赖自身", n.ID)
			}
			if _, ok := nodeMap[dep]; !ok {
				return nil, fmt.Errorf("工作包 %q 引用了不存在的前置节点 %q", n.ID, dep)
			}
			if seenNeed[dep] {
				continue
			}
			seenNeed[dep] = true
			adj[dep] = append(adj[dep], n.ID)
			inDegree[n.ID]++
		}
	}

	batch := make(map[string]int, len(nodes))
	queue := make([]string, 0, len(nodes))
	for _, id := range order {
		if inDegree[id] == 0 {
			queue = append(queue, id)
			batch[id] = 0
		}
	}

	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, next := range adj[cur] {
			if batch[cur]+1 > batch[next] {
				batch[next] = batch[cur] + 1
			}
			inDegree[next]--
			if inDegree[next] == 0 {
				queue = append(queue, next)
			}
		}
	}
	if visited != len(nodes) {
		return nil, fmt.Errorf("ExecutionPlan needs 存在循环依赖")
	}
	return batch, nil
}

// ValidateExecutionPlan normalizes defaults and enforces static admission rules over ExecutionPlan.
// Hard rule violations return a descriptive error; soft risks return non-blocking warnings in issues.
func ValidateExecutionPlan(plan *ExecutionPlan, catalog PlanCatalog) (ExecutionPlan, []PlanValidationIssue, error) {
	if plan == nil {
		return ExecutionPlan{}, nil, fmt.Errorf("execution_plan 不能为空")
	}
	if plan.Version != 0 && plan.Version != ExecutionPlanSchemaVersion {
		return ExecutionPlan{}, nil, fmt.Errorf("不支持的 execution_plan.version=%d（仅支持 %d）", plan.Version, ExecutionPlanSchemaVersion)
	}
	if len(plan.Nodes) == 0 {
		return ExecutionPlan{}, nil, fmt.Errorf("execution_plan.nodes 至少需要 1 个工作包节点")
	}
	if len(plan.Nodes) > 30 {
		return ExecutionPlan{}, nil, fmt.Errorf("execution_plan.nodes 最多允许 30 个节点，当前 %d 个", len(plan.Nodes))
	}

	sopMap := make(map[string]PlanCatalogSOPItem, len(catalog.SubSOPs))
	for _, item := range catalog.SubSOPs {
		k := strings.TrimSpace(item.SOPKey)
		if k == "" {
			k = SOPKeyDefault
		}
		item.SOPKey = k
		sopMap[k] = item
	}
	repoMap := make(map[string]PlanCatalogRepoItem, len(catalog.Repos))
	primaryRepo := ""
	for _, r := range catalog.Repos {
		if r.Name == "" {
			continue
		}
		repoMap[r.Name] = r
		if r.Primary && primaryRepo == "" {
			primaryRepo = r.Name
		}
	}
	if primaryRepo == "" && len(catalog.Repos) > 0 {
		primaryRepo = catalog.Repos[0].Name
	}

	norm := ExecutionPlan{
		Version:     ExecutionPlanSchemaVersion,
		Summary:     strings.TrimSpace(plan.Summary),
		MaxParallel: plan.MaxParallel,
		Nodes:       make([]PlanNodeSpec, len(plan.Nodes)),
	}
	if norm.MaxParallel < 0 {
		norm.MaxParallel = 0
	} else if norm.MaxParallel > 8 {
		norm.MaxParallel = 8
	}

	nodeMap := make(map[string]PlanNodeSpec, len(plan.Nodes))
	for i, raw := range plan.Nodes {
		n := raw
		n.ID = strings.TrimSpace(n.ID)
		n.Title = strings.TrimSpace(n.Title)
		n.Kind = PlanNodeKind(strings.TrimSpace(string(n.Kind)))
		n.SOPKey = strings.TrimSpace(n.SOPKey)
		n.RepoKey = strings.TrimSpace(n.RepoKey)
		n.Objective = strings.TrimSpace(n.Objective)
		n.When = strings.TrimSpace(n.When)

		if !isValidStageSOPSlug(n.ID) {
			return ExecutionPlan{}, nil, fmt.Errorf("第 %d 个节点 id %q 不合法（仅支持字母数字开头及 _/-，最长 48 字符）", i+1, n.ID)
		}
		if n.ID == SOPKeyFinalGate {
			return ExecutionPlan{}, nil, fmt.Errorf("节点 id 不能使用保留标识 %q", SOPKeyFinalGate)
		}
		if _, dup := nodeMap[n.ID]; dup {
			return ExecutionPlan{}, nil, fmt.Errorf("节点 id %q 重复", n.ID)
		}
		if n.Kind == "" {
			n.Kind = PlanNodeKindSubSOP
		}
		switch n.Kind {
		case PlanNodeKindSubSOP:
			if n.Checkpoint != nil {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 配置了 checkpoint，kind 须为 checkpoint", n.ID)
			}
			if n.SOPKey == "" {
				n.SOPKey = SOPKeyDefault
			}
			if n.SOPKey == SOPKeyFinalGate {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 不能显式引用保留模板 %q（项目最终门禁会自动附加）", n.ID, SOPKeyFinalGate)
			}
			if !isValidStageSOPSlug(n.SOPKey) {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 sopKey=%q 不合法", n.ID, n.SOPKey)
			}
			sopMeta, ok := sopMap[n.SOPKey]
			if !ok {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 引用了未知的开发模板 sopKey=%q", n.ID, n.SOPKey)
			}
			if n.Title == "" && n.Objective == "" {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 title 和 objective 不能同时为空", n.ID)
			}
			if n.Title == "" {
				n.Title = n.ID
			}
			if n.Objective == "" {
				n.Objective = n.Title
			}
			if sopMeta.TargetRepo != "" {
				if n.RepoKey == "" {
					n.RepoKey = sopMeta.TargetRepo
				} else if n.RepoKey != sopMeta.TargetRepo {
					return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 指定 repoKey=%q 与模板 %q 绑定的目标仓库 %q 冲突", n.ID, n.RepoKey, n.SOPKey, sopMeta.TargetRepo)
				}
			}
			if len(repoMap) > 0 {
				if n.RepoKey == "" {
					n.RepoKey = primaryRepo
				}
				if n.RepoKey != "" {
					if _, exists := repoMap[n.RepoKey]; !exists {
						return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 引用了未知仓库 repoKey=%q", n.ID, n.RepoKey)
					}
				}
			}
		case PlanNodeKindCheckpoint:
			if n.Checkpoint == nil || strings.TrimSpace(n.Checkpoint.Prompt) == "" {
				return ExecutionPlan{}, nil, fmt.Errorf("checkpoint 节点 %q 必须提供非空 prompt", n.ID)
			}
			if n.Title == "" {
				n.Title = "阶段人工确认"
			}
			n.SOPKey = ""
			if n.ForEach != nil || n.Loop != nil {
				return ExecutionPlan{}, nil, fmt.Errorf("checkpoint 节点 %q 不支持嵌套 forEach 或 loop", n.ID)
			}
		default:
			return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 kind %q 不合法（仅支持 sub_sop / checkpoint）", n.ID, n.Kind)
		}

		// Clean needs list preserving order.
		if len(n.Needs) > 0 {
			cleanedNeeds := make([]string, 0, len(n.Needs))
			seenNeed := make(map[string]bool, len(n.Needs))
			for _, dep := range n.Needs {
				dep = strings.TrimSpace(dep)
				if dep == "" || seenNeed[dep] {
					continue
				}
				seenNeed[dep] = true
				cleanedNeeds = append(cleanedNeeds, dep)
			}
			n.Needs = cleanedNeeds
		}

		norm.Nodes[i] = n
		nodeMap[n.ID] = n
	}

	if _, err := ComputePlanBatches(norm.Nodes); err != nil {
		return ExecutionPlan{}, nil, err
	}

	// Build transitive upstream closure map for every node ID.
	upstreamMap := computeTransitiveAncestors(norm.Nodes)

	// Validate when, forEach, and loop rules.
	type loopRangeInfo struct {
		loopNode string
		backTo   string
		members  map[string]bool
	}
	var loopRanges []loopRangeInfo

	for i := range norm.Nodes {
		n := &norm.Nodes[i]
		if n.When != "" {
			refs, err := ExtractReferencedNodeIDs(n.When)
			if err != nil {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 when 表达式语法错误: %w", n.ID, err)
			}
			for _, ref := range refs {
				if !upstreamMap[n.ID][ref] {
					return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 when 表达式只能读取上游前置节点，不能读取 %q", n.ID, ref)
				}
			}
		}

		if n.ForEach != nil {
			if n.Loop != nil {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 不能同时配置 forEach 与 loop", n.ID)
			}
			fe := *n.ForEach
			hasStatic := len(fe.Items) > 0
			hasExpr := strings.TrimSpace(fe.ItemsExpr) != ""
			if hasStatic == hasExpr {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 forEach 必须在 items 与 itemsExpr 中二选一", n.ID)
			}
			if fe.MaxItems <= 0 || fe.MaxItems > 20 {
				fe.MaxItems = 20
			}
			if hasStatic {
				if len(fe.Items) > 20 {
					return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 forEach 静态 items 最多允许 20 项，当前 %d 项", n.ID, len(fe.Items))
				}
				if err := validateStaticForEachItems(n.ID, fe.Items, fe.MaxItems); err != nil {
					return ExecutionPlan{}, nil, err
				}
			} else {
				refs, err := ExtractReferencedNodeIDs(fe.ItemsExpr)
				if err != nil {
					return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 itemsExpr 表达式语法错误: %w", n.ID, err)
				}
				for _, ref := range refs {
					if !upstreamMap[n.ID][ref] {
						return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 itemsExpr 只能引用上游前置节点，不能读取 %q", n.ID, ref)
					}
				}
			}
			n.ForEach = &fe
		}

		if n.Loop != nil {
			lp := *n.Loop
			lp.BackTo = strings.TrimSpace(lp.BackTo)
			lp.Until = strings.TrimSpace(lp.Until)
			if lp.MaxIterations == 0 {
				lp.MaxIterations = 3
			}
			if lp.MaxIterations < 1 || lp.MaxIterations > 10 {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 loop.maxIterations 必须在 1..10 之间，当前 %d", n.ID, lp.MaxIterations)
			}
			if lp.BackTo == "" {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 loop.backTo 不能为空", n.ID)
			}
			if lp.BackTo != n.ID && !upstreamMap[n.ID][lp.BackTo] {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 loop.backTo=%q 必须是自身或其上游前置节点", n.ID, lp.BackTo)
			}
			if lp.Until == "" {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 loop.until 终止条件不能为空", n.ID)
			}
			refs, err := ExtractReferencedNodeIDs(lp.Until)
			if err != nil {
				return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 loop.until 表达式语法错误: %w", n.ID, err)
			}

			rangeSet := computeLoopRangeSet(norm.Nodes, upstreamMap, lp.BackTo, n.ID)
			for _, ref := range refs {
				if ref != n.ID && !upstreamMap[n.ID][ref] && !rangeSet[ref] {
					return ExecutionPlan{}, nil, fmt.Errorf("节点 %q 的 loop.until 引用了非区间/上游节点 %q", n.ID, ref)
				}
			}
			for memberID := range rangeSet {
				if nodeMap[memberID].ForEach != nil {
					return ExecutionPlan{}, nil, fmt.Errorf("循环回退区间 [%s..%s] 内的节点 %q 不允许嵌套 forEach", lp.BackTo, n.ID, memberID)
				}
			}
			loopRanges = append(loopRanges, loopRangeInfo{
				loopNode: n.ID,
				backTo:   lp.BackTo,
				members:  rangeSet,
			})
			n.Loop = &lp
		}
	}

	// Reject overlapping loop ranges & verify implicit wait edges stay acyclic.
	for i := 0; i < len(loopRanges); i++ {
		for j := i + 1; j < len(loopRanges); j++ {
			for m := range loopRanges[i].members {
				if loopRanges[j].members[m] {
					return ExecutionPlan{}, nil, fmt.Errorf("循环节点 %q 与 %q 的回退区间存在重叠（共同包含节点 %q），请调整后重试", loopRanges[i].loopNode, loopRanges[j].loopNode, m)
				}
			}
		}
	}
	if len(loopRanges) > 0 {
		// Copy node slice and add implicit wait edges: external consumers of an interior loop member must wait for loopNode exit.
		augmented := make([]PlanNodeSpec, len(norm.Nodes))
		copy(augmented, norm.Nodes)
		idxByID := make(map[string]int, len(augmented))
		for idx, n := range augmented {
			idxByID[n.ID] = idx
			augmented[idx].Needs = append([]string(nil), n.Needs...)
		}
		for _, lr := range loopRanges {
			for _, candidate := range norm.Nodes {
				if lr.members[candidate.ID] || candidate.ID == lr.loopNode {
					continue
				}
				touchesInterior := false
				for _, dep := range candidate.Needs {
					if lr.members[dep] && dep != lr.loopNode {
						touchesInterior = true
						break
					}
				}
				if touchesInterior {
					targetIdx := idxByID[candidate.ID]
					augmented[targetIdx].Needs = append(augmented[targetIdx].Needs, lr.loopNode)
				}
			}
		}
		if _, err := ComputePlanBatches(augmented); err != nil {
			return ExecutionPlan{}, nil, fmt.Errorf("循环区间隐式等待边形成死锁环: %w", err)
		}
	}

	// Non-blocking warnings.
	var issues []PlanValidationIssue
	effectiveParallel := catalog.MaxParallel
	if effectiveParallel <= 0 && norm.MaxParallel > 0 {
		effectiveParallel = norm.MaxParallel
	}
	if effectiveParallel > 1 {
		warnedPairs := make(map[string]bool)
		for i := 0; i < len(norm.Nodes); i++ {
			a := norm.Nodes[i]
			if a.EffectiveKind() != PlanNodeKindSubSOP || a.RepoKey == "" {
				continue
			}
			for j := i + 1; j < len(norm.Nodes); j++ {
				b := norm.Nodes[j]
				if b.EffectiveKind() != PlanNodeKindSubSOP || b.RepoKey != a.RepoKey {
					continue
				}
				if !upstreamMap[b.ID][a.ID] && !upstreamMap[a.ID][b.ID] {
					pairKey := a.ID + "|" + b.ID
					if !warnedPairs[pairKey] {
						warnedPairs[pairKey] = true
						issues = append(issues, PlanValidationIssue{
							Severity: "warning",
							Code:     "same_repo_serial",
							NodeID:   b.ID,
							Message:  fmt.Sprintf("工作包 %s 与 %s 同属仓库 %s，执行时将自动同仓串行保护", a.ID, b.ID, a.RepoKey),
						})
					}
				}
			}
		}
	}

	if len(norm.Nodes) > 1 && len(catalog.ACIDs) > 0 {
		covered := make(map[string]bool)
		for _, n := range norm.Nodes {
			for _, acID := range n.ACIDs {
				covered[strings.TrimSpace(acID)] = true
			}
		}
		var uncovered []string
		for _, acID := range catalog.ACIDs {
			if acID != "" && !covered[acID] {
				uncovered = append(uncovered, acID)
			}
		}
		if len(uncovered) > 0 {
			sort.Strings(uncovered)
			issues = append(issues, PlanValidationIssue{
				Severity: "warning",
				Code:     "uncovered_ac",
				Message:  fmt.Sprintf("以下验收标准暂未关联到任何工作包的 acIds：%s", strings.Join(uncovered, ", ")),
			})
		}
	}

	return norm, issues, nil
}

func computeTransitiveAncestors(nodes []PlanNodeSpec) map[string]map[string]bool {
	direct := make(map[string][]string, len(nodes))
	for _, n := range nodes {
		direct[n.ID] = n.Needs
	}
	res := make(map[string]map[string]bool, len(nodes))
	var visit func(id string) map[string]bool
	visit = func(id string) map[string]bool {
		if m, ok := res[id]; ok {
			return m
		}
		anc := make(map[string]bool)
		res[id] = anc // pre-register safe against unexpected recursion
		for _, dep := range direct[id] {
			anc[dep] = true
			for up := range visit(dep) {
				anc[up] = true
			}
		}
		return anc
	}
	for _, n := range nodes {
		visit(n.ID)
	}
	return res
}

func computeLoopRangeSet(nodes []PlanNodeSpec, upstreamMap map[string]map[string]bool, backTo, loopNode string) map[string]bool {
	out := map[string]bool{backTo: true, loopNode: true}
	for _, n := range nodes {
		isFromBackTo := n.ID == backTo || upstreamMap[n.ID][backTo]
		isBeforeOrAtLoop := n.ID == loopNode || upstreamMap[loopNode][n.ID]
		if isFromBackTo && isBeforeOrAtLoop {
			out[n.ID] = true
		}
	}
	return out
}

func validateStaticForEachItems(parentID string, items []any, maxItems int) error {
	itemIndex := make(map[string]int)
	afterEdges := make(map[string][]string)

	for idx, raw := range items {
		m, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		rawID, hasID := m["id"]
		_, hasAfter := m["after"]
		if !hasID && !hasAfter {
			continue
		}
		idStr, _ := rawID.(string)
		idStr = strings.TrimSpace(idStr)
		if idStr == "" {
			return fmt.Errorf("节点 %q 的 forEach.items[%d] 使用组内依赖时必须提供非空字符串 id", parentID, idx)
		}
		if _, exists := itemIndex[idStr]; exists {
			return fmt.Errorf("节点 %q 的 forEach.items 存在重复 id %q", parentID, idStr)
		}
		itemIndex[idStr] = idx

		if rawAfter, ok := m["after"]; ok && rawAfter != nil {
			arr := toAnySlice(rawAfter)
			if arr == nil && reflectKindIsStringSlice(rawAfter) == false {
				return fmt.Errorf("节点 %q 的 forEach.items[%d].after 必须是字符串数组", parentID, idx)
			}
			for _, depRaw := range arr {
				depStr, ok := depRaw.(string)
				if !ok || strings.TrimSpace(depStr) == "" {
					return fmt.Errorf("节点 %q 的 forEach.items[%d].after 元素必须是非空字符串", parentID, idx)
				}
				afterEdges[idStr] = append(afterEdges[idStr], strings.TrimSpace(depStr))
			}
		}
	}
	if len(itemIndex) == 0 {
		return nil
	}

	// Build virtual PlanNodeSpecs to reuse ComputePlanBatches cycle detection.
	virtual := make([]PlanNodeSpec, 0, len(itemIndex))
	for id, idx := range itemIndex {
		if idx < maxItems {
			for _, dep := range afterEdges[id] {
				if itemIndex[dep] >= maxItems {
					return fmt.Errorf("节点 %q 的 forEach.maxItems 会截去 %q 的前置项 %q", parentID, id, dep)
				}
			}
		}
		virtual = append(virtual, PlanNodeSpec{
			ID:    id,
			Needs: afterEdges[id],
		})
	}
	if _, err := ComputePlanBatches(virtual); err != nil {
		return fmt.Errorf("节点 %q 的 forEach.items 组内依赖不合法: %w", parentID, err)
	}
	return nil
}

func reflectKindIsStringSlice(v any) bool {
	_, ok := v.([]string)
	return ok
}
