package exporterfeed

import (
	"context"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/workqueue"
	ctrl "sigs.k8s.io/controller-runtime"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
)

func createFeedDevice(t *testing.T, ns, mac, addr string, online bool) {
	t.Helper()
	ctx := context.Background()
	dev := &shellyv1alpha1.ShellyDevice{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: shellyv1alpha1.DeviceObjectName(mac)},
	}
	dev.Labels = shellyv1alpha1.DeviceLabels("", "", 0)
	dev.Spec.Approval = &shellyv1alpha1.DeviceApproval{DeviceID: dev.Name, Address: addr}
	if err := k8sClient.Create(ctx, dev); err != nil {
		t.Fatal(err)
	}
	dev.Status = shellyv1alpha1.ShellyDeviceStatus{Address: addr, MAC: mac, DeviceID: dev.Name, Online: online}
	if err := k8sClient.Status().Update(ctx, dev); err != nil {
		t.Fatal(err)
	}
}

func feedReconcile(t *testing.T, r *Reconciler, ns string) *corev1.ConfigMap {
	t.Helper()
	ctx := context.Background()
	if _, err := r.Reconcile(ctx, ctrl.Request{}); err != nil {
		t.Fatal(err)
	}
	var cm corev1.ConfigMap
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: r.ConfigMapName}, &cm); err != nil {
		t.Fatal(err)
	}
	return &cm
}

func TestFeedCreatesAndUpdatesConfigMap(t *testing.T) {
	ns := newNamespace(t)
	createFeedDevice(t, ns, "AABBCCDDEE50", "10.32.8.50", true)
	createFeedDevice(t, ns, "AABBCCDDEE51", "10.32.8.51", false) // offline

	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "shelly-exporter-config",
		Options: Options{ListenAddress: ":8080", DeviceUpdateInterval: 30}}
	cm := feedReconcile(t, r, ns)
	if !strings.Contains(cm.Data["config.yaml"], "10.32.8.50") || strings.Contains(cm.Data["config.yaml"], "10.32.8.51") {
		t.Errorf("config.yaml = %q", cm.Data["config.yaml"])
	}
	if cm.Labels["app.kubernetes.io/managed-by"] != "shelly-operator" {
		t.Errorf("labels = %v", cm.Labels)
	}
	firstVersion := cm.ResourceVersion

	// No change -> no update (resourceVersion stable).
	cm = feedReconcile(t, r, ns)
	if cm.ResourceVersion != firstVersion {
		t.Error("idempotent reconcile must not rewrite the ConfigMap")
	}

	// Device comes online -> update.
	ctx := context.Background()
	var dev shellyv1alpha1.ShellyDevice
	if err := k8sClient.Get(ctx, types.NamespacedName{Namespace: ns, Name: "aabbccddee51"}, &dev); err != nil {
		t.Fatal(err)
	}
	dev.Status.Online = true
	if err := k8sClient.Status().Update(ctx, &dev); err != nil {
		t.Fatal(err)
	}
	cm = feedReconcile(t, r, ns)
	if !strings.Contains(cm.Data["config.yaml"], "10.32.8.51") {
		t.Errorf("config.yaml after online flip = %q", cm.Data["config.yaml"])
	}
}

func TestFeedRestoresTamperedConfigMap(t *testing.T) {
	ns := newNamespace(t)
	createFeedDevice(t, ns, "AABBCCDDEE52", "10.32.8.52", true)
	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "shelly-exporter-config",
		Options: Options{ListenAddress: ":8080", DeviceUpdateInterval: 30}}
	cm := feedReconcile(t, r, ns)

	cm.Data["config.yaml"] = "tampered"
	if err := k8sClient.Update(context.Background(), cm); err != nil {
		t.Fatal(err)
	}
	cm = feedReconcile(t, r, ns)
	if cm.Data["config.yaml"] == "tampered" {
		t.Error("reconcile must restore the rendered config")
	}
}

func TestApprovalOnlyChangesRewriteFeed(t *testing.T) {
	ns := newNamespace(t)
	name := strings.Repeat("a", 12)
	createFeedDevice(t, ns, name, t.Name(), true)
	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "shelly-exporter-config"}
	first := feedReconcile(t, r, ns)
	if !strings.Contains(first.Data[dataKey], "expectedDeviceID: "+name) {
		t.Fatal("expected the initial approved identity")
	}
	var dev shellyv1alpha1.ShellyDevice
	if err := k8sClient.Get(t.Context(), types.NamespacedName{Namespace: ns, Name: name}, &dev); err != nil {
		t.Fatal(err)
	}
	approval := dev.Spec.Approval
	dev.Spec.Approval = nil
	if err := k8sClient.Update(t.Context(), &dev); err != nil {
		t.Fatal(err)
	}
	removed := feedReconcile(t, r, ns)
	if !strings.Contains(removed.Data[dataKey], "devices: []") || removed.ResourceVersion == first.ResourceVersion {
		t.Fatal("withdrawn device still listed")
	}
	dev.Spec.Approval = approval
	if err := k8sClient.Update(t.Context(), &dev); err != nil {
		t.Fatal(err)
	}
	if restored := feedReconcile(t, r, ns); restored.Data[dataKey] != first.Data[dataKey] {
		t.Fatal("approval did not restore inventory")
	}
	dev.Status.DeviceID = "replacement"
	if err := k8sClient.Status().Update(t.Context(), &dev); err != nil {
		t.Fatal(err)
	}
	if changed := feedReconcile(t, r, ns); !strings.Contains(changed.Data[dataKey], "devices: []") {
		t.Fatal("identity change did not remove the device")
	}
}

func TestInitialInventoryWithEmptyFleet(t *testing.T) {
	ns := newNamespace(t)
	r := &Reconciler{Client: k8sClient, Reader: k8sClient, Namespace: ns, ConfigMapName: "inventory"}
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: r.ConfigMapName},
		Data:       map[string]string{dataKey: "previous inventory"},
	}
	if err := k8sClient.Create(t.Context(), cm); err != nil {
		t.Fatal(err)
	}
	q := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[ctrl.Request]())
	defer q.ShutDown()
	if err := enqueueInitialInventory(t.Context(), q); err != nil || q.Len() != 1 {
		t.Fatalf("expected one initial inventory request, got %d, err %v", q.Len(), err)
	}
	req, shutdown := q.Get()
	if shutdown {
		t.Fatal("inventory queue shut down before startup")
	}
	defer q.Done(req)
	if _, err := r.Reconcile(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	key := types.NamespacedName{Namespace: ns, Name: r.ConfigMapName}
	if err := k8sClient.Get(t.Context(), key, cm); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(cm.Data[dataKey], "devices: []") {
		t.Fatal("expected an empty initial inventory")
	}
	if next := feedReconcile(t, r, ns); next.ResourceVersion != cm.ResourceVersion {
		t.Fatal("an unchanged empty inventory should not be rewritten")
	}
}
