/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"crypto/tls"
	"flag"
	"os"
	"strings"
	"time"

	// Import all Kubernetes client auth plugins (e.g. Azure, GCP, OIDC, etc.)
	// to ensure that exec-entrypoint and run can make use of them.
	_ "k8s.io/client-go/plugin/pkg/client/auth"

	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/metrics/filters"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"

	shellyv1alpha1 "github.com/LukeEvansTech/shelly-operator/api/v1alpha1"
	"github.com/LukeEvansTech/shelly-operator/internal/controller"
	"github.com/LukeEvansTech/shelly-operator/internal/dashboard"
	"github.com/LukeEvansTech/shelly-operator/internal/discovery"
	"github.com/LukeEvansTech/shelly-operator/internal/exporterfeed"
	"github.com/LukeEvansTech/shelly-operator/internal/fleet"
	"github.com/LukeEvansTech/shelly-operator/internal/metrics"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	// +kubebuilder:scaffold:imports
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))

	utilruntime.Must(shellyv1alpha1.AddToScheme(scheme))
	// +kubebuilder:scaffold:scheme
}

// nolint:gocyclo
func main() {
	var metricsAddr string
	var metricsCertPath, metricsCertName, metricsCertKey string
	var webhookCertPath, webhookCertName, webhookCertKey string
	var enableLeaderElection bool
	var probeAddr string
	var secureMetrics bool
	var enableHTTP2 bool
	var tlsOpts []func(*tls.Config)
	flag.StringVar(&metricsAddr, "metrics-bind-address", "0", "The address the metrics endpoint binds to. "+
		"Use :8443 for HTTPS or :8080 for HTTP, or leave as 0 to disable the metrics service.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.BoolVar(&enableLeaderElection, "leader-elect", false,
		"Enable leader election for controller manager. "+
			"Enabling this will ensure there is only one active controller manager.")
	flag.BoolVar(&secureMetrics, "metrics-secure", true,
		"If set, the metrics endpoint is served securely via HTTPS. Use --metrics-secure=false to use HTTP instead.")
	flag.StringVar(&webhookCertPath, "webhook-cert-path", "", "The directory that contains the webhook certificate.")
	flag.StringVar(&webhookCertName, "webhook-cert-name", "tls.crt", "The name of the webhook certificate file.")
	flag.StringVar(&webhookCertKey, "webhook-cert-key", "tls.key", "The name of the webhook key file.")
	flag.StringVar(&metricsCertPath, "metrics-cert-path", "",
		"The directory that contains the metrics server certificate.")
	flag.StringVar(&metricsCertName, "metrics-cert-name", "tls.crt", "The name of the metrics server certificate file.")
	flag.StringVar(&metricsCertKey, "metrics-cert-key", "tls.key", "The name of the metrics server key file.")
	flag.BoolVar(&enableHTTP2, "enable-http2", false,
		"If set, HTTP/2 will be enabled for the metrics and webhook servers")
	var discoveryCIDRs string
	var deviceNamespace string
	var discoveryInterval time.Duration
	flag.StringVar(&discoveryCIDRs, "discovery-cidrs", "",
		"Comma-separated IPv4 CIDRs to sweep for Shelly devices. Empty disables discovery.")
	flag.StringVar(&deviceNamespace, "device-namespace", "default",
		"Namespace where ShellyDevice objects are created.")
	flag.DurationVar(&discoveryInterval, "discovery-interval", 5*time.Minute,
		"Time between discovery sweeps.")
	var nameMapName string
	var registryName string
	var reconcileInterval time.Duration
	flag.StringVar(&nameMapName, "name-map", "shelly-names",
		"ConfigMap mapping lowercased MAC to device name. Empty disables.")
	flag.StringVar(&registryName, "registry-configmap", "shelly-registry",
		"ConfigMap holding per-device inventory metadata (name/room/type/note) keyed by lowercased MAC. Empty disables.")
	flag.DurationVar(&reconcileInterval, "reconcile-interval", 5*time.Minute,
		"Steady-state drift check interval per device (jittered).")
	var devicePolicyName string
	flag.StringVar(&devicePolicyName, "device-policy", string(fleet.PolicyApproved),
		"What a device needs before the operator manages it: approved (spec.approval alone), "+
			"registered (also an entry in --registry-configmap) or "+
			"own-password (also a password stored under the device's object name).")
	var deviceInventory bool
	flag.BoolVar(&deviceInventory, "device-inventory", false,
		"Read script and webhook counts on approved devices reporting auth enabled. Confirm list support before enabling.")
	var firmwareUpdateSpacing time.Duration
	flag.DurationVar(&firmwareUpdateSpacing, "firmware-update-spacing", 2*time.Minute,
		"Minimum gap between two operator-initiated firmware updates, fleet-wide (profile updateWhenAvailable).")
	var exporterConfigMap string
	flag.StringVar(&exporterConfigMap, "exporter-configmap", "",
		"ConfigMap (in --device-namespace) to maintain with shelly_exporter's config.yaml. Empty disables the feed.")
	var exporterDeviceUpdateInterval time.Duration
	flag.DurationVar(&exporterDeviceUpdateInterval, "exporter-device-update-interval", 30*time.Second,
		"deviceUpdateInterval written into the exporter config: how often the exporter polls EACH device. "+
			"The exporter issues ~6 RPCs per device per cycle, so this dominates total RPC load on the fleet. "+
			"Polling faster than Prometheus scrapes the exporter is wasted work -- the extra samples are "+
			"overwritten before they are ever read -- and Shelly firmware 2.0.0 answers HTTP 429 under load, "+
			"which leaves devices unverifiable. Match it to the scrape interval.")
	var dashboardAddr string
	flag.StringVar(&dashboardAddr, "dashboard-bind", "",
		"Listen address for the read-only dashboard, for example :8090. Empty disables it. "+
			"The dashboard has no sign-in of its own; put it behind a proxy that has one, "+
			"or limit who can reach it with a NetworkPolicy.")
	var dashboardHosts string
	flag.StringVar(&dashboardHosts, "dashboard-allowed-hosts", "",
		"Comma-separated host names the dashboard answers to, without scheme or port. "+
			"Loopback is always allowed once the list is set. Empty turns the check off.")
	opts := zap.Options{
		Development: true,
	}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	// The exporter config carries this as whole seconds, so anything under 1s
	// truncates to 0 -- which the exporter reads as "no delay" and turns into an
	// unbounded poll loop against every device. Fail fast rather than ship that.
	if exporterConfigMap != "" && exporterDeviceUpdateInterval < time.Second {
		setupLog.Error(nil, "--exporter-device-update-interval must be at least 1s",
			"got", exporterDeviceUpdateInterval.String())
		os.Exit(1)
	}

	devicePolicy, err := fleet.ParseDevicePolicy(devicePolicyName)
	if err != nil {
		setupLog.Error(err, "invalid --device-policy")
		os.Exit(1)
	}
	if devicePolicy.NeedsRegistry() && registryName == "" {
		setupLog.Error(nil, "--device-policy needs --registry-configmap", "devicePolicy", devicePolicy)
		os.Exit(1)
	}

	// if the enable-http2 flag is false (the default), http/2 should be disabled
	// due to its vulnerabilities. More specifically, disabling http/2 will
	// prevent from being vulnerable to the HTTP/2 Stream Cancellation and
	// Rapid Reset CVEs. For more information see:
	// - https://github.com/advisories/GHSA-qppj-fm5r-hxr3
	// - https://github.com/advisories/GHSA-4374-p667-p6c8
	disableHTTP2 := func(c *tls.Config) {
		setupLog.Info("Disabling HTTP/2")
		c.NextProtos = []string{"http/1.1"}
	}

	if !enableHTTP2 {
		tlsOpts = append(tlsOpts, disableHTTP2)
	}

	// Initial webhook TLS options
	webhookTLSOpts := tlsOpts
	webhookServerOptions := webhook.Options{
		TLSOpts: webhookTLSOpts,
	}

	if len(webhookCertPath) > 0 {
		setupLog.Info("Initializing webhook certificate watcher using provided certificates",
			"webhook-cert-path", webhookCertPath, "webhook-cert-name", webhookCertName, "webhook-cert-key", webhookCertKey)

		webhookServerOptions.CertDir = webhookCertPath
		webhookServerOptions.CertName = webhookCertName
		webhookServerOptions.KeyName = webhookCertKey
	}

	webhookServer := webhook.NewServer(webhookServerOptions)

	// Metrics endpoint is enabled in 'config/default/kustomization.yaml'. The Metrics options configure the server.
	// More info:
	// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/server
	// - https://book.kubebuilder.io/reference/metrics.html
	metricsServerOptions := metricsserver.Options{
		BindAddress:   metricsAddr,
		SecureServing: secureMetrics,
		TLSOpts:       tlsOpts,
	}

	if secureMetrics {
		// FilterProvider is used to protect the metrics endpoint with authn/authz.
		// These configurations ensure that only authorized users and service accounts
		// can access the metrics endpoint. The RBAC are configured in 'config/rbac/kustomization.yaml'. More info:
		// https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.23.3/pkg/metrics/filters#WithAuthenticationAndAuthorization
		metricsServerOptions.FilterProvider = filters.WithAuthenticationAndAuthorization
	}

	// If the certificate is not specified, controller-runtime will automatically
	// generate self-signed certificates for the metrics server. While convenient for development and testing,
	// this setup is not recommended for production.
	//
	// To enable certManager, uncomment the following lines:
	// - [METRICS-WITH-CERTS] at config/default/kustomization.yaml to generate and use certificates
	// managed by cert-manager for the metrics server.
	// - [PROMETHEUS-WITH-CERTS] at config/prometheus/kustomization.yaml for TLS certification.
	if len(metricsCertPath) > 0 {
		setupLog.Info("Initializing metrics certificate watcher using provided certificates",
			"metrics-cert-path", metricsCertPath, "metrics-cert-name", metricsCertName, "metrics-cert-key", metricsCertKey)

		metricsServerOptions.CertDir = metricsCertPath
		metricsServerOptions.CertName = metricsCertName
		metricsServerOptions.KeyName = metricsCertKey
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme:                 scheme,
		Metrics:                metricsServerOptions,
		WebhookServer:          webhookServer,
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         enableLeaderElection,
		LeaderElectionID:       "fc288ded.thirdimpact.io",
		// LeaderElectionReleaseOnCancel defines if the leader should step down voluntarily
		// when the Manager ends. This requires the binary to immediately end when the
		// Manager is stopped, otherwise, this setting is unsafe. Setting this significantly
		// speeds up voluntary leader transitions as the new leader don't have to wait
		// LeaseDuration time first.
		//
		// In the default scaffold provided, the program ends immediately after
		// the manager stops, so would be fine to enable this option. However,
		// if you are doing or is intended to do any operation such as perform cleanups
		// after the manager stops then its usage might be unsafe.
		// LeaderElectionReleaseOnCancel: true,
	})
	if err != nil {
		setupLog.Error(err, "Failed to start manager")
		os.Exit(1)
	}

	// Register fleet-health Prometheus metrics. The collector lists ShellyDevices
	// on every scrape using the manager's cached client (started alongside the
	// manager). This avoids stale series on device deletion and per-reconcile churn.
	// The registry ConfigMap is read uncached, once per scrape.
	ctrlmetrics.Registry.MustRegister(
		metrics.NewDeviceCollector(mgr.GetClient(), mgr.GetAPIReader(), deviceNamespace, registryName),
	)

	// +kubebuilder:scaffold:builder

	var inventoryApproved func(*shellyv1alpha1.ShellyDevice) bool
	if deviceInventory {
		inventoryApproved = fleet.Approved
	}
	if err := (&controller.ShellyDeviceReconciler{
		Client: mgr.GetClient(),
		Scheme: mgr.GetScheme(),
		// GetEventRecorderFor is deprecated in favor of GetEventRecorder
		// (events.k8s.io API), but migrating changes the recorder interface
		// (no Event method, requires an action field) across the controller
		// and its test fakes. Deferred; see issue tracker.
		Recorder:      mgr.GetEventRecorderFor("shellydevice-controller"), //nolint:staticcheck
		Reader:        mgr.GetAPIReader(),
		NameMapName:   nameMapName,
		RegistryName:  registryName,
		DevicePolicy:  devicePolicy,
		Interval:      reconcileInterval,
		UpdateSpacing: firmwareUpdateSpacing,

		InventoryApproved: inventoryApproved,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "ShellyDevice")
		os.Exit(1)
	}

	if exporterConfigMap != "" {
		if err := (&exporterfeed.Reconciler{
			Client:        mgr.GetClient(),
			Reader:        mgr.GetAPIReader(),
			Namespace:     deviceNamespace,
			ConfigMapName: exporterConfigMap,
			RegistryName:  registryName,
			DevicePolicy:  devicePolicy,
			Options: exporterfeed.Options{
				ListenAddress:        ":8080",
				DeviceUpdateInterval: int(exporterDeviceUpdateInterval.Seconds()),
			},
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "unable to create controller", "controller", "ExporterFeed")
			os.Exit(1)
		}
	} else {
		setupLog.Info("exporter feed disabled: no --exporter-configmap configured")
	}

	if dashboardAddr != "" {
		if err := mgr.Add(&dashboard.Server{
			Client:       mgr.GetClient(),
			Reader:       mgr.GetAPIReader(),
			Namespace:    deviceNamespace,
			NameMapName:  nameMapName,
			RegistryName: registryName,
			DevicePolicy: devicePolicy,
			Addr:         dashboardAddr,
			AllowedHosts: dashboard.ParseHosts(dashboardHosts),
		}); err != nil {
			setupLog.Error(err, "unable to add dashboard")
			os.Exit(1)
		}
	} else {
		setupLog.Info("dashboard disabled: no --dashboard-bind configured")
	}

	if discoveryCIDRs != "" {
		var sweepCIDRs []string
		for c := range strings.SplitSeq(discoveryCIDRs, ",") {
			if c = strings.TrimSpace(c); c != "" {
				sweepCIDRs = append(sweepCIDRs, c)
			}
		}
		if _, err := discovery.ExpandCIDRs(sweepCIDRs); err != nil {
			setupLog.Error(err, "invalid --discovery-cidrs")
			os.Exit(1)
		}
		if err := mgr.Add(&discovery.Sweeper{
			Recorder:  mgr.GetEventRecorderFor("shelly-discovery"), //nolint:staticcheck
			Client:    mgr.GetClient(),
			Reader:    mgr.GetAPIReader(),
			Namespace: deviceNamespace,
			CIDRs:     sweepCIDRs,
			Interval:  discoveryInterval,
		}); err != nil {
			setupLog.Error(err, "unable to add discovery sweeper")
			os.Exit(1)
		}
	} else {
		setupLog.Info("discovery disabled: no --discovery-cidrs configured")
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("Starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}
