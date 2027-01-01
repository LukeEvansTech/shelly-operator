# shelly-operator

A Kubernetes operator for GitOps fleet management of Shelly Gen2+ smart
plugs: subnet-sweep discovery into `ShellyDevice` objects, declarative
`ShellyProfile` config with continuous drift reconciliation over the Shelly
JSON-RPC API, a device-list ConfigMap feed for
[shelly_exporter](https://github.com/LukeEvansTech/shelly_exporter), and a
read-only dashboard.

Status: early development. Currently implemented: `internal/shelly` RPC
client (probe, JSON-RPC, SHA-256 digest auth, config get/set, SetAuth)
with a fake-device test server; `ShellyDevice` CRD and subnet-sweep
discovery (`--discovery-cidrs`); `ShellyProfile` CRD with drift detection
and enforce-mode correction (safest-first apply, auth password rollout
from Secrets, non-convergence damping); the shelly_exporter device-list
ConfigMap feed (`--exporter-configmap`); and a read-only dashboard
(`--dashboard-bind`, off by default) showing fleet state, per-device drift
diffs, and profile matching; and wifi management (`spec.config.wifi` with
sta/sta1 networks and passwords from Secrets); firmware auto-update; and
switch, system, BLE, and plug-UI/LED sections. MQTT credentials are not
implemented.

## Description

### Device approval

The operator configures a device only after you approve it. Discovery
records the reported ID and address and leaves `spec.approval` unset on new
records. Until you approve a device, the controller and dashboard send it
no management RPCs and the controller stamps no registry labels. Online, unpaused
devices awaiting approval report `InSync` as Unknown/`PendingApproval`.

To approve one device, copy `status.deviceID` and `status.address` into its
spec, in your fleet repository or with a patch:

```yaml
apiVersion: shelly.thirdimpact.io/v1alpha1
kind: ShellyDevice
metadata:
  name: 3c8a1fec8e3c
spec:
  approval:
    deviceID: shellyplusplugs-3c8a1fec8e3c
    address: 10.32.8.38
```

```sh
kubectl patch shellydevice 3c8a1fec8e3c -n <namespace> --type merge \
  -p '{"spec":{"approval":{"deviceID":"shellyplusplugs-3c8a1fec8e3c","address":"10.32.8.38"}}}'
```

An approval stays in the spec until you change or remove it. It applies
only while the ID and address match and applies again automatically when
the approved pair returns. To withdraw it, remove `spec.approval`.
Use a fixed address (a DHCP reservation) to avoid interruptions. An entry
in the name map or the registry does not grant approval. The operator can
also require a registry entry: see [Device policy](#device-policy).

Before each management RPC, the operator checks that the address reports
the approved ID and a MAC matching the object name. Use independent
inventory records to verify that pair and reserve the address.

To approve several devices at once, write the approvals to a file, check
each line against the devices you own, and apply it:

```sh
kubectl get shellydevices -n <namespace> -o json | jq '{
  apiVersion: "v1", kind: "List",
  items: [.items[] | select((.status.deviceID // "") != "" and (.status.address // "") != "") | {
    apiVersion, kind,
    metadata: {name: .metadata.name, namespace: .metadata.namespace},
    spec: {approval: {deviceID: .status.deviceID, address: .status.address}}
  }]
}' > approvals.json

kubectl apply --server-side --field-manager=device-approval -f approvals.json
```

### Device policy

`--device-policy` (`devicePolicy` in the chart) says what a device needs
next to its approval before the operator manages it:

| Value                | Registry entry | Device password                                      |
| -------------------- | -------------- | ---------------------------------------------------- |
| `approved` (default) | not needed     | the key that the profile names                       |
| `registered`         | required       | the device's own key, else the key the profile names |
| `own-password`       | required       | the device's own key only                            |

Both non-default policies require a nonempty `--registry-configmap`
(default `shelly-registry`). Use the new operator image before setting
either policy. Each key is the device object name, derived from the MAC
reported by the device, in lowercase without separators. Each value must
decode as a registry object. Even `{}` counts. A missing ConfigMap or key,
a blank value and JSON null count as absent.

These policies check the entry before each profile Secret read and each
management request, including retries. The dashboard verifies identity
with a read-only probe before resolving a password. Discovery continues to
probe addresses and maintain records under all three policies. Registry
reads and device requests are separate operations. A change cannot recall
a request already in progress.

On reconciliation, a missing entry clears registry labels and the note,
retires the session and gives `InSync` Unknown/`NotRegistered`. The device
keeps its settings. The controller checks again on the next scheduled run
or device event. If the entry returns, the original approval still applies
when the ID and address match. To retire a device, withdraw approval too.
After interrupted enrollment, follow [Device authentication](#device-authentication).

The exporter feed checks the registry on inventory changes and schedules a
refresh once a minute. With `own-password` it also checks for a usable
device key. It writes only host and identity information. An exporter is
a separate client with its own credentials. Verify per-device credential
support and restart or reload it after inventory changes. Allow time for
reconciliation, ConfigMap delivery and reload. If updates fail, consumers
can keep an earlier list. Stop polling separately for immediate removal.
If the devices, the registry or, with `own-password`, the profiles cannot be
read, the feed publishes an empty list and retries until the read works.

A device's own password is a key equal to its object name, in the Secret
that the profile's `passwordSecretRef` names:

```yaml
stringData:
  password: <shared password>
  "3c8a1fec8e3c": <password of this device>
```

With `registered`, only an absent device key permits fallback. An empty
selected key is an error. With `own-password`, every matched profile needs
a password reference and every device needs its own nonempty key. Missing
credentials produce Unknown/`CredentialsError` and stop reconciliation.
Use distinct random values. The operator does not compare them for uniqueness.

Changing the key changes the next login. It does not rotate an enabled
password. When auth is off, an enforcing profile with `auth.enable: true`
can set the selected password. To migrate one device at a time:

1. Verify the running policy is `registered`. Check the entry, approval,
   current protected login, and original profile selection. Save the old
   credential and pin. Prepare other clients and restrict device access
   **before** disabling auth. Stage the new value separately.
2. Pin a selectorless enforce profile with only `auth.enable: false` and
   the working `passwordSecretRef`. Wait for a current `InSync: True`,
   the temporary profile and `AuthRequired: False` with reason `Disabled`.
   A discovery observation alone does not confirm the change.
3. Publish and verify the device key in the labelled Secret. Pin a
   selectorless enforce profile with the same reference and only
   `auth.enable: true`. Wait for auth on, current sync and a protected
   read with the new password.
4. Restore the exact original selection, including any previous pin.
   Confirm it uses the same credential, check other clients and only then
   lift restrictions. If the old login still works and the new one fails,
   restore the previous Secret selection. Keep access restricted during
   recovery and use [Device authentication](#device-authentication) if needed.

Use `own-password` only after every managed device passes these checks.
To return to the shared password, first select `registered` and repeat
the procedure, removing each device key at step 3. Select `approved`
only after verifying the shared logins.

### Accepting a firmware identity change

When several addresses report the same device, discovery warns and keeps
the recorded address if it still answers. Multiple claims or a changed
model, app or generation set the `DiscoveryConflict` condition. An empty
model or app is a recorded value too. Profile selection and live reads wait
until a single answer matches again. A device can age offline while its
identity is in doubt.

For an intentional change, verify the device and all five new values
independently. Add this annotation to the existing ShellyDevice, replacing
the placeholders and using the verified numeric generation.

```yaml
metadata:
  annotations:
    shelly.thirdimpact.io/accept-discovery: >-
      {"deviceID":"<id>","address":"<host>","model":"<model>","app":"<app>","gen":3}
```

The next sweep with a single matching answer consumes the annotation,
refreshes the labels and status, and keeps the spec. This is a one-time
operation. Remove an unused annotation if the device reverts. If a status
write conflicts after consumption, verify the values again before repeating
the step. A changed ID or address still needs its own `spec.approval`.

### Device authentication

The operator checks the approved device ID and the object name derived from
the MAC before each RPC attempt. The digest realm must equal the full ID.
Once authentication has been observed or enrollment starts, the
`AuthRequired` status condition persists across sweeps and restarts.
The separate `status.authEnabled` field still reports the latest observation.
A confirmed disable through the profile sets `AuthRequired` to false.
Discovery uses the sweep start time to order observations. A sweep started
before the disable or in the same second cannot restore the requirement.
A later positive observation establishes it again.

If enrollment is interrupted or the device is reset, confirm its identity
and restore authentication on the device using the profile credential.
The operator requires a fresh challenge before changing auth or Wi-Fi
settings on an enrolled device. After a Wi-Fi write it starts a new session
for the verification read.

### WiFi migration

`spec.config.wifi` manages the device's client networks: `sta` (primary)
and `sta1` (the device's fallback when sta is unreachable). Passwords are
read from Secrets via `passSecretRef`, are never rendered, diffed, or
displayed (devices treat them as write-only), and are injected only at
apply time. Wifi is applied last of all sections -- after auth -- because
it can move the device to another network.

To migrate a fleet to a new network, point `sta` at the new network and
keep `sta1` pointed at the old one: if the sta rollout is wrong, devices
fall back to sta1 instead of being stranded (the controller warns when
`sta` is managed without a `sta1` fallback). If a device becomes
unreachable right after a wifi write, its InSync condition goes
Unknown/`WifiApplied` until discovery re-finds it at its new address --
so `--discovery-cidrs` must cover BOTH the old and new subnets for the
duration of the migration. The new address needs a new
[approval](#device-approval) before the operator manages the device again. See
`config/samples/shelly_v1alpha1_shellyprofile.yaml` for a worked example.

### Firmware auto-update

`spec.config.firmware.autoUpdate: true` keeps devices on the latest
STABLE firmware using the device's own scheduler: the operator ensures
an enabled schedule job calling `Shelly.Update {stage: stable}` exists
(daily at 00:00 device-local time, identical to the job the Shelly app
creates). Any enabled stable-update job satisfies the check regardless
of its timespec, so devices configured via the app are compliant
without rewrites; jobs targeting other stages (beta) are drift and are
deleted under enforce. `autoUpdate: false` enforces the absence of
update jobs; other schedule jobs are never touched.

Pending updates are visible in `status.availableFirmware` (and
`kubectl get shellydevices -o wide`), refreshed by the discovery sweep.
Caution: a firmware update reboots the device, and after reboot a
switch output follows its `initial_state` -- with `initial_state: off`
the load stays off until something turns it back on. Consider managing
`spec.config.switch.initialState: restore_last` alongside auto-update.

The on-device job fails silently: when its update check comes back empty
it does nothing and records nothing, and a fleet has sat a release behind
for days with every job enabled and correct. `spec.updateWhenAvailable:
true` (enforce mode only) has the operator install a pending stable update
itself, by calling `Shelly.Update`, inside `spec.updateWindow` (required;
same shape as `rebootWindow`). At most one device starts per
`--firmware-update-spacing` (default 2m) fleet-wide, so the fleet never
fetches the image in the same second. The device's answer, including a
refusal such as `-114 No update info`, is kept in
`status.lastFirmwareUpdate`. Keep `autoUpdate` on as the fallback.

### Secrets used by a profile

A profile's Secret reference (`spec.config.auth.passwordSecretRef`,
`spec.config.wifi.sta.passSecretRef` and `sta1.passSecretRef`) is honoured
only for a Secret in the same namespace that carries the opt-in label
`shelly.thirdimpact.io/credential: "true"`:

```yaml
apiVersion: v1
kind: Secret
metadata:
  name: wifi-credentials
  labels:
    shelly.thirdimpact.io/credential: "true"
stringData:
  new: <your wifi password>
```

When External Secrets creates the Secret, set the label in the target
template:

```yaml
apiVersion: external-secrets.io/v1
kind: ExternalSecret
spec:
  target:
    template:
      metadata:
        labels:
          shelly.thirdimpact.io/credential: "true"
```

A missing Secret, a missing key and a missing label all give the same
message, and the device's `InSync` condition is Unknown/`CredentialsError`
until the reference resolves.

#### Before upgrading to a release that requires the label

Start with every profile in each device namespace. A list of labelled
Secrets alone cannot identify missing labels. Set `NAMESPACE` to the
namespace to check and list the references without reading Secret values.

```sh
kubectl get shellyprofiles -n "${NAMESPACE:?Set NAMESPACE first}" -o json | jq -r '
  .items[] as $p | $p.spec.config |
  [.auth.passwordSecretRef, .wifi.sta.passSecretRef, .wifi.sta1.passSecretRef][] |
  select(. != null) | [$p.metadata.namespace, $p.metadata.name, .name, .key] | @tsv'
```

For each row, confirm that the named Secret exists in that namespace,
has the label `shelly.thirdimpact.io/credential=true` and includes the
requested key in its data. Compare key names only. If a Secret is generated,
update the target template and verify the resulting Secret before upgrading.
A missing requirement in any of the three references stops configuration
checks for devices using that profile.

### Device UI (LED ring, night mode, button)

`spec.config.ui` manages a plug's LED ring and physical button on models
that expose a `*_ui` component (e.g. PlusPlugUK's `pluguk_ui`); it is a
no-op on devices without one (such as the wired 1PM relays). Fields:
`ledMode` (`power` | `switch` | `off`), `nightMode` (`enable`,
`brightness` 0-100, `activeBetween: ["HH:MM","HH:MM"]` in device-local
time), and `buttonInMode` (`momentary` | `follow` | `flip` | `detached`).
LED colours are intentionally not managed. The operator discovers the
device's `*_ui` component and applies via `<component>.SetConfig`.

### Pinning a device to a profile

`spec.profileRef` on a `ShellyDevice` names the `ShellyProfile`, in the same
namespace, that governs the device; selectors and priorities are then not
considered. Write access to `shellydevices` therefore includes the choice of
a device's profile, and with it the configuration and the Secrets that this
profile references. Keep this in mind when you grant the device editor and
admin roles in `config/rbac/`.

### Other config sections

`spec.config.switch` also covers protection limits: `powerLimit`,
`voltageLimit`, `currentLimit` (all in their native units), and
`autorecoverVoltageErrors`. `spec.config.ble.enable` toggles Bluetooth.
`spec.config.system.timezone` sets `sys.location.tz` (alongside
`ecoMode`); it governs schedule and LED night-mode local-time windows.

### Dashboard

The dashboard is off unless you turn it on, with `dashboard.enabled: true`
in the chart or `--dashboard-bind=:8090` on the binary. The dashboard has
no sign-in of its own; put it behind a proxy that has one, or limit who can
reach it with a NetworkPolicy. The chart can create that policy, and can
limit the host names the dashboard answers to:

```yaml
dashboard:
  enabled: true
  allowedHosts:
    - shelly.example.com
  networkPolicy:
    enabled: true
    from:
      - namespaceSelector:
          matchLabels:
            kubernetes.io/metadata.name: ingress
```

`allowedHosts` (`--dashboard-allowed-hosts`) is off while the list is empty.
Once it is set, loopback and the names of the chart's Service are always
allowed, and a request for any other host name gets a 403. `networkPolicy`
is off by default, needs a network plugin that enforces NetworkPolicy, and
allows `dashboard.networkPolicy.from` on the dashboard port. To allow
scrapes when metrics are enabled, set `dashboard.networkPolicy.metricsFrom`
to the monitoring peers or use a separate policy. Empty lists grant no
access through this policy. Ingress grants from all policies selecting the
pod add together. Check existing policies for the dashboard and any
external health probes before enabling this one.

## Install (Helm)

The chart and image are published to GHCR on each release. Set
`CHART_VERSION` to a published chart version without the leading `v`.
This example switches the dashboard off explicitly across chart versions.
To enable it, check which dashboard settings your chosen chart and image
support.

```sh
helm install shelly-operator oci://ghcr.io/lukeevanstech/charts/shelly-operator \
  --version "${CHART_VERSION:?Set CHART_VERSION to a released version}" \
  --set dashboard.enabled=false \
  --namespace shelly-operator --create-namespace \
  --set 'discovery.cidrs={10.32.8.0/24}'
```

Key values (see `charts/shelly-operator/values.yaml` for the full list):

- `discovery.cidrs`: IPv4 subnets swept for Shelly devices. Empty list
  disables discovery.
- `exporterConfigMap` selects the ConfigMap for shelly_exporter. An empty
  string disables the feed. The operator renders it at startup, even with no
  devices, and refreshes it on approval, identity and reachability changes.
  Each entry pairs a host with its approved `expectedDeviceID`. Only approved
  online devices appear. As with dashboard reads, the feed waits for discovery
  to confirm the identity and labels. If online devices report different IDs
  at one host, that host stays out until the reports agree.
- `devicePolicy`: whether a device also needs a registry entry and a password
  of its own (default `approved`: neither). See [Device policy](#device-policy).
- `dashboard.enabled` / `dashboard.bind`: the read-only dashboard
  (default off; `:8090` when on).

See [Device approval](#device-approval) before enabling management.

### Upgrading to a version with device approval

Devices upgraded from a version without approval have no `spec.approval`.
They keep their configuration. Until approval, the operator skips drift
checks and enforcement and initiates no firmware updates or reboots.
Paused devices report `Paused`. Other offline devices report `Offline`.
For online, unpaused devices awaiting approval, `shelly_device_in_sync`
reads 0 and `shelly_device_in_sync_reason` carries `PendingApproval`.
Expect alerts on those series.

If the feed is enabled, upgrade the exporter to a version that checks
`expectedDeviceID` before upgrading the operator. Arrange for the exporter
to restart when the ConfigMap changes, including when approval is withdrawn.
Devices leave the inventory until approved.

1. Update the CRDs first, from a checkout of the new version. `helm upgrade`
   does not do it, and without the new CRD the API server drops the new
   fields:

   ```sh
   kubectl apply --server-side --force-conflicts -f charts/shelly-operator/crds/
   ```

   With the new CRDs in place you can approve devices while the old operator
   still runs. It ignores `spec.approval`, and the new one uses it after its
   first sweep, so those devices are unmanaged only until then. The old
   operator does not record the ID: take it from your inventory, or from the
   `id` that the device reports at `http://<address>/shelly`, and check that it
   ends with the name of the object. Use `status.address` as the address. An
   old operator that rewrites a device's labels removes the approval, so check
   that every approval is still there just before step 2.
2. Upgrade the operator. Set `discovery.cidrs` (or `--discovery-cidrs`)
   to cover the devices. With discovery disabled, waiting cannot populate
   `status.deviceID`.
3. After a sweep, compare the recorded IDs and addresses with your inventory.
   Check discovery logs for ambiguous replies and creation limits if records
   are missing. Resolve discrepancies and leave devices with missing or
   unverified identities out of the approval file.
4. Review the file before applying it as described under
   [Device approval](#device-approval).

## Getting Started

### Prerequisites
- go version v1.24.6+
- docker version 17.03+.
- kubectl version v1.11.3+.
- Access to a Kubernetes v1.11.3+ cluster.

### To Deploy on the cluster
**Build and push your image to the location specified by `IMG`:**

```sh
make docker-build docker-push IMG=<some-registry>/shelly-operator:tag
```

**NOTE:** This image ought to be published in the personal registry you specified.
And it is required to have access to pull the image from the working environment.
Make sure you have the proper permission to the registry if the above commands don't work.

**Install the CRDs into the cluster:**

```sh
make install
```

**Deploy the Manager to the cluster with the image specified by `IMG`:**

```sh
make deploy IMG=<some-registry>/shelly-operator:tag
```

> **NOTE**: If you encounter RBAC errors, you may need to grant yourself cluster-admin
privileges or be logged in as admin.

**Create instances of your solution**
You can apply the samples (examples) from the config/sample:

```sh
kubectl apply -k config/samples/
```

>**NOTE**: Ensure that the samples has default values to test it out.

### To Uninstall
**Delete the instances (CRs) from the cluster:**

```sh
kubectl delete -k config/samples/
```

**Delete the APIs(CRDs) from the cluster:**

```sh
make uninstall
```

**UnDeploy the controller from the cluster:**

```sh
make undeploy
```

## Project Distribution

Following the options to release and provide this solution to the users.

### By providing a bundle with all YAML files

1. Build the installer for the image built and published in the registry:

```sh
make build-installer IMG=<some-registry>/shelly-operator:tag
```

**NOTE:** The makefile target mentioned above generates an 'install.yaml'
file in the dist directory. This file contains all the resources built
with Kustomize, which are necessary to install this project without its
dependencies.

2. Using the installer

Users can just run 'kubectl apply -f <URL for YAML BUNDLE>' to install
the project, i.e.:

```sh
kubectl apply -f https://raw.githubusercontent.com/<org>/shelly-operator/<tag or branch>/dist/install.yaml
```

### By providing a Helm Chart

1. Build the chart using the optional helm plugin

```sh
kubebuilder edit --plugins=helm/v2-alpha
```

2. See that a chart was generated under 'dist/chart', and users
can obtain this solution from there.

**NOTE:** If you change the project, you need to update the Helm Chart
using the same command above to sync the latest changes. Furthermore,
if you create webhooks, you need to use the above command with
the '--force' flag and manually ensure that any custom configuration
previously added to 'dist/chart/values.yaml' or 'dist/chart/manager/manager.yaml'
is manually re-applied afterwards.

## Contributing

Open an issue or a pull request. Run `make lint test` first; after changing an
API type, also run `make manifests generate chart-crds schemas` and commit the
result.

**NOTE:** Run `make help` for more information on all potential `make` targets

More information can be found via the [Kubebuilder Documentation](https://book.kubebuilder.io/introduction.html)

## License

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

