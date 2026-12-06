#!/usr/bin/env bash
# Checks what Argo CD applies, with no cluster and no Azure identity.
# .github/workflows/manifests.yml runs it on every pull request. Run it from
# the repo root to make the same checks locally. It needs kustomize, helm,
# kubeconform, yq and jq on PATH. The workflow installs pinned kustomize,
# helm and kubeconform; yq and jq come with the runner.
#
# 1. Every kustomization in Git that isn't a Component, as committed.
#    Components build only inside the bases that list them.
# 2. The argocd/apps chart: helm lint --strict, then a render with its
#    example values.
# 3. Each source of the Applications from step 2, as Argo CD applies it:
#    - A path with a kustomize block is built in a copy of its folder after
#      the block is applied the way Argo CD applies it: kustomize edit set
#      image for each image, then the patches added to the kustomization's
#      own. A base change that breaks an inline patch fails here: a patch
#      that errors, a patch target that matches no resource, or a
#      *_FROM_ARGOCD or ACR_LOGIN_SERVER placeholder left in the output.
#    - A chart is pulled at its pinned version and rendered with its value
#      files, where $values is this checkout, then its valuesObject, which
#      wins, as in Argo CD. CRDs are included, and only these renders skip
#      them in kubeconform, which has no schema for a CustomResourceDefinition.
#      Helm rejects a key a chart doesn't know only when the chart's
#      values.schema.json closes its top level with additionalProperties:
#      false. For any other chart, each top-level key in our values files and
#      valuesObject must be a top-level key of the chart's own values.yaml, a
#      key that file mentions in a comment, or global. Only top-level keys are
#      compared, so a misspelt nested key still passes. A key the chart reads
#      but never mentions in its values.yaml fails too: add it to known_keys.
#    - A path with no kustomize block must be a kustomization, which step 1
#      built.
#    - A source with only a ref serves values files to the charts. Any other
#      source, such as one with both chart and kustomize or a helm block with
#      no chart, fails.
#    A field this script doesn't apply fails the check rather than being
#    skipped, so the script grows with the Applications.
#
# Every output goes through kubeconform. Every check runs, even after one
# fails, and the script exits 1 at the end if any did: a build or render
# error, an output with no resources, or a schema error.
set -euo pipefail

# The schemas are pinned, so every run checks against the same ones. Bump
# K8S_VERSION and the kubernetes-json-schema commit by hand when the cluster
# moves to a new minor version (kubernetes_version in infra/platform), and
# the CRDs catalog commit when an operator upgrade brings a new CRD version.
# The component READMEs repeat these in their Validate commands, so update
# them too. This lists every file to change:
#   grep -rlE 'e62c03bd5a52|b50f3fbc4516|kubernetes-version 1\.37' k8s argocd .github
K8S_VERSION=1.37.0
K8S_SCHEMAS='https://raw.githubusercontent.com/yannh/kubernetes-json-schema/e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1/{{.NormalizedKubernetesVersion}}-standalone{{.StrictSuffix}}/{{.ResourceKind}}{{.KindSuffix}}.json'
CRDS_CATALOG='https://raw.githubusercontent.com/datreeio/CRDs-catalog/b50f3fbc45169a14b6d2d3f767b32fd96ef4a3fa/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'

root=$PWD
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/kubeconform-cache" "$work/charts"
# Helm keeps its config, repository cache and registry login here, so the
# caller's own Helm setup can't change a render.
export HELM_CACHE_HOME="$work/helm/cache" HELM_CONFIG_HOME="$work/helm/config" HELM_DATA_HOME="$work/helm/data"

failed=

# Schemas are fetched once per run into the cache. Extra arguments go to
# kubeconform.
conform() {
  kubeconform -strict -summary -cache "$work/kubeconform-cache" \
    -kubernetes-version "$K8S_VERSION" \
    -schema-location "$K8S_SCHEMAS" -schema-location "$CRDS_CATALOG" "$@" -
}

