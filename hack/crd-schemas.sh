#!/usr/bin/env bash
# Writes a JSON schema per CRD version for kubeconform and yaml-language-server,
# laid out like datreeio/CRDs-catalog: schemas/<group>/<kind>_<version>.json.
# Strict like that catalog: unknown fields are errors unless the CRD allows them.
# Consumers point kubeconform at
#   -schema-location 'https://raw.githubusercontent.com/LukeEvansTech/shelly-operator/main/schemas/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
# or yaml-language-server at the same path for one kind. Run via `make schemas`.
set -euo pipefail
cd "$(dirname "$0")/.."
for crd in config/crd/bases/*.yaml; do
	group=$(yq '.spec.group' "$crd")
	kind=$(yq '.spec.names.kind | downcase' "$crd")
	mkdir -p "schemas/$group"
	for v in $(yq '.spec.versions[].name' "$crd"); do
		yq -o json ".spec.versions[] | select(.name == \"$v\") | .schema.openAPIV3Schema" "$crd" |
			jq 'walk(if type == "object" and (.properties | type) == "object"
                  and (has("additionalProperties") | not)
                  and (has("x-kubernetes-preserve-unknown-fields") | not)
               then . + {additionalProperties: false} else . end)' \
				>"schemas/$group/${kind}_$v.json"
	done
done
