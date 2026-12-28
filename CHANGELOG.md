# Changelog

## Unreleased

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