# check [--skip-crds] NAME COMMAND...: runs the command, then kubeconform on
# its output. Records NAME as failed on a command error, an empty output or
# a schema error. The pinned Kubernetes schemas have none for
# CustomResourceDefinition, so --skip-crds, for the chart renders only,
# skips that one kind: the CRDs a chart installs. A custom resource with no
# schema in the catalog still fails, and so does a CRD anywhere else.
check() {
  local name out
  local -a skip=()
  if [[ $1 == --skip-crds ]]; then
    skip=(-skip apiextensions.k8s.io/v1/CustomResourceDefinition)
    shift
  fi
  name=$1
  shift
  if ! out=$("$@"); then
    failed="$failed $name"
  elif [[ -z "$out" ]]; then
    echo "$name renders no resources."
    failed="$failed $name"
  elif ! conform ${skip[@]+"${skip[@]}"} <<< "$out"; then
    failed="$failed $name"
  fi
}

kustomization_file() {
  local name
  for name in kustomization.yaml kustomization.yml Kustomization; do
    if [[ -f "$1/$name" ]]; then
      printf '%s\n' "$1/$name"
      return 0
    fi
  done
  return 1
}

# 1. Every kustomization in Git, as committed.
count=0
while IFS= read -r -d '' file; do
  dir=$(dirname "$file")
  if grep -Eq "^kind:[[:space:]]*(Component|\"Component\"|'Component')([[:space:]]+#.*)?[[:space:]]*$" "$file"; then
    echo "== $dir: Component, built by the bases that use it"
    continue
  fi
  count=$((count + 1))
  echo "== $dir"
  check "$dir" kustomize build "$dir"
done < <(git ls-files -z -- ':(glob)**/kustomization.yaml' ':(glob)**/kustomization.yml' ':(glob)**/Kustomization')
if [[ $count -eq 0 ]]; then
  echo "No kustomization found, other than Components."
  failed="$failed (no-kustomization)"
fi

# 2. The argocd/apps chart.
echo "== argocd/apps"
apps=
if ! helm lint --strict argocd/apps -f argocd/apps/values.example.yaml \
  || ! apps=$(helm template root argocd/apps -n argocd -f argocd/apps/values.example.yaml); then
  failed="$failed argocd/apps"
  apps=
elif [[ -z "$apps" ]]; then
  echo "argocd/apps renders no resources."
  failed="$failed argocd/apps"
elif ! conform <<< "$apps"; then
  failed="$failed argocd/apps"
fi

