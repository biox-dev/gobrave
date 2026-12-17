package orchestratorv2

import (
	"strings"
	"sync"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
	"github.com/biox-dev/gobrave/internal/types"
)

// CacheFacts is the immutable input of a cache policy decision.
type CacheFacts struct {
	// CacheType is analysis.cache_type.
	CacheType int
	// Spec is the freshly compiled template.
	Spec *NodeSpec
	// Existing is the persisted node being evaluated.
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

// ReuseExistingPolicy keeps whatever is persisted (types.CacheTypeReuseExistingNode).
type ReuseExistingPolicy struct{}

// Name implements CachePolicy.
func (ReuseExistingPolicy) Name() string { return "reuse_existing" }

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
// graph before the run (see the run preparation step in run.go), so every node is
// materialized from scratch.
//
// Per node there is therefore nothing left to disable, and Decide keeps whatever result
// is reusable - exactly like ReuseExistingPolicy. A node can only still be persisted
// when that reset was deliberately skipped, which is precisely the resume path, where a
// restart must not turn into a full rerun from scratch.
//
// Answering "rerun" unconditionally here livelocks a run: the reconciler re-decides
// every persisted node on every pass, including the nodes this very run has just
// completed, so each success is immediately flipped back to ready and the graph never
// reaches a terminal state.
type RerunAllPolicy struct{}

// Name implements CachePolicy.
func (RerunAllPolicy) Name() string { return "rerun_all" }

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
	status := normaliseStatus(node.Status)
	if status == "" || status == dagruntime.StatusPending {
		return CacheDecision{Rerun: true, Reason: "node has no execution state"}, true
	}
	if dagruntime.IsTerminalStatus(status) && !isSuccessNode(node) {
		return CacheDecision{Rerun: true, Reason: "previous execution did not succeed"}, true
	}
	return CacheDecision{}, false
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
