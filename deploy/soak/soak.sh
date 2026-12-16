#!/usr/bin/env bash
# The soak suite (RFC 011 slice 4) against an installed rbxsoak instance:
# every testdata/soak workflow submitted over the API (runbox submit, SSE
# follow), its end state and log checked, then the server-side features
# (vars, secrets, environments, approval, webhooks, cancel, re-run).
#
#   sudo ./soak.sh [rounds]       (from the bundle dir; default 1 round)
#
# Exit 0 only if every check of every round passed. Leaves no sandbox. The
# leftover checks count every rbxsoak-* container: run examples.sh (same
# prefix) before or after, not alongside, or they fail on its sandboxes.
set -uo pipefail
cd "$(dirname "$0")" || exit 1

suite="${SOAK_SUITE:-suite}"
rb=/opt/rbxsoak/bin/runbox
api=http://127.0.0.1:18740
rounds="${1:-1}"
export RUNBOX_SERVER=$api
RUNBOX_TOKEN="$(cat /etc/rbxsoak/admin.token)"
export RUNBOX_TOKEN
fails=0 checks=0
log=$(mktemp -d /tmp/rbxsoak.XXXXXX)

ok() { checks=$((checks + 1)); echo "  ok   $*"; }
bad() { checks=$((checks + 1)) fails=$((fails + 1)); echo "  FAIL $*"; }
check() { local what="$1"; shift; if "$@"; then ok "$what"; else bad "$what"; fi; }

# run_json ID: the run as JSON
run_json() { curl -fsS -H "Authorization: Bearer $RUNBOX_TOKEN" "$api/api/v1/runs/$1"; }
state() { run_json "$1" | jq -r .state; }
job_state() { run_json "$1" | jq -r --arg j "$2" '.jobs[] | select(.name == $j) | .state'; }
# wait_end ID [secs]: until the run is finished
wait_end() {
  local s
  for _ in $(seq "${2:-300}"); do
    s="$(state "$1")"
    case "$s" in queued | assigned | running | waiting) sleep 1 ;; *) return 0 ;; esac
  done
  return 1
}
logs() { $rb logs "$1" >"$log/$1.log" 2>&1; cat "$log/$1.log"; }
has() { grep -q -- "$2" <<<"$1"; }

# submit FILE [flags]: submits, follows, prints the run id
submit() { $rb submit "$@" | head -1; }
expect_run() { # name file want-state [submit flags]
  local name="$1" file="$2" want="$3"; shift 3
  local id
  id="$(submit "$@" "$suite/$file")"
  [[ -n "$id" ]] || { bad "$name: submit"; return 1; }
  wait_end "$id" || { bad "$name: did not end"; return 1; }
  check "$name: state $want (got $(state "$id"))" test "$(state "$id")" = "$want"
  LAST=$id
}

leftovers() { docker ps -aq --filter label=io.bbb.sandbox.managed=true --filter name='^rbxsoak-' | wc -l; }

setup_values() {
  $rb vars set SOAK_VAR global >/dev/null
  $rb vars set -scope workflow:values SOAK_WF wf >/dev/null
  printf 'sekrit-%s' "$RANDOM$RANDOM" >"$log/secret"
  $rb secrets set -file "$log/secret" SOAK_SECRET >/dev/null
  printf other-secret | $rb secrets set SOAK_OTHER >/dev/null
  printf staging-secret | $rb secrets set -scope environment:staging SOAK_ENV >/dev/null
  $rb workflows push -name triggers "$suite/triggers.yml" >/dev/null
  $rb workflows push -name approval "$suite/approval.yml" >/dev/null
}

# hook EVENT BODY: delivers a signed GitHub webhook, prints the run ids
hook() {
  local sig
  sig="$(printf %s "$2" | openssl dgst -sha256 -hmac "$(cat /etc/rbxsoak/hooks.secret)" -r | cut -d' ' -f1)"
  curl -fsS -H "X-GitHub-Event: $1" -H "X-GitHub-Delivery: soak-$1-$RANDOM$RANDOM" \
    -H "X-Hub-Signature-256: sha256=$sig" -H 'Content-Type: application/json' \
    --data-binary "$2" "$api/api/v1/hooks/github" | jq -r '.runs[]?'
}

soak_basics() {
  expect_run basics basics.yml succeeded
  local l; l="$(logs "$LAST")"
  check "basics: matrix include ran" has "$l" "matrix 9 c yes"
  check "basics: continue-on-error" has "$l" continue-on-error-ok
  expect_run isolation isolation.yml succeeded
  expect_run services services.yml succeeded
  check "services: reached" has "$(logs "$LAST")" services-ok
}

soak_storage() {
  expect_run storage storage.yml succeeded
  check "storage: artifact listed" has "$($rb artifacts list "$LAST" 2>&1)" out
  expect_run "storage again" storage.yml succeeded
  local l; l="$(logs "$LAST")"
  check "storage: runbox cache restored" has "$l" "cache-hit runbox"
  check "storage: actions/cache restored" has "$l" "cache-hit actions"
}

