package dag

import (
	"strings"
	"sync"

	"github.com/biox-dev/gobrave/internal/types"
)

// This file holds the scheduler-agnostic cache policy behind analysis.cache_type.
//
// It is shared by every DAG scheduler (dynamic V2, dataflow V3, ...) so a change
// to what a cache type means is made once. The policy only depends on the
// persisted node plus optional artifact fingerprints; it performs no I/O and
// holds no scheduler state, so the same registry can be reused across runs.
//
// A scheduler is responsible for the parts the policy deliberately does not own:
// clearing a persisted graph for rerun_all, materializing fingerprints for the
// fingerprint policies, and re-materializing a node the policy asked to rerun.

// CacheFacts is the immutable input of a cache policy decision.
type CacheFacts struct {
	// CacheType is the analysis cache_type that selected the policy.
	CacheType int
	// Existing is the node persisted by a previous run.
	Existing *types.AnalysisNode
	// ProbeScriptMD5 is the fingerprint of the script main file that would run now.
	// It is only populated when the policy asks for a fingerprint.
	ProbeScriptMD5 string
	// ProbeParamsMD5 is the fingerprint of the params payload that would be used.
	ProbeParamsMD5 string
	// ProbeIOSchemaMD5 is the fingerprint of the script io_schema.json that would be used.
	ProbeIOSchemaMD5 string
}

// CacheDecision tells the reconciler whether the existing node must rerun.
type CacheDecision struct {
	// Rerun requests re-materialization of the node as ready.
	Rerun bool
	// Reason is persisted on the node for observability.
	Reason string
}

// CachePolicy is the Strategy implementation behind analysis.cache_type.
//
// Implementations must be stateless (they may be shared across runs) and must
// not perform I/O: the reconciler prepares fingerprints and hands them over.
type CachePolicy interface {
	// Name is a stable identifier used in logs and diagnostics.
	Name() string
	// ResetsGraph reports whether this cache type invalidates the whole persisted
	// graph before a run.
	//
	// It is the analysis-level half of a cache type, and the only place a reset may be
	// requested from: Decide below is always called with a node that survived that
	// reset, so a per-node rerun answer can never be mistaken for a graph-level one.
	ResetsGraph() bool
	// RequiresFingerprint reports whether Decide needs the probe fingerprints.
	RequiresFingerprint() bool
	// Decide returns the rerun decision for an already persisted node.
	Decide(facts CacheFacts) CacheDecision
}

// CachePolicyRegistry resolves a CachePolicy per analysis cache type.
type CachePolicyRegistry struct {
	mu       sync.RWMutex
	policies map[int]CachePolicy
	fallback CachePolicy
}

// NewCachePolicyRegistry builds the default registry covering every cache type
// declared in types.AnalysisWorkflow.
func NewCachePolicyRegistry() *CachePolicyRegistry {
	registry := &CachePolicyRegistry{
		policies: make(map[int]CachePolicy),
		// Unknown cache types are treated as "reuse whatever exists".
		fallback: ReuseExistingPolicy{},
	}
	registry.Register(types.CacheTypeReuseExistingNode, ReuseExistingPolicy{})
	registry.Register(types.CacheTypeReuseWhenScriptUnchanged, ScriptFingerprintPolicy{})
	registry.Register(types.CacheTypeReuseWhenScriptAndParamsUnchanged, ScriptAndParamsFingerprintPolicy{})
	registry.Register(types.CacheTypeRerunAll, RerunAllPolicy{})
	return registry
}

// Register binds a policy to a cache type, replacing any previous entry.
func (r *CachePolicyRegistry) Register(cacheType int, policy CachePolicy) {
	if r == nil || policy == nil {
		return
	}
	r.mu.Lock()
	r.policies[cacheType] = policy
	r.mu.Unlock()
}

// Resolve returns the policy for cacheType, falling back to the safe default.
func (r *CachePolicyRegistry) Resolve(cacheType int) CachePolicy {
	if r == nil {
		return ReuseExistingPolicy{}
	}
	r.mu.RLock()
	policy, ok := r.policies[cacheType]
	r.mu.RUnlock()
	if ok && policy != nil {
		return policy
	}
	return r.fallback
}

// ShouldResetGraph reports whether cacheType invalidates the whole persisted
// graph before a run.
//
// It is the analysis-level counterpart of the per-node policies: only rerun_all
// resets the graph, while every reuse policy keeps it and defers its decision to
// per-node reuse time.
func (r *CachePolicyRegistry) ShouldResetGraph(cacheType int) bool {
	return r.Resolve(cacheType).ResetsGraph()
}

// ReuseExistingPolicy keeps whatever is persisted (types.CacheTypeReuseExistingNode).
type ReuseExistingPolicy struct{}

// Name implements CachePolicy.
func (ReuseExistingPolicy) Name() string { return "reuse_existing" }

// ResetsGraph implements CachePolicy.
func (ReuseExistingPolicy) ResetsGraph() bool { return false }

// RequiresFingerprint implements CachePolicy.
func (ReuseExistingPolicy) RequiresFingerprint() bool { return false }

// Decide implements CachePolicy.
func (ReuseExistingPolicy) Decide(facts CacheFacts) CacheDecision {
	if decision, rerun := rerunWhenNotReusable(facts.Existing); rerun {
		return decision
	}
	return CacheDecision{}
}