# 3a. A path source with a kustomize block, built as Argo CD builds it.
# Takes the Application's name and the source as JSON.
build_kustomize_source() {
  local app=$1 src=$2 path copy kfile image patches out docs target bad=
  path=$(jq -r .path <<< "$src")
  copy=$(mktemp -d "$work/kustomize-$app.XXXX")
  # The whole top-level folder, so the bases an overlay points at come too.
  cp -R "$root/${path%%/*}" "$copy/" || return 1
  kfile=$(kustomization_file "$copy/$path") || {
    echo "$path has no kustomization file." >&2
    return 1
  }
  while IFS= read -r image; do
    (cd "$copy/$path" && kustomize edit set image "$image") || return 1
  done < <(jq -r '.kustomize.images // [] | .[]' <<< "$src")
  patches=$(jq -c '.kustomize.patches // empty' <<< "$src")
  if [[ -n "$patches" ]]; then
    PATCHES=$patches yq -i '.patches = (.patches // []) + env(PATCHES)' "$kfile" || return 1
  fi
  out=$(kustomize build "$copy/$path") || return 1

  # kustomize skips a patch whose target matches nothing, so a base change
  # that moves a target still builds. Each target must select at least one
  # resource, by the fields kustomize matches on, where name is a regex.
  docs=$(yq ea -o=json -I0 '[.]' <<< "$out") || return 1
  while IFS= read -r target; do
    if ! jq -e --argjson t "$target" '[.[] | select(
        ($t.kind == null or .kind == $t.kind)
        and ($t.name == null or (.metadata.name | test("^(" + $t.name + ")$")))
        and ($t.namespace == null or .metadata.namespace == $t.namespace)
        and ($t.group == null or (.apiVersion | if contains("/") then split("/")[0] else "" end) == $t.group)
        and ($t.version == null or (.apiVersion | split("/") | last) == $t.version)
      )] | length > 0' <<< "$docs" >/dev/null; then
      echo "$app: patch target $target matches no resource." >&2
      bad=1
    fi
  done < <(jq -c '.kustomize.patches // [] | .[] | .target // empty' <<< "$src")
  if jq -e '[.kustomize.patches // [] | .[] | .target // {} | keys[]
      | select(IN("kind", "name", "namespace", "group", "version") | not)] | length > 0' <<< "$src" >/dev/null; then
    echo "$app: a patch target uses a selector this script doesn't check. Teach $0 to check it." >&2
    bad=1
  fi

  # The bases carry placeholders, *_FROM_ARGOCD and ACR_LOGIN_SERVER, that
  # only the Application's images and patches fill in. One left over means
  # an image or patch no longer lands where it should.
  if grep -nE 'FROM_ARGOCD|ACR_LOGIN_SERVER' <<< "$out" >&2; then
    echo "$app: the placeholders above are left after its kustomize block." >&2
    bad=1
  fi
  [[ -z "$bad" ]] || return 1
  printf '%s\n' "$out"
}

# Top-level values keys the key check in render_chart_source accepts for any
# chart: global, which Helm gives every chart, and any key a chart reads
# without mentioning it in its values.yaml, even in a comment.
known_keys=(global)

