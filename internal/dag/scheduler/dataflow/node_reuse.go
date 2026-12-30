package dataflow

import (
	"context"
	"strings"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/dag/nodebuild"
	"github.com/biox-dev/gobrave/internal/logger"
	"github.com/biox-dev/gobrave/internal/types"
)

// decideExistingInstance applies the shared cache policy to a persisted instance
// matched by identity.
//
// It turns V3 reuse from "same input hash therefore always reuse" into a
// fingerprint-aware decision: with cache types 3/4 a node whose generated
// run.sh / params.json changed is reset to ready and dispatched again instead of
// silently serving a stale result. Policies that do not compare fingerprints
// (reuse_existing / rerun_all) also decide from the persisted row alone, but a
// rerun still probes so the reset persists freshly pulled inputs.
//
// The returned bool reports whether the instance must be dispatched (rerun); the
// returned node is always the persisted row to use.
func (r *persistentDataflowRuntime) decideExistingInstance(ctx context.Context, payload *DataflowAnalysisNodePersistParams, existing *types.AnalysisNode) (bool, *types.AnalysisNode, error) {
	if r == nil || existing == nil || payload == nil {
		return false, existing, nil
	}
	// A node still owned by an in-flight dispatch must never be reset: the submit is
	// a duplicate of an instance this run is already executing.
	if isDataflowInFlightStatus(existing.Status.Canonical()) {
		return false, existing, nil
	}

	analysis, err := r.repo.GetAnalysisByID(ctx, payload.AnalysisID)
	if err != nil {
		return false, existing, err
	}
	cacheType := 0
	if analysis != nil {
		cacheType = analysis.CacheType
	}

	policy := r.cachePolicies.Resolve(cacheType)
	if !policy.RequiresFingerprint() {
		decision := policy.Decide(dagruntime.CacheFacts{CacheType: cacheType, Existing: existing})
		if !decision.Rerun {
			return false, existing, nil
		}
		// The rerun reset below persists probe.ResolvedInputs, and the probe is the
		// only step that rebuilds the inputs from the freshly compiled payload (the
		// payload carries the upstream outputs the kernel resolved this run). A
		// downstream persisted while its upstream had not succeeded yet (e.g.
		// materialized as skipped after an upstream failure) carries the stale
		// snapshot taken at that moment; resetting it against the persisted row
		// alone would rerun it against inputs that never received the upstream
		// output. The decision itself stays fingerprint-free, and a probe failure
		// degrades to the persisted node: probing must never fail the run.
		probe, err := r.buildReuseProbe(ctx, payload, existing)
		if err != nil {
			logger.Warnf(ctx,
				"[DataflowDagOrchestratorV3] build reuse probe failed for a fingerprint-free rerun, fall back to persisted node, analysis_id=%d node_id=%s err=%v",
				payload.AnalysisID,
				payload.NodeID,
				err,
			)
			probe = nil
		}
		if probe == nil {
			probe = existing
		}
		return true, existing, r.resetExistingNodeForRerun(ctx, existing, probe, decision.Reason)
	}

	probe, err := r.buildReuseProbe(ctx, payload, existing)
	if err != nil {
		return false, existing, err
	}
	if probe == nil {
		return false, existing, nil
	}
	if r.fingerprinter == nil {
		// Without a fingerprinter the fingerprints cannot be trusted; fall back to
		// reuse rather than rerunning on an unverifiable decision.
		logger.Warnf(ctx,
			"[DataflowDagOrchestratorV3] cache policy %s needs fingerprints but no fingerprinter is configured, keep persisted node, analysis_id=%d node_id=%s",
			policy.Name(),
			payload.AnalysisID,
			payload.NodeID,
		)
		return false, existing, nil
	}
	if err := r.fingerprinter.Fingerprint(ctx, probe); err != nil {
		return false, existing, err
	}

	decision := policy.Decide(dagruntime.CacheFacts{
		CacheType:        cacheType,
		Existing:         existing,
		ProbeScriptMD5:   probe.ScriptMD5,
		ProbeParamsMD5:   probe.ParamsMD5,
		ProbeIOSchemaMD5: probe.IOSchemaMD5,
	})
	if !decision.Rerun {
		return false, existing, nil
	}
	return true, existing, r.resetExistingNodeForRerun(ctx, existing, probe, decision.Reason)
}

