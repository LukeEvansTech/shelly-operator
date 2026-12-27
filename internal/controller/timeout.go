package controller

import (
	"context"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
)

// reconcileTimeout is the deadline for one whole reconcile of a device. It
// has to be longer than the longest normal run:
//
//   - One HTTP request takes at most 10s. A call may also include device
//     probes, digest negotiation, rate-limit retries and, before credential
//     changes, a separate config read. The whole-run deadline covers them.
//   - The largest run writes every section and auth, replaces all 20 schedule
//     jobs a device can hold, and reads everything again: about 65 calls.
//
// A healthy device answers in well under a second. The deadline also
// covers waits between retries when the device is busy.
//
// The first timeout follows the normal retry path. Subsequent consecutive
// timeouts leave two full intervals before another attempt.
const reconcileTimeout = 5 * time.Minute

const (
	deadlineThreshold = 2
	deadlineIntervals = 2
)

type deadlineState struct {
	uid   types.UID
	count int
	until time.Time
}

type deadlineHistory struct {
	mu      sync.Mutex
	entries map[types.NamespacedName]deadlineState
	now     func() time.Time // optional test clock
}

func (h *deadlineHistory) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *deadlineHistory) forget(key types.NamespacedName) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.entries, key)
}

// Watch events can enqueue a key before its delayed retry is due. Always
// read the object first so deletion or a new UID ends the wait.
func (h *deadlineHistory) remaining(key types.NamespacedName, uid types.UID) time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.entries[key]
	if state.uid != "" && state.uid != uid {
		delete(h.entries, key)
		return 0
	}
	return max(0, state.until.Sub(h.clock()))
}

func (h *deadlineHistory) beforeRun(key types.NamespacedName, uid types.UID, deleting bool) (time.Duration, bool) {
	if deleting {
		h.forget(key)
		return 0, true
	}
	wait := h.remaining(key, uid)
	return wait, wait > 0
}

func (h *deadlineHistory) finish(ctx context.Context, key types.NamespacedName, uid types.UID,
	interval time.Duration, result ctrl.Result, err error, waiting bool,
) (ctrl.Result, error) {
	if waiting {
		return result, err
	}
	// An unsuccessful lookup without a UID says nothing about the device.
	// IgnoreNotFound returns nil when the object is gone.
	if uid == "" {
		if err == nil {
			h.forget(key)
		}
		return result, err
	}
	// A child HTTP deadline leaves the reconcile context intact.
	if ctx.Err() != context.DeadlineExceeded {
		h.forget(key)
		return result, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.entries == nil {
		h.entries = make(map[types.NamespacedName]deadlineState)
	}
	state := h.entries[key]
	if state.uid != uid {
		state = deadlineState{uid: uid}
	}
	state.count++
	if state.count >= deadlineThreshold {
		delay := deadlineIntervals * interval
		state.until = h.clock().Add(delay)
		result, err = ctrl.Result{RequeueAfter: delay}, nil
	}
	h.entries[key] = state
	return result, err
}
