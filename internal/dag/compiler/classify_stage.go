package compiler

import "fmt"

type ClassifyStage struct{}

func (s *ClassifyStage) Name() string { return "ClassifyStage" }

func (s *ClassifyStage) Run(ctx *CompileContext) error {
	ctx.NodeKind = map[string]string{}
	for _, nid := range ctx.Order {
		node, ok := ctx.NodeMap[nid]
		if !ok {
			return fmt.Errorf("node not found: %s", nid)
		}
		// 输入节点是数据源，不产生 runtime 实例。
		if isInputNode(node) {
			ctx.NodeKind[nid] = "input"
			continue
		}
		// gather 声明写错（field 与边上 targetHandle 不一致 / 与 scatter 冲突）时
		// 直接报错：否则节点会静默退化成单实例并拿到一个空列表，问题被推迟到运行期。
		gatherTarget, err := resolveGatherTarget(nid, node, ctx.Incoming[nid])
		if err != nil {
			return err
		}
		if gatherTarget != "" {
			ctx.GatherTarget[nid] = gatherTarget
			ctx.NodeKind[nid] = "aggregate"
			continue
		}
		if isScatterEachNode(node) {
			ctx.NodeKind[nid] = "sample"
			continue
		}
		hasSampleUpstream := false
		for _, inEdge := range ctx.Incoming[nid] {
			src := fmt.Sprintf("%v", firstNonNil(inEdge["source"], ""))
			if ctx.NodeKind[src] == "sample" {
				hasSampleUpstream = true
				break
			}
		}
		if hasSampleUpstream {
			ctx.NodeKind[nid] = "sample"
		} else {
			ctx.NodeKind[nid] = "singleton"
		}
	}
	return nil
}
