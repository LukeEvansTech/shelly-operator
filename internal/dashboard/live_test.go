package dashboard

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

type liveReader struct {
	client.Reader
	secrets atomic.Int32
}

func (r *liveReader) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	if _, ok := obj.(*corev1.Secret); ok {
		r.secrets.Add(1)
	}
	return r.Reader.Get(ctx, key, obj, opts...)
}

func TestLiveReadsShareSlots(t *testing.T) {
	ns := newNamespace(t)
	name := strings.Repeat("b", 12)
	entered := make(chan struct{}, maxLiveReads+1)
	release := make(chan struct{})
	var probes, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/shelly" {
			probes.Add(1)
			_, _ = fmt.Fprintf(w, `{"id":%q,"mac":%q,"gen":2}`, name, name)
			return
		}
		calls.Add(1)
		entered <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	createDashDevice(t, ns, name, hostOf(srv.URL), true, "plugs", nil)
	createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "fixture", Key: "value"},
		},
	})
	s := newServer(ns)
	reader := &liveReader{Reader: s.Reader}
	s.Reader = reader
	s.HTTP = &http.Client{Timeout: 5 * time.Second}
	var wg sync.WaitGroup
	for range maxLiveReads {
		wg.Go(func() { get(t, s, "/device/"+name) })
	}
	for range maxLiveReads {
		select {
		case <-entered:
		case <-time.After(4 * time.Second):
			t.Fatal("expected a live read in each slot")
		}
	}
	// Each slot checks the MAC before the Secret lookup and the full
	// identity before the RPC. A busy request must do neither.
	const probesPerRead = 2
	code, body := get(t, s, "/device/"+name)
	if code != http.StatusOK || !strings.Contains(body, "Live reads busy") ||
		!strings.Contains(body, name) || probes.Load() != probesPerRead*maxLiveReads ||
		calls.Load() != maxLiveReads || reader.secrets.Load() != maxLiveReads {
		t.Error("expected only stored status while busy")
	}
	unblock()
	wg.Wait()
	get(t, s, "/device/"+name)
	if probes.Load() != probesPerRead*(maxLiveReads+1) || calls.Load() != maxLiveReads+1 || len(s.live) != 0 {
		t.Error("failed reads must release their slots")
	}
}

func TestLiveSlotReleasedOnCancellation(t *testing.T) {
	started, finish := make(chan struct{}, 1), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		started <- struct{}{}
		<-finish
	}))
	defer srv.Close()
	defer close(finish)
	ns, name := newNamespace(t), strings.Repeat("d", 12)
	createDashDevice(t, ns, name, hostOf(srv.URL), true, "plugs", nil)
	createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{})
	s := newServer(ns)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/device/"+name, nil)
		s.handler().ServeHTTP(httptest.NewRecorder(), req)
	}()
	select {
	case <-started:
		cancel()
	case <-time.After(5 * time.Second):
		t.Fatal("missing live read")
	}
	select {
	case <-done:
		if len(s.live) != 0 {
			t.Error("cancelled request retained a slot")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("read continued after cancellation")
	}
}

func TestLiveReadChecksIDAfterSecretLookup(t *testing.T) {
	ns, name := newNamespace(t), strings.Repeat("c", 12)
	s := newServer(ns)
	reader := &liveReader{Reader: s.Reader}
	s.Reader = reader
	var probes, calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/shelly" {
			calls.Add(1)
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		probes.Add(1)
		id := name
		if reader.secrets.Load() > 0 {
			id = "other"
		}
		_, _ = fmt.Fprintf(w, `{"id":%q,"mac":%q,"gen":2}`, id, name)
	}))
	defer srv.Close()
	createDashDevice(t, ns, name, hostOf(srv.URL), true, "plugs", nil)
	createDashProfile(t, ns, shellyv1alpha1.ProfileConfig{
		Auth: &shellyv1alpha1.AuthSection{
			PasswordSecretRef: &shellyv1alpha1.SecretKeyRef{Name: "fixture", Key: "value"},
		},
	})
	code, _ := get(t, s, "/device/"+name)
	if code != http.StatusOK || probes.Load() != 2 || reader.secrets.Load() != 1 || calls.Load() != 0 || len(s.live) != 0 {
		t.Fatal("expected a changed ID to stop the RPC and release the slot")
	}
}
