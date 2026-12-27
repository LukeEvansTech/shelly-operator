package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
)

func TestDeadlineHistory(t *testing.T) {
	now := time.Now()
	h := deadlineHistory{now: func() time.Time { return now }}
	key := types.NamespacedName{Name: "first"}
	expired, cancel := context.WithDeadline(t.Context(), now.Add(-time.Second))
	defer cancel()
	finish := func(ctx context.Context, err error) (ctrl.Result, error) {
		return h.finish(ctx, key, "one", (&ShellyDeviceReconciler{}).interval(), ctrl.Result{}, err, false)
	}
	first := func() {
		t.Helper()
		if res, err := finish(expired, expired.Err()); !errors.Is(err, context.DeadlineExceeded) || res.RequeueAfter != 0 {
			t.Fatal("first timeout should retain the error")
		}
	}
	first()
	if _, err := finish(t.Context(), context.DeadlineExceeded); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("changed an ordinary HTTP error")
	}
	first()
	if res, err := finish(expired, expired.Err()); err != nil || res.RequeueAfter != 10*time.Minute {
		t.Fatalf("second timeout: %+v, %v", res, err)
	}
	now = now.Add(time.Minute)
	if h.remaining(key, "one") != 9*time.Minute || h.remaining(types.NamespacedName{Name: "second"}, "two") != 0 {
		t.Fatal("early event or unrelated device got the wrong delay")
	}
	now = now.Add(9 * time.Minute)
	if h.remaining(key, "one") != 0 {
		t.Fatal("retry still blocked")
	}
	if _, err := finish(t.Context(), nil); err != nil || len(h.entries) != 0 {
		t.Fatal("successful run should reset history")
	}
	first()
	if _, err := finish(expired, expired.Err()); err != nil || h.remaining(key, "replacement") != 0 {
		t.Fatal("new UID inherited a wait")
	}
	first()
	if wait, skip := h.beforeRun(key, "one", true); wait != 0 || !skip || len(h.entries) != 0 {
		t.Fatal("deletion should clear the delay and skip device work")
	}
	first()
	shutdown, stop := context.WithCancel(t.Context())
	stop()
	if _, err := finish(shutdown, shutdown.Err()); !errors.Is(err, context.Canceled) {
		t.Fatal("shutdown should keep its error")
	}
}
