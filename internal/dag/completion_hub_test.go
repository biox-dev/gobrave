package dag

import (
	"context"
	"testing"
	"time"

	"github.com/biox-dev/gobrave/internal/types"
)

// TestAnalysisCompletionHubDeliversToAllWaiters 验证一次 Notify 能唤醒同一
// analysis 的全部等待者（如工具等待 + 其它进程内订阅者）。
func TestAnalysisCompletionHubDeliversToAllWaiters(t *testing.T) {
	hub := NewAnalysisCompletionHub()
	first, cancelFirst := hub.Register(7)
	defer cancelFirst()
	second, cancelSecond := hub.Register(7)
	defer cancelSecond()

	hub.Notify(7, types.AnalysisStatusFinished)

	for index, ch := range []<-chan string{first, second} {
		select {
		case status := <-ch:
			if status != types.AnalysisStatusFinished {
				t.Fatalf("waiter %d status = %q", index, status)
			}
		case <-time.After(time.Second):
			t.Fatalf("waiter %d was not notified", index)
		}
	}
}

// TestAnalysisCompletionHubCancelStopsDelivery 验证取消后的等待者不会再收到通知。
func TestAnalysisCompletionHubCancelStopsDelivery(t *testing.T) {
	hub := NewAnalysisCompletionHub()
	ch, cancel := hub.Register(9)
	cancel()

	hub.Notify(9, types.AnalysisStatusFailed)

	select {
	case status := <-ch:
		t.Fatalf("cancelled waiter received %q", status)
	case <-time.After(20 * time.Millisecond):
	}
}

// signalingStatusReader 在 Wait 完成注册并读取持久化状态时发信号，使测试可以
// 确定性地在「已注册」之后再 Notify。
type signalingStatusReader struct {
	registered chan struct{}
}

func (r *signalingStatusReader) GetAnalysisByID(_ context.Context, analysisID int64) (*types.AnalysisWorkflow, error) {
	select {
	case r.registered <- struct{}{}:
	default:
	}
	return &types.AnalysisWorkflow{ID: analysisID, JobStatus: types.AnalysisStatusRunning}, nil
}

// TestAnalysisCompletionWaiterWakesOnNotify 验证等待者在注册后会被调度器的
// Notify 唤醒并返回终态。
func TestAnalysisCompletionWaiterWakesOnNotify(t *testing.T) {
	hub := NewAnalysisCompletionHub()
	reader := &signalingStatusReader{registered: make(chan struct{}, 1)}
	waiter := NewAnalysisCompletionWaiter(hub, reader)

	type result struct {
		status string
		err    error
	}
	done := make(chan result, 1)
	go func() {
		status, err := waiter.Wait(context.Background(), 5)
		done <- result{status: status, err: err}
	}()

	select {
	case <-reader.registered:
	case <-time.After(time.Second):
		t.Fatal("waiter did not register")
	}

	hub.Notify(5, types.AnalysisStatusFinished)

	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("Wait returned error: %v", got.err)
		}
		if got.status != types.AnalysisStatusFinished {
			t.Fatalf("status = %q", got.status)
		}
	case <-time.After(time.Second):
		t.Fatal("waiter was not woken")
	}
}

// TestAnalysisCompletionWaiterSeesPersistedTerminalStatus 验证「运行在 Wait
// 注册前就已结束」时，等待者通过首次持久化状态读取立即返回，而不是永久阻塞。
func TestAnalysisCompletionWaiterSeesPersistedTerminalStatus(t *testing.T) {
	waiter := NewAnalysisCompletionWaiter(NewAnalysisCompletionHub(), staticStatusReader{status: types.AnalysisStatusFailed})

	status, err := waiter.Wait(context.Background(), 13)
	if err != nil {
		t.Fatalf("Wait returned error: %v", err)
	}
	if status != types.AnalysisStatusFailed {
		t.Fatalf("status = %q", status)
	}
}

// staticStatusReader 返回固定的持久化状态。
type staticStatusReader struct {
	status string
}

func (r staticStatusReader) GetAnalysisByID(_ context.Context, analysisID int64) (*types.AnalysisWorkflow, error) {
	return &types.AnalysisWorkflow{ID: analysisID, JobStatus: r.status}, nil
}

// TestAnalysisCompletionWaiterHonorsContext 验证等待超时返回 ctx 错误。
func TestAnalysisCompletionWaiterHonorsContext(t *testing.T) {
	waiter := NewAnalysisCompletionWaiter(NewAnalysisCompletionHub(), nil)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	if _, err := waiter.Wait(ctx, 11); err == nil {
		t.Fatal("expected context deadline error")
	}
}