# 3b. A chart source, rendered as Argo CD renders it. Takes the
# Application's name and namespace, and the source with the Application's
# other sources by ref name, as JSON.
render_chart_source() {
  local app=$1 namespace=$2 src=$3 repo chart version release ref dir file tmp attempt
  local ours defaults theirs unknown i
  local -a values=() pull=()
  if [[ -z "$namespace" ]]; then
    echo "$app has no destination namespace to render its chart into." >&2
    return 1
  fi
  repo=$(jq -r .src.repoURL <<< "$src")
  chart=$(jq -r .src.chart <<< "$src")
  version=$(jq -r .src.targetRevision <<< "$src")
  release=$(jq -r --arg app "$app" '.src.helm.releaseName // $app' <<< "$src")

  # A chart is pulled once per run, however many sources use it, with up to
  # three tries for a repository blip. It lands in its cache folder only
  # once a pull succeeds, so a failed pull leaves nothing for the next source
  # of the same chart to mistake for it. A repoURL with no scheme is an OCI
  # registry, as Argo CD reads it.
  dir="$work/charts/$(tr -c 'A-Za-z0-9._-' _ <<< "$repo/$chart/$version")"
  if [[ ! -d "$dir" ]]; then
    if [[ "$repo" == *://* && "$repo" != oci://* ]]; then
      pull=(helm pull "$chart" --repo "$repo" --version "$version")
    else
      pull=(helm pull "oci://${repo#oci://}/$chart" --version "$version")
    fi
    for attempt in 1 2 3; do
      tmp=$(mktemp -d "$work/charts/pull.XXXX") || return 1
      if "${pull[@]}" -d "$tmp" >&2; then
        mv "$tmp" "$dir" || return 1
        break
      fi
      rm -rf "$tmp"
      if [[ $attempt -eq 3 ]]; then
        echo "$app: couldn't pull $chart $version from $repo after 3 tries. The repository may be down, or the chart name or version may be wrong." >&2
        return 1
      fi
      sleep 5
    done
  fi

  if ! jq -e '.src.helm.valueFiles | . == null or type == "array"' <<< "$src" >/dev/null; then
    echo "$app: helm.valueFiles isn't a list." >&2
    return 1
  fi
  while IFS= read -r file; do
    ref=${file%%/*}
    if [[ "$file" != \$*/* ]] || ! jq -e --arg ref "${ref#\$}" '.refs[$ref] | . != null and .chart == null' <<< "$src" >/dev/null; then
      echo "$app: value file $file isn't \$<ref>/<path> on a Git source of this Application." >&2
      return 1
    fi
    values+=(-f "$root/${file#*/}")
  done < <(jq -r '.src.helm.valueFiles // [] | .[]' <<< "$src")
  if jq -e '.src.helm.valuesObject' <<< "$src" >/dev/null; then
    jq '.src.helm.valuesObject' <<< "$src" > "$dir/values-object-$release.json"
    values+=(-f "$dir/values-object-$release.json")
  fi

  # Unless the chart's schema closes its top level, after a root $ref, a
  # misspelt key renders as if it were unset. Compare our top-level keys with
  # the chart's instead: its values.yaml's own, the keys it mentions only in
  # a comment, and known_keys. No schema, or one we can't read, counts as
  # open.
  if ! tar -xzOf "$dir"/*.tgz "$chart/values.schema.json" 2>/dev/null \
    | jq -e '(if has("$ref") then getpath(.["$ref"] | ltrimstr("#/") | split("/")) else . end).additionalProperties == false' >/dev/null; then
    ours=$(for ((i = 1; i < ${#values[@]}; i += 2)); do yq -o yaml '. // {} | keys | .[]' "${values[i]}" || exit; done | sort -u) || return 1
    defaults=$(helm show values "$dir"/*.tgz) || return 1
    theirs=$(yq -o yaml '. // {} | keys | .[]' <<< "$defaults") || return 1
    theirs+=$'\n'$(sed -nE 's/^#+ *([A-Za-z0-9_.-]+):.*/\1/p' <<< "$defaults")
    unknown=$(comm -23 <(printf '%s\n' "$ours") <(printf '%s\n' "$theirs" "${known_keys[@]}" | sort -u))
    if [[ -n "$unknown" ]]; then
      echo "$app: values key(s) ${unknown//$'\n'/, } aren't in chart $chart's values.yaml. Helm wouldn't reject them, so a misspelt key would pass unnoticed. If the chart does read one, add it to known_keys in $0." >&2
      return 1
    fi
  fi

  helm template "$release" "$dir"/*.tgz --namespace "$namespace" \
    --kube-version "$K8S_VERSION" --include-crds ${values[@]+"${values[@]}"}
}

# 3. Each source of the rendered Applications. Each line is one source, with
# its Application's name and namespace and the Application's sources by ref.
# Like Argo CD, an Application reads sources when it lists any and source
# otherwise. One with neither gives a line with a null source, and a source
# that isn't an object gives a line of its own, so each fails below as its
# own Application rather than breaking the read for every other one.
sources_failed() {
  [[ " $failed " == *" argocd/apps-sources "* ]] || failed="$failed argocd/apps-sources"
}
sources=
if [[ -n "$apps" ]]; then
  if ! sources=$(yq ea -o=json -I0 '[select(.kind == "Application")]' <<< "$apps" | jq -c '
      .[] | ((.metadata | objects | .name) // null) as $app | ((.spec | objects) // {}) as $spec
      | (($spec.destination | objects | .namespace) // null) as $ns
      | ($spec.sources // null) as $many | ($spec.source // null) as $one
      | [if ($many | type) == "array" and ($many | length) > 0 then $many[]
         elif $many != null and ($many | type) != "array" then $many
         else $one end | select(. != null)] as $srcs
      | ($srcs | map(select(type == "object" and (.ref | type) == "string") | {(.ref): .}) | add // {}) as $refs
      | (if $srcs == [] then [null] else $srcs end)[] | {app: $app, ns: $ns, refs: $refs, src: .}'); then
    echo "Couldn't read the Applications from the argocd/apps render."
    sources_failed
    sources=
  elif [[ -z "$sources" ]]; then
    echo "argocd/apps rendered no Application sources, so step 3 would check nothing."
    sources_failed
  fi
fi
if [[ -n "$sources" ]]; then
  while IFS= read -r line; do
    # Each read is guarded, so one malformed Application is recorded as
    # failed and the loop goes on.
    if ! app=$(jq -er .app <<< "$line"); then
      echo "An Application in the argocd/apps render has no name. Its source: $(jq -c '.src | if type == "object" then {repoURL, path, chart} else . end' <<< "$line" 2>/dev/null)"
      sources_failed
      continue
    fi
    if ! jq -e '.src | type == "object"' <<< "$line" >/dev/null; then
      echo "== Application $app"
      if jq -e '.src == null' <<< "$line" >/dev/null; then
        echo "$app has no source or sources."
      else
        echo "$app has a source that isn't an object: $(jq -c .src <<< "$line")"
      fi
      failed="$failed app/$app"
      continue
    fi
    # The fields this script knows how to apply. Anything else fails.
    if ! unknown=$(jq -r '[(.src | keys - ["repoURL", "targetRevision", "chart", "path", "ref", "helm", "kustomize"]),
      (.src.helm // {} | keys - ["releaseName", "valueFiles", "valuesObject"] | map("helm." + .)),
      (.src.kustomize // {} | keys - ["images", "patches"] | map("kustomize." + .))] | flatten | join(", ")' <<< "$line"); then
      echo "== Application $app"
      echo "Couldn't read $app's source."
      failed="$failed app/$app"
      continue
    fi
    if [[ -n "$unknown" ]]; then
      echo "== Application $app"
      echo "$app has fields this script doesn't apply: $unknown. Teach $0 to apply them."
      failed="$failed app/$app"
    elif jq -e '.src.chart and .src.kustomize' <<< "$line" >/dev/null; then
      echo "== Application $app"
      echo "$app has a source with both chart and kustomize. The chart render would skip the kustomize block."
      failed="$failed app/$app"
    elif jq -e '.src.helm and (.src.chart | not)' <<< "$line" >/dev/null; then
      echo "== Application $app"
      echo "$app has a source with a helm block but no chart. Argo CD would render its path as a Helm chart, which this script doesn't do."
      failed="$failed app/$app"
    elif jq -e '.src.chart' <<< "$line" >/dev/null; then
      echo "== Application $app: chart $(jq -r '"\(.src.chart) \(.src.targetRevision), release \(.src.helm.releaseName // .app)"' <<< "$line")"
      check --skip-crds "app/$app/$(jq -r '.src.helm.releaseName // .src.chart' <<< "$line")" \
        render_chart_source "$app" "$(jq -r '.ns | strings' <<< "$line")" "$line"
    elif jq -e '.src.kustomize' <<< "$line" >/dev/null; then
      echo "== Application $app: $(jq -r .src.path <<< "$line") with its kustomize block"
      check "app/$app" build_kustomize_source "$app" "$(jq -c .src <<< "$line")"
    elif path=$(jq -er '.src.path' <<< "$line"); then
      if ! kustomization_file "$path" >/dev/null; then
        echo "== Application $app"
        echo "$app's path $path has no kustomization file, so nothing here checks it."
        failed="$failed app/$app"
      fi
    elif jq -e '.src.ref | type == "string"' <<< "$line" >/dev/null; then
      # A ref-only source serves values files to the chart sources, which
      # are checked with them.
      :
    else
      echo "== Application $app"
      echo "$app has a source with no chart, kustomize block, path or ref, so nothing here checks it."
      failed="$failed app/$app"
    fi
  done <<< "$sources"
fi

if [[ -n "$failed" ]]; then
  echo "Failed:$failed"
  exit 1
fi
echo "All manifests are valid."