// buildReuseProbe rebuilds the node payload from the current process definition so
// the fingerprint policies can compare what would run now against what is
// persisted.
func (r *persistentDataflowRuntime) buildReuseProbe(ctx context.Context, payload *DataflowAnalysisNodePersistParams, existing *types.AnalysisNode) (*types.AnalysisNode, error) {
	if existing == nil || payload == nil {
		return nil, nil
	}
	script, err := r.workflowRepo.GetScriptByScriptID(ctx, r.projectID, strings.TrimSpace(payload.ScriptID))
	if err != nil {
		return nil, err
	}
	analysis, err := r.repo.GetAnalysisByID(ctx, payload.AnalysisID)
	if err != nil {
		return nil, err
	}
	// Probe keeps the persisted identity and workspace while rewriting the volatile
	// fields from the freshly compiled template, so the fingerprint describes the
	// artifacts a rerun would actually produce.
	probe, err := nodebuild.Probe(nodebuild.ProbeRequest{
		Analysis: analysis,
		Spec:     buildNodeSpec(script, payload),
		Existing: existing,
	})
	if err != nil {
		// Probing must never fail the run: fall back to the persisted node so the
		// policy decides from the stored row alone.
		logger.Warnf(ctx,
			"[DataflowDagOrchestratorV3] build reuse probe failed, fall back to persisted node, analysis_id=%d node_id=%s err=%v",
			payload.AnalysisID,
			payload.NodeID,
			err,
		)
		return existing, nil
	}
	probe.Status = types.AnalysisNodeStatusReady
	// 目录由 base_dir + 主键推导，探针只用于指纹对比，无需补路径。
	return probe, nil
}

// resetExistingNodeForRerun rewrites a persisted node with the probed artifacts and
// puts it back to ready so the runtime can claim and dispatch it again. It mirrors
// the reset onto the in-memory row so the caller dispatches the refreshed definition.
func (r *persistentDataflowRuntime) resetExistingNodeForRerun(ctx context.Context, existing, probe *types.AnalysisNode, reason string) error {
	if existing == nil || probe == nil {
		return nil
	}
	if strings.TrimSpace(existing.AnalysisNodeID) == "" {
		return nil
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "node cache invalidated"
	}
	if err := r.repo.UpdateAnalysisNodeByAnalysisNodeID(ctx, existing.AnalysisNodeID, map[string]any{
		"node_name":                probe.Name,
		"sample_id":                probe.SampleID,
		"script_id":                probe.ScriptID,
		"inputs_patterns":          probe.InputsPatterns,
		"resolved_inputs":          probe.ResolvedInputs,
		"output_patterns":          probe.OutputPatterns,
		"resolved_outputs":         types.JSONMap{},
		"output_file_ids":          types.JSONMap{},
		"status":                   types.AnalysisNodeStatusReady,
		"cache_hit":                false,
		"script_md5":               probe.ScriptMD5,
		"params_md5":               probe.ParamsMD5,
		"io_schema_md5":            probe.IOSchemaMD5,
		"rerun_reason":             reason,
		"error_message":            "",
		"exit_code":                0,
		"duration_seconds":         0,
		"output_validation_errors": types.JSONSlice{},
	}); err != nil {
		return err
	}

	existing.Name = probe.Name
	existing.SampleID = probe.SampleID
	existing.ScriptID = probe.ScriptID
	existing.InputsPatterns = probe.InputsPatterns
	existing.ResolvedInputs = probe.ResolvedInputs
	existing.OutputPatterns = probe.OutputPatterns
	existing.ResolvedOutputs = types.JSONMap{}
	existing.OutputFileIDs = types.JSONMap{}
	existing.ScriptMD5 = probe.ScriptMD5
	existing.ParamsMD5 = probe.ParamsMD5
	existing.IOSchemaMD5 = probe.IOSchemaMD5
	existing.RerunReason = reason
	existing.ErrorMessage = ""
	existing.ExitCode = 0
	existing.DurationSeconds = 0
	existing.OutputValidationErrors = types.JSONSlice{}
	existing.CacheHit = false
	existing.Status = types.AnalysisNodeStatusReady
	return nil
}

// isDataflowInFlightStatus reports whether a persisted node is currently owned by
// an active dispatch and therefore must not be reset for a rerun.
func isDataflowInFlightStatus(status types.AnalysisNodeStatus) bool {
	switch status.Canonical() {
	case types.AnalysisNodeStatusSubmitted, types.AnalysisNodeStatusRunning, types.AnalysisNodeStatusStopping:
		return true
	default:
		return false
	}
}
