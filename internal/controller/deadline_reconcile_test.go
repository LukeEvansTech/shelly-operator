package controller

import (
	"context"
	"errors"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

type deadlineReader struct {
	client.Client
	removed bool
	readErr error
}

func (r *deadlineReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	if r.removed {
		return apierrors.NewNotFound(schema.GroupResource{Resource: "shellydevices"}, key.Name)
	}
	if r.readErr != nil {
		return r.readErr
	}
	dev := obj.(*shellyv1alpha1.ShellyDevice)
	dev.UID = "unit"
	dev.Name = key.Name
	return ctx.Err()
}

func TestReconcileRespectsDeadlineDelayOnWatch(t *testing.T) {
	reader := &deadlineReader{}
	r := &ShellyDeviceReconciler{Client: reader, Interval: time.Minute}
	now := time.Now()
	r.deadlines.now = func() time.Time { return now }
	req := ctrl.Request{NamespacedName: client.ObjectKey{Name: "unit"}}
	ctx, cancel := context.WithDeadline(t.Context(), now.Add(-time.Second))
	defer cancel()
	if _, err := r.Reconcile(ctx, req); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("first deadline should propagate")
	}
	if result, err := r.Reconcile(ctx, req); err != nil || result.RequeueAfter != 2*time.Minute {
		t.Fatalf("second deadline: %+v %v", result, err)
	}
	now = now.Add(30 * time.Second)
	reader.readErr = errors.New("temporary read error")
	if _, err := r.Reconcile(t.Context(), req); !errors.Is(err, reader.readErr) {
		t.Fatal("expected the lookup error")
	}
	reader.readErr = nil
	// The watch reports an offline device while its retry is delayed.
	key := deviceKey{object: req.NamespacedName, uid: "unit"}
	r.deviceClient(key, "device", "")
	if result, err := r.Reconcile(t.Context(), req); err != nil || result.RequeueAfter != 90*time.Second {
		t.Fatalf("early watch: %+v %v", result, err)
	}
	if len(r.clients) != 0 {
		t.Fatal("an early watch should still retire the offline session")
	}
	r.deviceClient(key, "device", "")
	reader.removed = true
	if _, err := r.Reconcile(t.Context(), req); err != nil || len(r.deadlines.entries) != 0 || len(r.clients) != 0 {
		t.Fatal("deletion must retire the delay and the session")
	}
}
