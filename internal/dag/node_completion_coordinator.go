package dag

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/biox-dev/gobrave/internal/config"
	"github.com/biox-dev/gobrave/internal/event"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
	"github.com/biox-dev/gobrave/internal/types/interfaces"
	"github.com/biox-dev/gobrave/internal/utils"
	"gorm.io/gorm"
)

var _ event.Handler = (*NodeCompletionCoordinator)(nil)

type NodeCompletionCoordinator struct {
	analysisRepo   interfaces.AnalysisRepository
	containerRepo  interfaces.ContainerRepository
	containerOps   NodeContainerOperator
	dataRepo       interfaces.DataRepository
	outputResolver nodeOutputResolver
	runtime        *RuntimeEngine
	bus            event.Bus
	// cfg 用于推导存储根目录（storage.base_dir），节点成功后需要把 output.md 里的
	// 相对图片路径改写成“从数据目录开始”的绝对路径。
	cfg *config.Config
	// cleanup         NodeFailureCleanupFunc
	deleteOnSuccess bool
	pollInterval    time.Duration
	pollBatchLimit  int

	// graceWait/graceInterval bound the wait for a node's declared outputs to
	// become visible after its container exited; see resolveOutputsWithGrace.
	// Kept as fields so the policy is exercised in tests at a scale of milliseconds.
	graceWait     time.Duration
	graceInterval time.Duration

	reconcileMu sync.Mutex
	inFlight    map[int64]struct{}
}

type NodeContainerOperator interface {
	Delete(ctx context.Context, id int64) error
}

func NewNodeCompletionCoordinator(
	analysisRepo interfaces.AnalysisRepository,
	containerRepo interfaces.ContainerRepository,
	containerOps NodeContainerOperator,
	dataRepo interfaces.DataRepository,
	bus event.Bus,
	cfg *config.Config,
	requestParser NodeRequestParser,
) *NodeCompletionCoordinator {
	runtime := NewRuntimeEngine(analysisRepo)
	runtime.SetRequestParser(requestParser)
	pollInterval := 2 * time.Second
	deleteOnSuccess := false
	// cleanup := buildNodeFailureCleanup(containerRepo, containerOps, cfg)

	if cfg != nil && cfg.Container != nil {
		deleteOnSuccess = cfg.Container.DeleteContainerOnNodeSuccess
	}
	if pollInterval <= 0 {
		pollInterval = 2 * time.Second
	}
	return &NodeCompletionCoordinator{
		analysisRepo:   analysisRepo,
		containerRepo:  containerRepo,
		containerOps:   containerOps,
		dataRepo:       dataRepo,
		outputResolver: newFileSystemNodeOutputResolver(),
		runtime:        runtime,
		bus:            bus,
		cfg:            cfg,
		// cleanup:         cleanup,
		deleteOnSuccess: deleteOnSuccess,
		pollInterval:    pollInterval,
		pollBatchLimit:  0,
		graceWait:       nodeOutputsGraceWait,
		graceInterval:   nodeOutputsGraceInterval,
		inFlight:        make(map[int64]struct{}),
	}
}

// baseDir 返回存储根目录（源于注入的 Config，而非直接注入字符串）。
func (c *NodeCompletionCoordinator) baseDir() string {
	if c == nil || c.cfg == nil || c.cfg.Storage == nil {
		return ""
	}
	return strings.TrimSpace(c.cfg.Storage.BaseDir)
}

// rewriteNodeOutputMarkdownImages 把节点输出目录下 output.md 里的相对图片路径改写成
// 以数据目录为根的绝对路径（形如 /34/analysis_node/100/200/output/a.png）。
//
// 这样可以只改写一次：报告聚合、AI 摘要、前端渲染都不再需要各自维护图片前缀，
// /data-analysis 前缀由前端统一补上。output.md 不存在时静默跳过，写入失败只记日志，
// 改写本身不影响节点的成败。
func (c *NodeCompletionCoordinator) rewriteNodeOutputMarkdownImages(ctx context.Context, node *types.AnalysisNode) {
	if node == nil {
		return
	}
	dir := strings.TrimSpace(node.OutputDirectory())
	if dir == "" {
		return
	}

	path := filepath.Join(dir, types.DefaultProjectReportFilename)
	content, err := os.ReadFile(path)
	if err != nil {
		// output.md 只是可选的报告产物，未生成时不需要处理。
		if !errors.Is(err, os.ErrNotExist) {
			logger.Warnf(ctx, "[NodeCompletionCoordinator] read node output markdown failed, analysis_id=%d node_id=%s path=%s err=%v", node.AnalysisID, node.NodeID, path, err)
		}
		return
	}

	baseDir := c.baseDir()
	if baseDir == "" {
		// 没有 storage.base_dir 就推不出“以数据目录为根”的路径，宁可保留相对路径，
		// 也不要把本机磁盘绝对路径写进 output.md。
		logger.Warnf(ctx, "[NodeCompletionCoordinator] skip rewriting node output markdown, storage base dir is empty, analysis_id=%d node_id=%s path=%s", node.AnalysisID, node.NodeID, path)
		return
	}

	prefix := utils.GetAnalysisURLPrefix(baseDir, dir)
	rewritten := utils.PrefixMarkdownImageURLs(string(content), prefix)
	if rewritten == string(content) {
		return
	}
	if err := os.WriteFile(path, []byte(rewritten), 0o644); err != nil {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] rewrite node output markdown images failed, analysis_id=%d node_id=%s path=%s err=%v", node.AnalysisID, node.NodeID, path, err)
		return
	}
	logger.Infof(ctx, "[NodeCompletionCoordinator] rewrote node output markdown image paths, analysis_id=%d node_id=%s path=%s prefix=%s", node.AnalysisID, node.NodeID, path, prefix)
}