soak_values() {
  expect_run values values.yml succeeded -input n=3 -input who=soak
  local l; l="$(logs "$LAST")"
  check "values: secret masked" has "$l" "secret is \*\*\*"
  check "values: secret never in the log" bash -c "! grep -qF '$(cat "$log/secret")' '$log/$LAST.log'"
  check "values: base64 masked" bash -c "! grep -qF '$(base64 <"$log/secret")' '$log/$LAST.log'"
  check "values: allow-list" has "$l" narrowed-ok
}

soak_timeout() {
  expect_run timeout timeout.yml failed
  check "timeout: step" test "$(job_state "$LAST" step)" = failed
  check "timeout: job ($(job_state "$LAST" job))" bash -c "[[ '$(job_state "$LAST" job)' =~ ^(failed|timed-out)$ ]]"
  check "timeout: dependant skipped" test "$(job_state "$LAST" after)" = skipped
  check "timeout: other job" test "$(job_state "$LAST" fine)" = succeeded
}

soak_cancel() {
  local id
  id="$(submit "$suite/cancel.yml")"
  for _ in $(seq 120); do has "$($rb logs "$id" 2>&1)" started-long && break; sleep 1; done
  $rb cancel "$id" >/dev/null
  wait_end "$id" 60
  check "cancel: cancelled ($(state "$id"))" test "$(state "$id")" = cancelled
  # the sandbox is removed on cancel; sysbox takes a few seconds for it
  for _ in $(seq 30); do [[ "$(leftovers)" == 0 ]] && break; sleep 1; done
  check "cancel: no sandbox left ($(leftovers))" test "$(leftovers)" = 0
}

soak_rerun() {
  rm -f /var/lib/rbxsoak/volumes/data/rerun-marker
  expect_run rerun rerun.yml failed
  local first=$LAST id
  touch /var/lib/rbxsoak/volumes/data/rerun-marker
  id="$($rb rerun -failed -json "$first" | jq -r .id)"
  wait_end "$id"
  check "rerun -failed: succeeded ($(state "$id"))" test "$(state "$id")" = succeeded
  check "rerun: rerunOf" test "$(run_json "$id" | jq -r .rerunOf)" = "$first"
  rm -f /var/lib/rbxsoak/volumes/data/rerun-marker
}

soak_environments() {
  expect_run environments environments.yml failed
  check "env: staging ran" test "$(job_state "$LAST" stage)" = succeeded
  check "env: prod refused" test -n "$(run_json "$LAST" | jq -r '.jobs[] | select(.name=="deploy") | .refused // empty')"
}

push_body() { printf '{"ref":"refs/heads/%s","after":"%040d","repository":{"full_name":"soak/repo","default_branch":"main"},"sender":{"login":"soak"},"commits":[]}' "$1" "$RANDOM"; }
pr_body() { # head repo
  printf '{"action":"opened","repository":{"full_name":"soak/repo","default_branch":"main"},"sender":{"login":"soak"},"pull_request":{"head":{"ref":"f","sha":"%040d","repo":{"full_name":"%s"}},"base":{"ref":"main"}}}' "$RANDOM" "$1"
}

soak_triggers() {
  local ids id
  ids="$(hook push "$(push_body main)")"
  # push to main fires triggers and approval
  for id in $ids; do
    case "$(run_json "$id" | jq -r .workflow)" in
      triggers) wait_end "$id"; check "hook push: triggers ran" test "$(state "$id")" = succeeded
        check "hook push: has secret" has "$(logs "$id")" has-secret ;;
      approval)
        for _ in $(seq 30); do [[ "$(state "$id")" == waiting ]] && break; sleep 1; done
        check "approval: waiting" test "$(state "$id")" = waiting
        $rb approve "$id" >/dev/null
        wait_end "$id"
        check "approval: approved run succeeded ($(state "$id"))" test "$(state "$id")" = succeeded ;;
    esac
  done
  check "hook push: 2 runs ($(wc -w <<<"$ids"))" test "$(wc -w <<<"$ids")" = 2
  check "hook push other: no run" test -z "$(hook push "$(push_body other)")"
  ids="$(hook pull_request "$(pr_body soak/repo)")"
  check "hook same-repo pr: one run" test "$(wc -w <<<"$ids")" = 1
  for id in $ids; do wait_end "$id"; check "same-repo pr: succeeded" test "$(state "$id")" = succeeded; done
  ids="$(hook pull_request "$(pr_body fork/repo)")"
  check "hook fork pr: one run" test "$(wc -w <<<"$ids")" = 1
  for id in $ids; do
    check "fork pr: untrusted" test "$(run_json "$id" | jq -r .untrusted)" = true
    wait_end "$id"
    # Q44: no backend here meets the untrusted preset, so it fails closed
    check "fork pr: fails closed ($(state "$id"))" test "$(state "$id")" = failed
    check "fork pr: isolation_unavailable" has "$(logs "$id")" isolation_unavailable
  done
}

setup_values
for r in $(seq "$rounds"); do
  echo "== round $r"
  soak_basics
  soak_storage
  soak_values
  soak_timeout
  soak_cancel
  soak_rerun
  soak_environments
  soak_triggers
  sleep 2
  check "round $r: no sandbox left ($(leftovers))" test "$(leftovers)" = 0
done
echo "soak: $checks checks, $fails failed (logs in $log)"
[[ $fails -eq 0 ]]
