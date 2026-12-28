# Changelog

## Unreleased

### Device approval

After the upgrade the operator manages a device only once `spec.approval`
names its ID and address. Devices without one keep their configuration, but
get no drift checks, enforcement or firmware updates, and leave the exporter
feed. Follow [Upgrading to a version with device approval](README.md#upgrading-to-a-version-with-device-approval):
CRDs first, then the approvals, then the operator. Upgrade the exporter to a
version that checks `expectedDeviceID` before the operator.

### Upgrading profiles

Before upgrading, label every Secret referenced by the following fields
with `shelly.thirdimpact.io/credential: "true"`. This includes existing Secrets.

- `spec.config.auth.passwordSecretRef`
- `spec.config.wifi.sta.passSecretRef`
- `spec.config.wifi.sta1.passSecretRef`

For External Secrets, put the label in the target template and wait for it
to appear on each generated Secret. See [Secrets used by a profile](README.md#secrets-used-by-a-profile).
A missing label, Secret or key yields `CredentialsError` on the device's
`InSync` condition and stops configuration until corrected.

### Device policy

`--device-policy` (`devicePolicy` in the chart) can require a registry entry
and a password per device before the operator manages a device. The default,
`approved`, keeps the current behaviour. See [Device policy](README.md#device-policy).