// func buildNodeFailureCleanup(
// 	containerRepo interfaces.ContainerRepository,
// 	containerOps NodeContainerOperator,
// 	cfg *config.Config,
// ) NodeFailureCleanupFunc {
// 	if containerRepo == nil || containerOps == nil {
// 		return nil
// 	}
// 	if cfg == nil || cfg.Container == nil {
// 		return nil
// 	}
// 	if !strings.EqualFold(strings.TrimSpace(cfg.Container.DagNodeCleanupOnFailed), "delete") {
// 		return nil
// 	}

// 	return func(ctx context.Context, node *types.AnalysisNode) {
// 		if node == nil || node.ID == 0 {
// 			return
// 		}
// 		instances, err := containerRepo.ListContainerInstanceByOwnerTypeAndOwnerIDs(ctx, types.ContainerOwnerDagNode, []int64{int64(node.ID)})
// 		if err != nil {
// 			logger.Warnf(ctx, "[NodeCompletionCoordinator] list container instances for failed node cleanup failed, node_id=%s err=%v", node.NodeID, err)
// 			return
// 		}
// 		for _, inst := range instances {
// 			if inst == nil || inst.OwnerType != types.ContainerOwnerDagNode || inst.OwnerID != int64(node.ID) {
// 				continue
// 			}
// 			if err := containerOps.Delete(ctx, inst.ID); err != nil {
// 				logger.Warnf(ctx, "[NodeCompletionCoordinator] failed node cleanup delete failed, instance_id=%d runtime_id=%s err=%v", inst.ID, inst.RuntimeID, err)
// 			}
// 		}
// 	}
// }

func (c *NodeCompletionCoordinator) Handle(evt event.Event) {
	ce, ok := evt.(types.ContainerEvent)
	if !ok {
		return
	}

	eventName := strings.TrimSpace(ce.Event)
	switch eventName {
	case "ContainerStarted":
		c.markNodeRunningFromContainer(context.Background(), ce.ContainerInstanceID, eventName)
	case "ContainerStopped", "ContainerFailed", "ContainerDeleted":
		c.reconcileContainerByID(context.Background(), ce.ContainerInstanceID, eventName)
	default:
	}
}

// markNodeRunningFromContainer 是「容器真正启动」驱动的 submitted -> running 迁移。
//
// 容器执行器在 Dispatch 阶段只把创建请求写入 outbox，节点保持 submitted 排队等额度；
// 容器启动后运行时上报 ContainerStarted（经 outbox 事件总线转发到这里），
// 这里再把节点迁到 running，使 running 数量始终等于真正有容器在跑的节点数。
func (c *NodeCompletionCoordinator) markNodeRunningFromContainer(ctx context.Context, containerInstanceID int64, source string) {
	if c == nil || c.containerRepo == nil || c.runtime == nil {
		return
	}
	inst, err := c.containerRepo.GetContainerInstanceByID(ctx, containerInstanceID)
	if err != nil || inst == nil {
		return
	}
	if inst.OwnerType != types.ContainerOwnerDagNode || inst.OwnerID <= 0 {
		return
	}
	node, err := c.analysisRepo.GetAnalysisNodeByID(ctx, inst.OwnerID)
	if err != nil || node == nil {
		return
	}
	// 只接 submitted：ready 表示还没 dispatch，running/终态表示已经处理过，
	// 迟到或重放的事件都不应该改写节点状态。
	if strings.TrimSpace(strings.ToLower(node.Status)) != StatusSubmitted {
		return
	}
	if _, err := c.runtime.MarkNodeRunning(ctx, node.ID); err != nil {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] mark node running from container start failed, source=%s analysis_id=%d node_id=%s instance_id=%d err=%v",
			source, node.AnalysisID, node.NodeID, inst.ID, err)
		return
	}
	logger.Infof(ctx, "[NodeCompletionCoordinator] node running from container start, source=%s analysis_id=%d node_id=%s instance_id=%d",
		source, node.AnalysisID, node.NodeID, inst.ID)
	if c.bus != nil {
		c.bus.Publish(RuntimeEvent{
			Name:           EventNodeRunning,
			AnalysisID:     node.AnalysisID,
			AnalysisNodeID: node.ID,
			NodeID:         node.NodeID,
			OccurredAt:     time.Now().UTC(),
			Payload: map[string]any{
				"container_instance_id": inst.ID,
			},
		})
	}
}

// func (c *NodeCompletionCoordinator) Start(ctx context.Context) {
// 	if c == nil || c.containerRepo == nil || c.runtime == nil {
// 		return
// 	}

// 	ticker := time.NewTicker(c.pollInterval)
// 	defer ticker.Stop()

// 	for {
// 		select {
// 		case <-ctx.Done():
// 			return
// 		case <-ticker.C:
// 			c.pollOnce(ctx)
// 		}
// 	}
// }

// func (c *NodeCompletionCoordinator) pollOnce(ctx context.Context) {
// 	instances, err := c.containerRepo.ListContainerInstance(ctx)
// 	if err != nil {
// 		logger.Warnf(ctx, "[NodeCompletionCoordinator] list container instances failed: %v", err)
// 		return
// 	}