// RerunAllPolicy implements types.CacheTypeRerunAll.
//
// rerun_all is an analysis-level strategy: it is expressed by resetting the persisted
// graph before the run (ResetsGraph), so every node is materialized from scratch.
//
// Per node there is therefore nothing left to disable, and Decide keeps whatever result
// is reusable - exactly like ReuseExistingPolicy. A node can only still be persisted
// when the reset was deliberately skipped, which is precisely the resume path, where a
// restart must not turn into a full rerun from scratch.
//
// Answering "rerun" unconditionally here livelocks a run: the reconciler re-decides
// every persisted node on every pass, including the nodes this very run has just
// completed, so each success is immediately flipped back to ready and the graph never
// reaches a terminal state.
type RerunAllPolicy struct{}

// Name implements CachePolicy.
func (RerunAllPolicy) Name() string { return "rerun_all" }

// ResetsGraph implements CachePolicy.
func (RerunAllPolicy) ResetsGraph() bool { return true }

// RequiresFingerprint implements CachePolicy.
func (RerunAllPolicy) RequiresFingerprint() bool { return false }

// Decide implements CachePolicy.
func (RerunAllPolicy) Decide(facts CacheFacts) CacheDecision {
	return ReuseExistingPolicy{}.Decide(facts)
}

// ScriptFingerprintPolicy reruns when the generated run script changed
// (types.CacheTypeReuseWhenScriptUnchanged).
type ScriptFingerprintPolicy struct{}

// Name implements CachePolicy.
func (ScriptFingerprintPolicy) Name() string { return "reuse_when_script_unchanged" }

// ResetsGraph implements CachePolicy.
func (ScriptFingerprintPolicy) ResetsGraph() bool { return false }

// RequiresFingerprint implements CachePolicy.
func (ScriptFingerprintPolicy) RequiresFingerprint() bool { return true }

// Decide implements CachePolicy.
func (ScriptFingerprintPolicy) Decide(facts CacheFacts) CacheDecision {
	if decision, rerun := rerunWhenNotReusable(facts.Existing); rerun {
		return decision
	}
	if !sameFingerprint(facts.ProbeScriptMD5, scriptMD5Of(facts.Existing)) {
		return CacheDecision{Rerun: true, Reason: "script changed"}
	}
	return CacheDecision{}
}

// ScriptAndParamsFingerprintPolicy reruns when either the generated run script
// or the params payload changed
// (types.CacheTypeReuseWhenScriptAndParamsUnchanged).
type ScriptAndParamsFingerprintPolicy struct{}

// Name implements CachePolicy.
func (ScriptAndParamsFingerprintPolicy) Name() string {
	return "reuse_when_script_and_params_unchanged"
}

// ResetsGraph implements CachePolicy.
func (ScriptAndParamsFingerprintPolicy) ResetsGraph() bool { return false }

// RequiresFingerprint implements CachePolicy.
func (ScriptAndParamsFingerprintPolicy) RequiresFingerprint() bool { return true }

// Decide implements CachePolicy.
func (ScriptAndParamsFingerprintPolicy) Decide(facts CacheFacts) CacheDecision {
	if decision, rerun := rerunWhenNotReusable(facts.Existing); rerun {
		return decision
	}

	scriptChanged := !sameFingerprint(facts.ProbeScriptMD5, scriptMD5Of(facts.Existing))
	// params.json 与 io_schema.json 分开计算指纹，比较时视为同一个整体：
	// 任一变化都算 params 变化。
	paramsChanged := !sameFingerprint(facts.ProbeParamsMD5, paramsMD5Of(facts.Existing)) ||
		!sameFingerprint(facts.ProbeIOSchemaMD5, ioSchemaMD5Of(facts.Existing))

	switch {
	case scriptChanged && paramsChanged:
		return CacheDecision{Rerun: true, Reason: "script and params changed"}
	case scriptChanged:
		return CacheDecision{Rerun: true, Reason: "script changed"}
	case paramsChanged:
		return CacheDecision{Rerun: true, Reason: "params changed"}
	default:
		return CacheDecision{}
	}
}

// rerunWhenNotReusable forces a rerun for nodes that have no reusable result.
//
// Only successful nodes are eligible for cache reuse; a node left running, or
// terminated without success by a previous run, must be executed again.
func rerunWhenNotReusable(node *types.AnalysisNode) (CacheDecision, bool) {
	if node == nil {
		return CacheDecision{}, false
	}
	status := normaliseNodeStatus(node)
	if status == "" || status == types.AnalysisNodeStatusPending {
		return CacheDecision{Rerun: true, Reason: "node has no execution state"}, true
	}
	if IsTerminalStatus(status) && !isSuccessNodeStatus(node) {
		return CacheDecision{Rerun: true, Reason: "previous execution did not succeed"}, true
	}
	return CacheDecision{}, false
}

// normaliseNodeStatus lowercases and trims a persisted node status.
func normaliseNodeStatus(node *types.AnalysisNode) types.AnalysisNodeStatus {
	if node == nil {
		return ""
	}
	return node.Status.Canonical()
}

// sameFingerprint compares two MD5 digests tolerantly (blank equals blank).
func sameFingerprint(left, right string) bool {
	return strings.TrimSpace(left) == strings.TrimSpace(right)
}

func scriptMD5Of(node *types.AnalysisNode) string {
	if node == nil {
		return ""
	}
	return node.ScriptMD5
}

func paramsMD5Of(node *types.AnalysisNode) string {
	if node == nil {
		return ""
	}
	return node.ParamsMD5
}

func ioSchemaMD5Of(node *types.AnalysisNode) string {
	if node == nil {
		return ""
	}
	return node.IOSchemaMD5
}
