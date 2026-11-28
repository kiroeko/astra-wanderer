package backend

import (
	"strconv"
	"testing"
)

func TestLiveWakeQueueCoalescesAndBoundsPendingTopics(t *testing.T) {
	queue := liveWakeQueue{pending: make(chan struct{}, 1)}
	for range maxPendingLiveTopics * 2 {
		queue.notice("rooms")
	}
	<-queue.pending
	if topics, full := queue.take(); len(topics) != 1 || full || !watchesTopic(topics, "rooms") {
		t.Fatalf("duplicate hints expanded the batch: %v, full=%v", topics, full)
	}
	for i := range maxPendingLiveTopics + 1 {
		queue.notice("config:" + strconv.Itoa(i))
	}
	<-queue.pending
	if topics, full := queue.take(); topics != nil || !full {
		t.Fatalf("overflow did not request a full reconciliation: topics=%d, full=%v", len(topics), full)
	}
	queue.notice("rooms")
	queue.notice("")
	queue.notice("presence")
	<-queue.pending
	if topics, full := queue.take(); topics != nil || !full {
		t.Fatalf("subscription acknowledgment did not supersede topic hints: %v, full=%v", topics, full)
	}
	queue.notice("presence")
	<-queue.pending
	if topics, full := queue.take(); len(topics) != 1 || full || !watchesTopic(topics, "presence") {
		t.Fatalf("queue did not resume coalescing after reconciliation: %v, full=%v", topics, full)
	}
}