// 	processed := 0
// 	for _, inst := range instances {
// 		if inst == nil || inst.OwnerType != types.ContainerOwnerDagNode {
// 			continue
// 		}
// 		if !c.isContainerTerminal(inst.Status) {
// 			continue
// 		}
// 		if c.pollBatchLimit > 0 && processed >= c.pollBatchLimit {
// 			break
// 		}
// 		processed++
// 		c.reconcileContainerByID(ctx, inst.ID, "poll")
// 	}
// }

func (c *NodeCompletionCoordinator) reconcileContainerByID(ctx context.Context, containerInstanceID int64, source string) {
	if !c.beginReconcile(containerInstanceID) {
		return
	}
	defer c.endReconcile(containerInstanceID)

	inst, err := c.containerRepo.GetContainerInstanceByID(ctx, containerInstanceID)
	if err != nil {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] load container instance failed, source=%s instance_id=%d err=%v", source, containerInstanceID, err)
		return
	}
	c.reconcileContainer(ctx, inst, source)
}

func (c *NodeCompletionCoordinator) beginReconcile(containerInstanceID int64) bool {
	if c == nil || containerInstanceID <= 0 {
		return false
	}
	c.reconcileMu.Lock()
	defer c.reconcileMu.Unlock()
	if _, exists := c.inFlight[containerInstanceID]; exists {
		return false
	}
	c.inFlight[containerInstanceID] = struct{}{}
	return true
}

func (c *NodeCompletionCoordinator) endReconcile(containerInstanceID int64) {
	if c == nil || containerInstanceID <= 0 {
		return
	}
	c.reconcileMu.Lock()
	delete(c.inFlight, containerInstanceID)
	c.reconcileMu.Unlock()
}

func (c *NodeCompletionCoordinator) reconcileContainer(ctx context.Context, inst *types.ContainerInstance, source string) {
	if inst == nil || inst.OwnerType != types.ContainerOwnerDagNode || inst.OwnerID <= 0 {
		return
	}

	node, err := c.analysisRepo.GetAnalysisNodeByID(ctx, inst.OwnerID)
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.cleanupOrphanContainer(ctx, inst, source, "analysis node not found")
			return
		}
		logger.Warnf(ctx, "[NodeCompletionCoordinator] load analysis node failed, source=%s owner_id=%d err=%v", source, inst.OwnerID, err)
		return
	}
	if node == nil {
		c.cleanupOrphanContainer(ctx, inst, source, "analysis node is nil")
		return
	}

	nodeStatus := strings.TrimSpace(strings.ToLower(node.Status))
	if IsTerminalStatus(nodeStatus) {
		c.cleanupOrphanContainer(ctx, inst, source, "analysis node terminal")
		return
	}
	if nodeStatus != StatusRunning && nodeStatus != StatusSubmitted && nodeStatus != StatusStopping {
		return
	}

	finalStatus, exitCode, errorMessage, shouldComplete := c.resolveNodeStatus(node, inst)
	if !shouldComplete {
		return
	}

	// The completion decision is logged with the container facts that decide whether
	// the terminal event could have come from the container finishing its work.
	// container_ran_for is the strongest signal available at this point: a terminal
	// event with start_observed=false, or with a run time of (almost) zero, cannot
	// come from a container that ran its script and wrote its outputs. Combined with
	// the runtime-side evidence line, this separates "the container really finished"
	// from "the exit event was premature and the node is being failed for a file the
	// container never got the chance to write".
	//
	// Kept at info on purpose: it is one line per node and is this side's only record
	// of why the node was completed the way it was, so it must survive a log level of
	// info. Purely mechanical steps around it are logged at debug.
	logger.Infof(ctx, "[NodeCompletionCoordinator] completing node from container terminal event, source=%s analysis_id=%d node_id=%s node_status=%s instance_id=%d runtime_id=%s container_status=%s container_exit_code=%s container_started_at=%v container_finished_at=%v container_ran_for=%s start_observed=%t resolved_status=%s",
		source, node.AnalysisID, node.NodeID, nodeStatus, inst.ID, inst.RuntimeID, inst.Status,
		formatContainerExitCode(inst), inst.StartedAt, inst.FinishedAt, containerRanFor(inst),
		inst.StartedAt != nil, finalStatus)

	outputs, outputErrors := c.buildResolvedOutputs(ctx, node, inst)
	outputValidationFailed := false
	if finalStatus == StatusDone && len(outputErrors) > 0 {
		// One line per affected node, carrying the container facts and the outcome.
		// The container facts cannot decide on their own whether this is a real
		// failure (the container exited and produced nothing) or a visibility problem
		// (the outputs are on the shared mount but this process could not read them
		// yet): the exit code is 0 in both cases. What separates them is logged
		// immediately after, by logOutputValidationDiagnosis, from the one pair of
		// reads that disagree. The per-retry reads are logged at debug level, so this
		// warning is the only place the outcome is stated.
		logger.Warnf(ctx, "[NodeCompletionCoordinator] declared outputs missing after grace wait, source=%s analysis_id=%d node_id=%s instance_id=%d runtime_id=%s container_status=%s container_exit_code=%s container_started_at=%v container_finished_at=%v output_dir=%s missing=%s",
			source, node.AnalysisID, node.NodeID, inst.ID, inst.RuntimeID, inst.Status, formatContainerExitCode(inst), inst.StartedAt, inst.FinishedAt, node.OutputDirectory(), strings.Join(outputErrors, "; "))
		finalStatus = StatusFailed
		if exitCode == 0 {
			exitCode = 1
		}
		errorMessage = fmt.Sprintf("output validation failed: %s", strings.Join(outputErrors, "; "))
		outputValidationFailed = true
	}
	if outputValidationFailed {
		// One complete statement of what this process could see while it decided the
		// outputs were missing, plus a bounded re-check of the same path afterwards.
		// Together they separate "the container wrote nothing" from "the file is on
		// the server and we could not read it in time", which is the only way to tell
		// a real node failure from a read-visibility race on the shared workspace.
		c.logOutputValidationDiagnosis(ctx, node, inst, outputErrors)
		c.scheduleOutputVisibilityPostMortem(node, inst)
	}

	// 节点产出可用时把 output.md 里的相对图片路径改写成以数据目录为根的绝对路径：
	// 改写发生在产物落定的同一处，之后所有展示端（报告聚合/HTML 导出/AI 摘要）
	// 都不再需要按条目拼接图片前缀。
	if finalStatus == StatusDone {
		c.rewriteNodeOutputMarkdownImages(ctx, node)
	}

	// When the node's declared outputs resolved without error, mirror the file
	// outputs into go_file so they become visible to the file/dataset layer. This
	// is best-effort: a failure here is logged and never changes the node's verdict.
	//
	// The returned handle->file_id map is threaded into CompleteNode so downstream
	// SelectAssay inputs can be rewritten from paths back into go_file ids.
	var outputFileIDs map[string]string
	if len(outputErrors) == 0 {
		outputFileIDs = c.recordNodeOutputFiles(ctx, node, outputs)
	}

	// 容器已到终态但节点仍停在 submitted（ContainerStarted 事件丢失，或容器秒退）：
	// 先把节点迁到 running，否则状态机不允许 submitted -> done。
	if nodeStatus == StatusSubmitted {
		if _, err := c.runtime.MarkNodeRunning(ctx, node.ID); err != nil {
			logger.Warnf(ctx, "[NodeCompletionCoordinator] mark node running before completion failed, source=%s analysis_id=%d node_id=%s err=%v",
				source, node.AnalysisID, node.NodeID, err)
			return
		}
	}

	// 运行耗时优先取容器实例的起止时间（容器真实运行时长），缺失时回落到节点
	// started_at -> now；容器秒退/事件丢失导致 started_at 未落库时也不会记为 0。
	durationSeconds := nodeRunDurationSecondsForContainer(node, inst, time.Now().UTC())
	if _, err := c.runtime.CompleteNode(ctx, node.ID, finalStatus, outputs, exitCode, errorMessage, outputErrors, outputFileIDs, durationSeconds); err != nil {
		latest, latestErr := c.analysisRepo.GetAnalysisNodeByAnalysisNodeID(ctx, node.AnalysisNodeID)
		if latestErr == nil && latest != nil && IsTerminalStatus(latest.Status) {
			return
		}
		logger.Warnf(ctx, "[NodeCompletionCoordinator] complete node failed, source=%s analysis_id=%d node_id=%s status=%s err=%v", source, node.AnalysisID, node.NodeID, finalStatus, err)
		return
	}
	// TODO 目前容器失败直接删除, 后续需要可配置, 方便查看失败日志
	// if finalStatus == StatusFailed {
	// 	c.runCleanup(ctx, node)
	// } else if finalStatus == StatusDone {

	// }
	c.cleanupSuccessfulContainer(ctx, inst, source)
	c.publishNodeResult(node, finalStatus, exitCode, errorMessage)
}

