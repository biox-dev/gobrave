package dag

import (
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
)

func TestCachePolicyRegistryResolvesEveryCacheType(t *testing.T) {
	registry := NewCachePolicyRegistry()

	cases := []struct {
		cacheType int
		want      string
	}{
		{types.CacheTypeReuseExistingNode, "reuse_existing"},
		{types.CacheTypeReuseWhenScriptUnchanged, "reuse_when_script_unchanged"},
		{types.CacheTypeReuseWhenScriptAndParamsUnchanged, "reuse_when_script_and_params_unchanged"},
		{types.CacheTypeRerunAll, "rerun_all"},
		{9999, "reuse_existing"},
	}
	for _, testCase := range cases {
		if got := registry.Resolve(testCase.cacheType).Name(); got != testCase.want {
			t.Fatalf("cache type %d resolved to %q, want %q", testCase.cacheType, got, testCase.want)
		}
	}
}

func TestCachePolicyRegistryShouldResetGraph(t *testing.T) {
	registry := NewCachePolicyRegistry()

	if !registry.ShouldResetGraph(types.CacheTypeRerunAll) {
		t.Fatal("rerun_all must reset the persisted graph")
	}
	for _, cacheType := range []int{
		types.CacheTypeReuseExistingNode,
		types.CacheTypeReuseWhenScriptUnchanged,
		types.CacheTypeReuseWhenScriptAndParamsUnchanged,
		9999,
	} {
		if registry.ShouldResetGraph(cacheType) {
			t.Fatalf("cache type %d must keep the persisted graph", cacheType)
		}
	}
}

func TestScriptFingerprintPolicy(t *testing.T) {
	existing := &types.AnalysisNode{
		NodeID:      "a1",
		Status:      types.AnalysisNodeStatusDone,
		ScriptMD5:   "aaa",
		ParamsMD5:   "bbb",
		IOSchemaMD5: "ccc",
	}

	policy := ScriptFingerprintPolicy{}
	if !policy.RequiresFingerprint() {
		t.Fatal("the script policy needs fingerprints")
	}
	if decision := policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "aaa"}); decision.Rerun {
		t.Fatalf("unchanged script must be reused, got %+v", decision)
	}
	decision := policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "zzz"})
	if !decision.Rerun || decision.Reason != "script changed" {
		t.Fatalf("changed script must rerun, got %+v", decision)
	}
	// Params are ignored by this policy.
	if decision := policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "aaa", ProbeParamsMD5: "zzz"}); decision.Rerun {
		t.Fatalf("params must be ignored, got %+v", decision)
	}
}

func TestScriptAndParamsFingerprintPolicy(t *testing.T) {
	existing := &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusDone, ScriptMD5: "aaa", ParamsMD5: "bbb", IOSchemaMD5: "ccc"}
	policy := ScriptAndParamsFingerprintPolicy{}

	decision := policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "zzz", ProbeParamsMD5: "zzz", ProbeIOSchemaMD5: "ccc"})
	if !decision.Rerun || decision.Reason != "script and params changed" {
		t.Fatalf("unexpected decision %+v", decision)
	}
	decision = policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "aaa", ProbeParamsMD5: "zzz", ProbeIOSchemaMD5: "ccc"})
	if !decision.Rerun || decision.Reason != "params changed" {
		t.Fatalf("unexpected decision %+v", decision)
	}
	// io_schema 与 params 作为整体比较：io_schema 变化同样算 params 变化。
	decision = policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "aaa", ProbeParamsMD5: "bbb", ProbeIOSchemaMD5: "zzz"})
	if !decision.Rerun || decision.Reason != "params changed" {
		t.Fatalf("changed io_schema must rerun, got %+v", decision)
	}
	if decision = policy.Decide(CacheFacts{Existing: existing, ProbeScriptMD5: "aaa", ProbeParamsMD5: "bbb", ProbeIOSchemaMD5: "ccc"}); decision.Rerun {
		t.Fatalf("identical fingerprints must reuse, got %+v", decision)
	}
}

func TestPoliciesRerunNodesWithoutReusableResult(t *testing.T) {
	statuses := []types.AnalysisNodeStatus{types.AnalysisNodeStatusFailed, types.AnalysisNodeStatusStopped, types.AnalysisNodeStatusSkipped, "", types.AnalysisNodeStatusPending}
	for _, status := range statuses {
		existing := &types.AnalysisNode{NodeID: "a1", Status: status, ScriptMD5: "aaa", ParamsMD5: "bbb", IOSchemaMD5: "ccc"}
		facts := CacheFacts{Existing: existing, ProbeScriptMD5: "aaa", ProbeParamsMD5: "bbb", ProbeIOSchemaMD5: "ccc"}

		for _, policy := range []CachePolicy{
			ReuseExistingPolicy{},
			RerunAllPolicy{},
			ScriptFingerprintPolicy{},
			ScriptAndParamsFingerprintPolicy{},
		} {
			if decision := policy.Decide(facts); !decision.Rerun {
				t.Fatalf("policy %s must rerun a %q node, got %+v", policy.Name(), status, decision)
			}
		}
	}
}

func TestReusePolicyKeepsSuccessfulNodes(t *testing.T) {
	existing := &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusDone}
	if decision := (ReuseExistingPolicy{}).Decide(CacheFacts{Existing: existing}); decision.Rerun {
		t.Fatalf("successful node must be reused, got %+v", decision)
	}
	existing = &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusReady, CacheHit: true}
	if decision := (ReuseExistingPolicy{}).Decide(CacheFacts{Existing: existing}); decision.Rerun {
		t.Fatalf("cache hit must be reused, got %+v", decision)
	}
}

// TestRerunAllPolicyIsGraphLevelOnly pins what rerun_all means per node.
//
// The analysis-level answer stays "reset the persisted graph before the run". Per node -
// which only happens for a node that survived that reset, i.e. the resume path - it keeps
// whatever is reusable. The reconciler re-decides every persisted node on every pass, so
// an unconditional rerun here would re-queue each successful node forever.
func TestRerunAllPolicyIsGraphLevelOnly(t *testing.T) {
	registry := NewCachePolicyRegistry()
	if !registry.ShouldResetGraph(types.CacheTypeRerunAll) {
		t.Fatal("rerun_all must still reset the persisted graph")
	}

	policy := RerunAllPolicy{}
	if !policy.ResetsGraph() {
		t.Fatal("rerun_all must declare its graph reset")
	}
	if decision := policy.Decide(CacheFacts{Existing: &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusDone}}); decision.Rerun {
		t.Fatalf("a successful node must be reused, got %+v", decision)
	}
	if decision := policy.Decide(CacheFacts{}); decision.Rerun {
		t.Fatalf("a node-less decision must not ask for a rerun, got %+v", decision)
	}
	// A node without a result must still become runnable again: that is how a demoted or
	// resumed node is re-dispatched.
	if decision := policy.Decide(CacheFacts{Existing: &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusPending}}); !decision.Rerun {
		t.Fatalf("a pending node must be rerun, got %+v", decision)
	}
	if decision := policy.Decide(CacheFacts{Existing: &types.AnalysisNode{NodeID: "a1", Status: types.AnalysisNodeStatusFailed}}); !decision.Rerun {
		t.Fatalf("a failed node must be rerun, got %+v", decision)
	}
}
