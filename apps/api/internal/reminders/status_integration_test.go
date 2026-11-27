package reminders

import (
	"context"
	"testing"
	"time"
)

func TestListStatusForTasksIsOwnerScopedAndKeepsEmptyTaskEntries(t *testing.T) {
	store, db, owner := openStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	taskID := seedInstantTask(ctx, t, db, owner, time.Now().Add(48*time.Hour))
	otherOwner := randomOwner(t)
	registerCleanup(t, db, otherOwner)
	otherTaskID := seedInstantTask(ctx, t, db, otherOwner, time.Now().Add(48*time.Hour))
	if err := store.Schedule(ctx, db, owner, taskID, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatalf("schedule own task: %v", err)
	}
	if err := store.Schedule(ctx, db, otherOwner, otherTaskID, time.Now().Add(48*time.Hour)); err != nil {
		t.Fatalf("schedule other task: %v", err)
	}

	got, err := store.ListStatusForTasks(ctx, owner, []string{taskID, otherTaskID})
	if err != nil {
		t.Fatalf("list statuses: %v", err)
	}
	if len(got[taskID]) != 2 {
		t.Fatalf("own task statuses = %#v, want both scheduled reminders", got[taskID])
	}
	if statuses, exists := got[otherTaskID]; !exists || len(statuses) != 0 {
		t.Fatalf("other task status = %#v, exists=%v; want empty entry", statuses, exists)
	}
	for _, status := range got[taskID] {
		if status.State != StateScheduled || status.SuppressReason != "" {
			t.Errorf("status = %#v, want scheduled and no suppression reason", status)
		}
	}
}