func (c *NodeCompletionCoordinator) cleanupSuccessfulContainer(ctx context.Context, inst *types.ContainerInstance, source string) {
	if !c.deleteOnSuccess || inst == nil || c.containerOps == nil {
		return
	}
	// Logged before the call: the deletion is what makes a late or premature exit
	// event unrecoverable, so the log has to show whether the container was deleted
	// from the completion path and at what time.
	logger.Debugf(ctx, "[NodeCompletionCoordinator] deleting container after node completion, source=%s instance_id=%d runtime_id=%s owner_id=%d container_status=%s container_exit_code=%s",
		source, inst.ID, inst.RuntimeID, inst.OwnerID, inst.Status, formatContainerExitCode(inst))
	if err := c.containerOps.Delete(ctx, inst.ID); err != nil {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] cleanup successful container failed, source=%s instance_id=%d runtime_id=%s owner_id=%d err=%v", source, inst.ID, inst.RuntimeID, inst.OwnerID, err)
		return
	}
	logger.Infof(ctx, "[NodeCompletionCoordinator] cleaned successful container, source=%s instance_id=%d runtime_id=%s owner_id=%d", source, inst.ID, inst.RuntimeID, inst.OwnerID)
}

func (c *NodeCompletionCoordinator) buildResolvedOutputs(ctx context.Context, node *types.AnalysisNode, inst *types.ContainerInstance) (map[string]any, []string) {
	outputs := defaultContainerOutputs(inst)
	if node == nil {
		return outputs, nil
	}

	resolver := c.outputResolver
	if resolver == nil {
		resolver = newFileSystemNodeOutputResolver()
	}
	resolved, hardErrs := c.resolveOutputsWithGrace(ctx, resolver, node)
	errs := append(hardErrs, validateOutputPatterns(node, resolved)...)
	return resolved, errs
}

// nodeOutputsGraceWait bounds how long a node's completion waits for its
// outputs.json to become visible after the container reached a terminal state.
//
// The container writes the file as its last action, but neither the component
// that reports the exit (runtime/informer) nor this process's view of the
// workspace observes that write at the same instant, and the file can stay
// invisible here well after it exists on the shared mount (see refreshDirView).
// Waiting a bounded window is what keeps a file that lands late from being
// reported as a missing output and flipping the node from done to failed.
//
// The window is deliberately several times the observed lag (about one second
// between the container's last write and its exit being reported): the cost of
// waiting is one node staying running a little longer, while the cost of giving up
// early is a node that succeeded being recorded as failed and taking the whole run
// down with it.
const (
	nodeOutputsGraceWait     = 15 * time.Second
	nodeOutputsGraceInterval = 1 * time.Second
)

