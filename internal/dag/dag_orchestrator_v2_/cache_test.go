package orchestratorv2

import (
	"testing"

	dagruntime "github.com/biox-dev/gobrave/internal/dag"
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

func TestScriptFingerprintPolicy(t *testing.T) {
	existing := &types.AnalysisNode{
		NodeID:      "a1",
		Status:      dagruntime.StatusDone,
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
	existing := &types.AnalysisNode{NodeID: "a1", Status: dagruntime.StatusDone, ScriptMD5: "aaa", ParamsMD5: "bbb", IOSchemaMD5: "ccc"}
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
	statuses := []string{dagruntime.StatusFailed, dagruntime.StatusStopped, dagruntime.StatusSkipped, "", dagruntime.StatusPending}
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
	existing := &types.AnalysisNode{NodeID: "a1", Status: dagruntime.StatusDone}
	if decision := (ReuseExistingPolicy{}).Decide(CacheFacts{Existing: existing}); decision.Rerun {
		t.Fatalf("successful node must be reused, got %+v", decision)
	}
	existing = &types.AnalysisNode{NodeID: "a1", Status: dagruntime.StatusReady, CacheHit: true}
	if decision := (ReuseExistingPolicy{}).Decide(CacheFacts{Existing: existing}); decision.Rerun {
		t.Fatalf("cache hit must be reused, got %+v", decision)
	}
}

// TestRerunAllPolicyKeepsSuccessfulNodes pins the graph-level nature of rerun_all: the
// persisted graph reset happens in the run preparation step, so a node that is still
// persisted (the resume path) is reused instead of being re-queued on every reconcile.
func TestRerunAllPolicyKeepsSuccessfulNodes(t *testing.T) {
	existing := &types.AnalysisNode{NodeID: "a1", Status: dagruntime.StatusDone}
	if decision := (RerunAllPolicy{}).Decide(CacheFacts{Existing: existing}); decision.Rerun {
		t.Fatalf("a successful node must be reused, got %+v", decision)
	}
}

func TestRetryPolicies(t *testing.T) {
	if (NoRetryPolicy{}).ShouldRetry(&types.AnalysisNode{Retry: 0, MaxRetry: 5}) {
		t.Fatal("the default policy must never retry")
	}
	maxRetry := MaxRetryPolicy{}
	if !maxRetry.ShouldRetry(&types.AnalysisNode{Retry: 0, MaxRetry: 2}) {
		t.Fatal("expected a first retry")
	}
	if maxRetry.ShouldRetry(&types.AnalysisNode{Retry: 2, MaxRetry: 2}) {
		t.Fatal("expected the retry budget to be exhausted")
	}
}

func TestMergeUpstreamInputsHonoursFanIn(t *testing.T) {
	spec := &NodeSpec{
		NodeID: "b1",
		InputsPatterns: types.JSONMap{
			"in": map[string]any{"multiple": true},
		},
		ResolvedInputs: types.JSONMap{},
	}
	resolved := cloneJSONMap(spec.ResolvedInputs)

	upstream := map[string]*types.AnalysisNode{
		"a1": {NodeID: "a1", Status: dagruntime.StatusDone, ResolvedOutputs: types.JSONMap{"out": "v1"}},
		"a2": {NodeID: "a2", Status: dagruntime.StatusDone, ResolvedOutputs: types.JSONMap{"out": "v2"}},
		"a3": {NodeID: "a3", Status: dagruntime.StatusFailed},
	}
	incoming := []*EdgeSpec{
		{SourceNode: "a1", SourceHandle: "out", TargetNode: "b1", TargetHandle: "in"},
		{SourceNode: "a2", SourceHandle: "out", TargetNode: "b1", TargetHandle: "in"},
		{SourceNode: "a3", SourceHandle: "out", TargetNode: "b1", TargetHandle: "in"},
	}

	mergeUpstreamInputs(spec, resolved, incoming, upstream)

	values, ok := resolved["in"].([]any)
	if !ok || len(values) != 2 {
		t.Fatalf("expected two fan-in values, got %#v", resolved["in"])
	}
	if values[0] != "v1" || values[1] != "v2" {
		t.Fatalf("unexpected fan-in payload %#v", values)
	}
}
