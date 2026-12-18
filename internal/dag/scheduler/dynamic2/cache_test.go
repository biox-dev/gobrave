package dynamic2

import (
	"testing"

	"github.com/biox-dev/gobrave/internal/types"
)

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

func TestDefaultOptionsUseSharedCachePolicies(t *testing.T) {
	options := defaultOptions().normalise()
	if options.CachePolicies == nil {
		t.Fatal("default options must configure the shared cache policy registry")
	}
	if !options.CachePolicies.ShouldResetGraph(types.CacheTypeRerunAll) {
		t.Fatal("rerun_all must reset the persisted graph through the shared policy")
	}
	if options.CachePolicies.ShouldResetGraph(types.CacheTypeReuseExistingNode) {
		t.Fatal("reuse_existing must keep the persisted graph")
	}
	if options.Retry == nil {
		t.Fatal("default options must configure a retry policy")
	}
}

func TestOptionsNormaliseRepairsInvalidValues(t *testing.T) {
	options := Options{Workers: -1, ReadyQueueSize: 0}.normalise()
	if options.Workers != defaultWorkers {
		t.Fatalf("Workers = %d, want %d", options.Workers, defaultWorkers)
	}
	if options.ReadyQueueSize != defaultReadyQueueSize {
		t.Fatalf("ReadyQueueSize = %d, want %d", options.ReadyQueueSize, defaultReadyQueueSize)
	}
	if options.LeaseTTL != defaultLeaseTTL || options.HeartbeatInterval != defaultHeartbeatInterval {
		t.Fatal("lease defaults were not restored")
	}
	if options.StopCheckInterval != defaultStopCheckInterval || options.WatchdogInterval != defaultWatchdogInterval {
		t.Fatal("ticker defaults were not restored")
	}
}