// resolveOutputsWithGrace resolves a node's outputs, refreshing this process's
// view of the output directory before each read so a stale cached lookup cannot
// hide a file the container has already written. Read/parse errors (hard failures)
// are returned immediately, and the final attempt is always returned as-is so a
// genuinely absent file still surfaces through validateOutputPatterns.
//
// The refresh runs before the first read as well as before every retry. The first
// read is the common case and the one that matters most: it decides both the node's
// verdict and the outputs recorded for its downstream nodes, and on a failing run
// three of fourteen first reads reported a missing file that had been on the shared
// mount for seconds. It is also the cheap case - the first read is still the only
// read on the happy path, and the retry loop below runs only for nodes whose
// declared outputs are not visible yet.
//
// Waiting is limited to nodes that declare output_patterns and are still missing a
// handle, so a node that legitimately produces no outputs.json does not pay the
// grace window.
func (c *NodeCompletionCoordinator) resolveOutputsWithGrace(ctx context.Context, resolver nodeOutputResolver, node *types.AnalysisNode) (map[string]any, []string) {
	dir := node.OutputDirectory()
	hasDir := dir != ""
	if hasDir {
		refreshDirView(ctx, dir)
	}

	resolved, missing, errs := resolver.Resolve(node, map[string]any{})
	if len(errs) > 0 || !missing || len(missingOutputHandles(node, resolved)) == 0 {
		return resolved, errs
	}

	started := time.Now()
	deadline := started.Add(c.graceWait)
	attempt := 1
	for time.Now().Before(deadline) {
		// A declared handle is still missing. Record what this process can see before
		// waiting, so the run keeps a per-attempt trace even when the final warning is
		// the only line an operator sees: it is what shows whether the file was never
		// produced, or was produced but not yet visible from here.
		if hasDir {
			detail, hidden := outputProbeDetail(dir, nodeOutputsFileName)
			logger.Debugf(ctx, "[NodeCompletionCoordinator] output probe attempt=%d elapsed=%s node_id=%s missing_handles=%s stat_vs_readdir_disagree_on=%v %s",
				attempt, time.Since(started).Round(time.Millisecond), node.NodeID,
				strings.Join(missingOutputHandles(node, resolved), ","), hidden, detail)
		}

		time.Sleep(c.graceInterval)
		if hasDir {
			// Only the probe above is a diagnosis; this refresh is the fix, so it is
			// called explicitly rather than relied on as a side effect of logging.
			refreshDirView(ctx, dir)
		}
		resolved, missing, errs = resolver.Resolve(node, map[string]any{})
		if len(errs) > 0 || !missing || len(missingOutputHandles(node, resolved)) == 0 {
			logger.Debugf(ctx, "[NodeCompletionCoordinator] declared outputs became readable after retry node_id=%s attempts=%d elapsed=%s",
				node.NodeID, attempt+1, time.Since(started).Round(time.Millisecond))
			return resolved, errs
		}
		attempt++
	}
	return resolved, errs
}

// refreshDirView re-reads a directory before the next attempt to read a file
// inside it, so that attempt is not answered from a stale cached lookup.
//
// This is not an optimisation, it is the fix for the failure the retry loop around
// it exists for. The analysis workspace is an NFS mount shared by this process and
// by the DAG node containers, and Prepare deletes a node's previous outputs just
// before it runs. That delete leaves this process holding a cached "does not
// exist" for outputs.json, and it keeps answering ENOENT from it after the
// container has recreated the file: the failing runs show six reads in a row
// reporting a file that had been on the server for seconds. Listing the directory
// refreshes the directory's attributes, which is what invalidates that cached
// answer, so the following open() reaches the server.
//
// A failure to list is only logged: the caller is already in the retry path and
// the resolution result is what it acts on.
func refreshDirView(ctx context.Context, dir string) {
	if _, err := os.ReadDir(dir); err != nil {
		logger.Debugf(ctx, "[NodeCompletionCoordinator] refresh output dir view failed, dir=%s err=%v", dir, err)
	}
}

// logOutputValidationDiagnosis states, once and in full, what the process could
// see when it decided that a node's declared outputs were missing.
//
// The verdict is drawn from the one fact that cannot be explained by a slow
// write: a name that readdir returns while stat answers ENOENT is present on the
// shared mount, and this process is answering from a cached negative lookup for
// it. Because Prepare deletes the previous outputs just before a node runs, that
// cache entry is created by this very process, which is why the failure is
// intermittent - it depends on whether the container's write is visible before
// the first probe caches the miss.
func (c *NodeCompletionCoordinator) logOutputValidationDiagnosis(ctx context.Context, node *types.AnalysisNode, inst *types.ContainerInstance, outputErrors []string) {
	if node == nil {
		return
	}
	dir := node.OutputDirectory()
	if dir == "" {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] output validation diagnosis: node has no output dir analysis_id=%d node_id=%s missing=%s",
			node.AnalysisID, node.NodeID, strings.Join(outputErrors, "; "))
		return
	}

	detail, hidden := outputProbeDetail(dir, nodeOutputsFileName)
	logger.Warnf(ctx, "[NodeCompletionCoordinator] output validation diagnosis: analysis_id=%d node_id=%s instance_id=%d output_dir=%s missing=%s %s %s",
		node.AnalysisID, node.NodeID, containerInstanceID(inst), dir, strings.Join(outputErrors, "; "), detail, outputDirMountInfo(dir))
	if len(hidden) > 0 {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] output validation diagnosis verdict: %v exist on the shared mount but were served from a cached negative lookup on this host (stat fails before the directory listing and succeeds after it); the container did produce them and the node was failed by a read-visibility race, not by a missing output", hidden)
	}
}

// outputVisibilityPostMortemOffsets are the moments after a failed completion at
// which outputs.json is re-checked. They straddle the default Linux NFS
// readdir/attribute cache windows (acdirmin 30s, acdirmax 60s), so a file that
// shows up in this range was on the server all along and only became visible to
// this process once its cached "does not exist" expired.
var outputVisibilityPostMortemOffsets = []time.Duration{
	1 * time.Second,
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	45 * time.Second,
	60 * time.Second,
}

// scheduleOutputVisibilityPostMortem re-checks a failed node's outputs.json for a
// bounded window and logs the first moment it becomes readable, so the delay is
// measured instead of inferred. A file that appears here was never missing, which
// is the difference between a retry that works and a node that has to be fixed.
func (c *NodeCompletionCoordinator) scheduleOutputVisibilityPostMortem(node *types.AnalysisNode, inst *types.ContainerInstance) {
	if node == nil {
		return
	}
	path := node.OutputsFile()
	if path == "" {
		return
	}
	finishedAt := "unknown"
	if inst != nil && inst.FinishedAt != nil {
		finishedAt = inst.FinishedAt.Format(time.RFC3339Nano)
	}

	go func() {
		ctx := context.Background()
		base := time.Now()
		for _, offset := range outputVisibilityPostMortemOffsets {
			time.Sleep(time.Until(base.Add(offset)))
			info, err := os.Stat(path)
			if err != nil {
				logger.Debugf(ctx, "[NodeCompletionCoordinator] output visibility post-mortem: still not readable analysis_id=%d node_id=%s path=%s after=%s err=%v",
					node.AnalysisID, node.NodeID, path, offset, err)
				continue
			}
			logger.Infof(ctx, "[NodeCompletionCoordinator] output visibility post-mortem: outputs became readable after the node was failed analysis_id=%d node_id=%s instance_id=%d path=%s container_finished_at=%s after_failure=%s size=%d mtime=%s mtime_vs_local_clock=%s",
				node.AnalysisID, node.NodeID, containerInstanceID(inst), path, finishedAt, offset,
				info.Size(), info.ModTime().Format(time.RFC3339Nano), time.Since(info.ModTime()).Round(time.Millisecond))
			return
		}
		logger.Warnf(ctx, "[NodeCompletionCoordinator] output visibility post-mortem: outputs never became readable analysis_id=%d node_id=%s path=%s container_finished_at=%s waited=%s",
			node.AnalysisID, node.NodeID, path, finishedAt, outputVisibilityPostMortemOffsets[len(outputVisibilityPostMortemOffsets)-1])
	}()
}

// DefaultNodeOutputRole is the role an output_patterns entry is recorded under
// when it declares none. It is the analysis_result key the frontend reads for
// node output files that cannot be matched to any item's accept_formats
// (ComponentsRender resolves them as dataMap["DEFAULT"]).
const DefaultNodeOutputRole = types.RoleDefault

// recordNodeOutputFiles mirrors a completed node's file outputs into the go_file
// table so they become visible to the file/dataset layer, and returns the
// recorded go_file primary key id for each output handle.
//
// The rule is the same for every node type: a resolved output is recorded when
// its value names an existing regular file. The resolved outputs are the contents
// of output/outputs.json (which wins) merged over the container-derived values, so
// whatever a node registers in outputs.json surfaces as a node file - including
// entries no output_patterns declared.
//
// output_patterns therefore keeps only its other job here: the role a declared
// handle is published under. A declared handle whose value resolves to a real
// file is recorded with the pattern's "role" (DefaultNodeOutputRole when absent);
// an undeclared one is recorded with DefaultNodeOutputRole. The presence check for
// declared handles is validateOutputPatterns, not this function.
//
// Each row is keyed by (analysis_node_id, file_key), so re-running a node updates
// its existing rows instead of piling up duplicates.
//
// This is a deliberately thin, best-effort mirror of AddFileToDataset: it does not
// copy files or bind them to a dataset, it only records that the node produced
// them. Handles that fail to record are simply absent from the returned map.
func (c *NodeCompletionCoordinator) recordNodeOutputFiles(ctx context.Context, node *types.AnalysisNode, outputs map[string]any) map[string]string {
	fileIDs := map[string]string{}
	if c == nil || c.dataRepo == nil || node == nil || node.ID == 0 {
		return fileIDs
	}
	if len(outputs) == 0 {
		return fileIDs
	}

	handles := make([]string, 0, len(outputs))
	for handle := range outputs {
		handles = append(handles, handle)
	}
	sort.Strings(handles)

	for _, handle := range handles {
		path, fileKey, ok := resolveNodeOutputFile(outputs[handle], handle)
		if !ok {
			continue
		}
		path = resolveNodeOutputPath(node, path)
		if !isExistingFile(path) {
			// 声明为 file 的句柄如果没有落到真实存在的普通文件，登记一行指向不存在
			// 路径的 go_file 只会把坏路径传给下游（SelectAssay 会按 file id 去读），
			// 所以非文件值、目录、不存在的路径一律跳过；声明句柄是否产出的判定在
			// validateOutputPatterns。
			continue
		}

		role := DefaultNodeOutputRole
		if pattern, declared := node.OutputPatterns[handle]; declared {
			role = nodeOutputRole(pattern)
		}
		fileID, err := c.upsertNodeOutputFile(ctx, node, path, fileKey, role)
		if err != nil {
			logger.Warnf(ctx, "[NodeCompletionCoordinator] record node output file failed, analysis_id=%d node_id=%s file_key=%s path=%s err=%v",
				node.AnalysisID, node.NodeID, fileKey, path, err)
			continue
		}
		if strings.TrimSpace(fileID) != "" {
			fileIDs[handle] = fileID
		}
	}
	return fileIDs
}

// resolveNodeOutputPath places a relative output path under the node's output
// directory, so a node that registers "result.csv" in outputs.json is recorded
// against the file it actually wrote. Absolute paths are returned unchanged.
func resolveNodeOutputPath(node *types.AnalysisNode, path string) string {
	path = strings.TrimSpace(path)
	if path == "" || filepath.IsAbs(path) {
		return path
	}
	dir := node.OutputDirectory()
	if dir == "" {
		return path
	}
	return filepath.Join(dir, path)
}

// isExistingFile reports whether path names a regular file visible to this process.
func isExistingFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

// nodeOutputRole reads the role an output_patterns entry publishes its file under,
// defaulting to DefaultNodeOutputRole when the entry declares none. The role is
// the analysis_result key the consuming form item resolves via dataMap[role], so
// it mirrors the way input items declare their accepted roles. Unknown values fall
// back to DefaultNodeOutputRole because Role is an enum.
func nodeOutputRole(pattern any) types.Role {
	m, ok := pattern.(map[string]any)
	if !ok {
		return DefaultNodeOutputRole
	}
	role, _ := m["role"].(string)
	if normalized := types.NormalizeRole(role); normalized != "" {
		return normalized
	}
	return DefaultNodeOutputRole
}

// resolveNodeOutputFile extracts the on-disk path and the file key from one
// resolved output value. The value is normally {"path": ..., "key": ...}; a bare
// string is treated as the path with the declared handle as its key.
func resolveNodeOutputFile(value any, handle string) (path string, fileKey string, ok bool) {
	switch v := value.(type) {
	case string:
		path = strings.TrimSpace(v)
		if path == "" {
			return "", "", false
		}
		return path, handle, true
	case map[string]any:
		path = strings.TrimSpace(outputStringField(v, "path"))
		if path == "" {
			return "", "", false
		}
		fileKey = strings.TrimSpace(outputStringField(v, "key"))
		if fileKey == "" {
			fileKey = handle
		}
		return path, fileKey, true
	default:
		return "", "", false
	}
}

// outputStringField reads a string field from a resolved output value.
func outputStringField(fields map[string]any, key string) string {
	v, ok := fields[key]
	if !ok {
		return ""
	}
	s, _ := v.(string)
	return s
}

// upsertNodeOutputFile records one node output file, keyed by the node it belongs
// to and its file key: an existing row is re-pointed at the new path, a missing
// one is created. The pattern's role is persisted on go_file.role so the handler
// can group the file under the matching analysis_result key. It returns the
// go_file primary key id (File.ID) of the recorded row, which is the value
// SelectAssay inputs reference in `{"files": "<id>"}`.
func (c *NodeCompletionCoordinator) upsertNodeOutputFile(ctx context.Context, node *types.AnalysisNode, path, fileKey string, role types.Role) (string, error) {
	existing, err := c.dataRepo.GetFileByAnalysisNodeIDAndFileKey(ctx, node.ID, fileKey)
	fileName := fmt.Sprintf("%s (%s)", node.Name, filepath.Base(path))
	switch {
	case err == nil:
		existing.Path = path
		existing.FileName = fileName
		existing.Format = strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
		existing.Role = role
		if err := c.dataRepo.UpdateFile(ctx, existing); err != nil {
			return "", err
		}
		return strconv.FormatInt(existing.ID, 10), nil
	case errors.Is(err, gorm.ErrRecordNotFound):
		file := &types.File{
			FileName:       fileName,
			Path:           path,
			Format:         strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), "."),
			AnalysisNodeID: node.ID,
			FileKey:        fileKey,
			Role:           role,
			Storage:        "LOCAL",
		}
		if err := c.dataRepo.CreateFile(ctx, file); err != nil {
			return "", err
		}
		// CreateFile runs the BeforeCreate hook, which fills the primary key on
		// the passed struct, so file.ID is populated here.
		return strconv.FormatInt(file.ID, 10), nil
	default:
		return "", err
	}
}

// nodeRunDurationSecondsForContainer 返回节点本次运行耗时（秒）。
//
// 容器实例记录了起止时间时以容器真实运行时长为准；否则退回节点 started_at -> now。
// 两者都没有时返回 0（例如事件丢失、节点从未真正运行）。
func nodeRunDurationSecondsForContainer(node *types.AnalysisNode, inst *types.ContainerInstance, now time.Time) int64 {
	if inst != nil && inst.StartedAt != nil && inst.FinishedAt != nil {
		return nodeRunDurationSeconds(*inst.StartedAt, *inst.FinishedAt)
	}
	if node != nil && node.StartedAt != nil {
		return nodeRunDurationSeconds(*node.StartedAt, now)
	}
	return 0
}

// nodeRunDurationSeconds 把起止时间换算成非负的秒数。
func nodeRunDurationSeconds(start, finish time.Time) int64 {
	d := finish.Sub(start)
	if d <= 0 {
		return 0
	}
	return int64(d / time.Second)
}

func containerInstanceID(inst *types.ContainerInstance) int64 {
	if inst == nil {
		return 0
	}
	return inst.ID
}

// containerRanFor renders how long the container was observed running, for logs.
//
// "unobserved" (no started_at) and a near-zero duration are the fingerprints of a
// terminal event that cannot have come from the container executing its script: the
// instance either never reached running state, or the exit was reported at the same
// instant its start was compensated. Both point at the runtime event, not at the
// node's outputs.
func containerRanFor(inst *types.ContainerInstance) string {
	if inst == nil || inst.StartedAt == nil {
		return "unobserved"
	}
	if inst.FinishedAt == nil {
		return "unknown(finished_at not set)"
	}
	return inst.FinishedAt.Sub(*inst.StartedAt).Round(time.Millisecond).String()
}

// formatContainerExitCode renders a container instance's exit code for logs.
// "none" means the runtime never reported one, which is itself a useful fact: a
// terminal event that arrived without an exit code (for example a stop request or
// a workload that was deleted) looks very different from a real process exit.
func formatContainerExitCode(inst *types.ContainerInstance) string {
	if inst == nil || inst.ExitCode == nil {
		return "none"
	}
	return strconv.Itoa(*inst.ExitCode)
}

func defaultContainerOutputs(inst *types.ContainerInstance) map[string]any {
	outputs := map[string]any{}
	if inst == nil {
		return outputs
	}
	outputs["container_instance_id"] = inst.ID
	outputs["container_runtime_id"] = inst.RuntimeID
	outputs["container_ip"] = inst.IPAddress
	outputs["container_status"] = string(inst.Status)
	outputs["container_owner_type"] = string(inst.OwnerType)
	outputs["container_owner_id"] = inst.OwnerID
	if inst.ExitCode != nil {
		outputs["container_exit_code"] = *inst.ExitCode
	}
	return outputs
}

func (c *NodeCompletionCoordinator) resolveNodeStatus(node *types.AnalysisNode, inst *types.ContainerInstance) (string, int, string, bool) {
	if inst == nil {
		return "", 0, "", false
	}

	exitCode := 0
	if inst.ExitCode != nil {
		exitCode = *inst.ExitCode
	}

	switch strings.TrimSpace(strings.ToLower(string(inst.Status))) {
	case string(types.ContainerFailed):
		if exitCode == 0 {
			exitCode = 1
		}
		return StatusFailed, exitCode, fmt.Sprintf("container execution failed (exit_code=%d)", exitCode), true
	case string(types.ContainerStopped), string(types.ContainerExited):
		if node != nil && strings.EqualFold(strings.TrimSpace(node.Status), StatusStopping) {
			return StatusStopped, 0, "node stopped by user", true
		}
		if exitCode == 0 {
			return StatusDone, 0, "", true
		}
		return StatusFailed, exitCode, fmt.Sprintf("container exited with non-zero code (%d)", exitCode), true
	default:
		return "", 0, "", false
	}
}

func (c *NodeCompletionCoordinator) isContainerTerminal(status types.ContainerStatus) bool {
	switch strings.TrimSpace(strings.ToLower(string(status))) {
	case string(types.ContainerStopped), string(types.ContainerFailed), string(types.ContainerExited):
		return true
	default:
		return false
	}
}

// func (c *NodeCompletionCoordinator) runCleanup(ctx context.Context, node *types.AnalysisNode) {
// 	if c.cleanup == nil || node == nil {
// 		return
// 	}
// 	c.cleanup(ctx, node)
// }

func (c *NodeCompletionCoordinator) publishNodeResult(node *types.AnalysisNode, status string, exitCode int, errorMessage string) {
	if node == nil {
		return
	}
	eventName := EventNodeCompleted
	if strings.EqualFold(status, StatusFailed) {
		eventName = EventNodeFailed
	}
	payload := map[string]any{
		"status":    status,
		"exit_code": exitCode,
	}
	if strings.TrimSpace(errorMessage) != "" {
		payload["error"] = errorMessage
	}
	if c.bus != nil {
		c.bus.Publish(RuntimeEvent{
			Name:           eventName,
			AnalysisID:     node.AnalysisID,
			AnalysisNodeID: node.ID,
			NodeID:         node.NodeID,
			OccurredAt:     time.Now().UTC(),
			Payload:        payload,
		})
	}
}

func (c *NodeCompletionCoordinator) cleanupOrphanContainer(ctx context.Context, inst *types.ContainerInstance, source string, reason string) {
	if inst == nil {
		return
	}
	if c.containerOps == nil {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] orphan container detected but container cleanup is disabled, source=%s instance_id=%d runtime_id=%s owner_id=%d reason=%s", source, inst.ID, inst.RuntimeID, inst.OwnerID, reason)
		return
	}
	if err := c.containerOps.Delete(ctx, inst.ID); err != nil {
		logger.Warnf(ctx, "[NodeCompletionCoordinator] cleanup orphan container failed, source=%s instance_id=%d runtime_id=%s owner_id=%d reason=%s err=%v", source, inst.ID, inst.RuntimeID, inst.OwnerID, reason, err)
		return
	}
	logger.Infof(ctx, "[NodeCompletionCoordinator] cleaned orphan container, source=%s instance_id=%d runtime_id=%s owner_id=%d reason=%s", source, inst.ID, inst.RuntimeID, inst.OwnerID, reason)
}
