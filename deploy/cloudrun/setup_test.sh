#!/usr/bin/env bash
# Tests setup.sh: how it reads the "Report a problem" address (SUPPORT), and
# how it updates the service, against a fake gcloud. Needs no gcloud and
# changes nothing: run it with `bash deploy/cloudrun/setup_test.sh`.
set -uo pipefail
SETUP="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/setup.sh"
fails=0

# ok INPUT WANT: setup.sh takes INPUT and makes it WANT.
ok() {
  local got
  if ! got=$(bash "$SETUP" --check-support "$1" 2>&1); then
    echo "FAIL: '$1' was refused: $got"
    fails=$((fails + 1))
  elif [ "$got" != "$2" ]; then
    echo "FAIL: '$1' became '$got', want '$2'"
    fails=$((fails + 1))
  fi
}

# refused INPUT: setup.sh stops on INPUT, saying why.
refused() {
  local got
  if got=$(bash "$SETUP" --check-support "$1" 2>&1); then
    echo "FAIL: '$1' was taken as '$got', want it refused"
    fails=$((fails + 1))
  elif [[ "$got" != Stopped:* ]]; then
    echo "FAIL: '$1' was refused without saying why: $got"
    fails=$((fails + 1))
  fi
}

ok '' ''
ok help@example.com mailto:help@example.com
ok Help@Example.com mailto:Help@Example.com
ok https://example.com/help https://example.com/help
ok HTTPS://Example.com/Help https://Example.com/Help
ok Https://example.com https://example.com
ok mailto:help@example.com mailto:help@example.com
ok MAILTO:help@example.com mailto:help@example.com
ok MAILTO:Help@X.com mailto:Help@X.com
refused http://example.com/help
refused HTTP://example.com/help
refused ftp://example.com
refused 'help @example.com'
refused 'https://example.com/a b'
refused help@example.com,other@example.com
refused https://
refused mailto:
refused example.com
refused 'javascript:alert(1)'

# The fake gcloud. It writes each call to $FAKE/calls and answers from files in
# $FAKE: service.json (the service; none: not there), latest (the latest ready
# revision), no_latest (the latest ready revision can't be read), rev_NAME.json
# (revision NAME; none: it can't be read), fail_update_N (the Nth services update fails), ready_update_N (the
# Nth services update makes that revision ready, even when it fails),
# secret_NAME (a secret, holding its mergepace label), services.json (what
# services list shows), no_pools (worker pools can't be listed), many_peerings
# (the peerings list is long), interrupt (the run is stopped with Ctrl-C at
# the first call of projects describe), fail_tag (traffic tags can't be
# changed), value_NAME (the latest version of the secret NAME), job.json (the
# tick's scheduler job; a job made or updated copies its flags file to
# flags). The service's address is https://mergepace-abc.a.run.app. Anything
# else succeeds and says nothing.
FAKE_BIN=$(mktemp -d)
trap 'rm -rf "$FAKE_BIN"' EXIT
cat >"$FAKE_BIN/gcloud" <<'GCLOUD'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$FAKE/calls"
case "$*" in
  "run services describe "*"--format=json"*)
    [ -f "$FAKE/service.json" ] || exit 1
    cat "$FAKE/service.json" ;;
  "run services describe "*status.url*) echo https://mergepace-abc.a.run.app ;;
  "run services describe "*latestReadyRevisionName*)
    [ ! -f "$FAKE/no_latest" ] || exit 1
    cat "$FAKE/latest" ;;
  "run revisions describe "*"--format=json"*)
    [ -f "$FAKE/rev_$4.json" ] || exit 1
    cat "$FAKE/rev_$4.json" ;;
  "run services update-traffic "*)
    case "$*" in *-tags*) [ ! -f "$FAKE/fail_tag" ] || { echo "tag failed" >&2; exit 1; } ;; esac ;;
  "run services update "*)
    n=$(($(cat "$FAKE/updates" 2>/dev/null || echo 0) + 1))
    echo "$n" >"$FAKE/updates"
    [ ! -f "$FAKE/ready_update_$n" ] || cp "$FAKE/ready_update_$n" "$FAKE/latest"
    [ ! -f "$FAKE/fail_update_$n" ] || { echo "update $n failed" >&2; exit 1; } ;;
  "run services list "*"--format=json"*) cat "$FAKE/services.json" 2>/dev/null || echo '[]' ;;
  "run jobs list "*) echo '[]' ;;
  "run worker-pools list "*|"beta run worker-pools list "*)
    [ ! -f "$FAKE/no_pools" ] || exit 1
    echo '[]' ;;
  "secrets describe "*"labels.mergepace"*)
    f="$FAKE/secret_$3"
    [ -f "$f" ] || exit 1
    cat "$f" ;;
  "secrets describe "*) [ -f "$FAKE/secret_$3" ] || exit 1 ;;
  "secrets versions access "*)
    for last; do :; done
    [ -f "$FAKE/value_$last" ] || exit 1
    cat "$FAKE/value_$last" ;;
  "scheduler jobs describe "*)
    [ -f "$FAKE/job.json" ] || exit 1
    cat "$FAKE/job.json" ;;
  "scheduler jobs create "*|"scheduler jobs update "*)
    for a; do case "$a" in --flags-file=*) cat "${a#*=}" >"$FAKE/flags" ;; esac; done ;;
  "services vpc-peerings list "*)
    [ ! -f "$FAKE/many_peerings" ] || for _ in $(seq 20000); do echo "servicenetworking-googleapis-com"; done ;;
  "projects describe "*)
    if [ -f "$FAKE/interrupt" ]; then
      rm -f "$FAKE/interrupt"
      kill -INT 0
      sleep 1
      exit 1
    fi
    echo 123 ;;
  "billing projects describe "*billingEnabled*) echo True ;;
  "sql instances describe "*"--format=json"*) echo '{"ipAddresses": [{"type": "PRIVATE", "ipAddress": "10.0.0.5"}]}' ;;
esac
exit 0
GCLOUD
chmod +x "$FAKE_BIN/gcloud"

# service JSON: a service whose latest ready revision rev-1 takes all traffic,
# settled, with the "Report a problem" setting JSON (an env entry).
service() {
  cat <<JSON
{"metadata": {}, "spec": {"template": {"metadata": {"annotations": {}}, "spec": {"containers": [{"ports": [{}], "env": [$1]}]}}},
 "status": {"latestReadyRevisionName": "rev-1", "latestCreatedRevisionName": "${2:-rev-1}",
  "conditions": [{"type": "Ready", "status": "True"}], "traffic": [{"percent": 100, "latestRevision": true}]}}
JSON
}
SECRET_ENV='{"name": "MERGEPACE_SUPPORT_URL", "valueFrom": {"secretKeyRef": {"name": "MERGEPACE_SUPPORT_URL", "key": "latest"}}}'
PLAIN_ENV='{"name": "MERGEPACE_SUPPORT_URL", "value": "mailto:help@example.com"}'

# fake: a new fake gcloud state in $FAKE, with no legal texts.
fake() {
  FAKE=$(mktemp -d -p "$FAKE_BIN")
  mkdir "$FAKE/nolegal"
  echo rev-1 >"$FAKE/latest"
}

# run ARGS…: setup.sh against the fake, in its own process group where
# setsid is there (as a terminal would start it); its output in $OUT.
SETSID=()
! command -v setsid >/dev/null || SETSID=(setsid -w)
run() {
  OUT=$(cd "$FAKE" && PATH="$FAKE_BIN:$PATH" FAKE=$FAKE LEGAL_DIR=$FAKE/nolegal \
    "${SETSID[@]}" bash "$SETUP" "$@" 2>&1)
}

# has/lacks TEST TEXT: the output holds TEXT, or doesn't.
has() {
  grep -qF -- "$2" <<<"$OUT" || { echo "FAIL: $1: no '$2' in:"; echo "$OUT"; fails=$((fails + 1)); }
}
lacks() {
  ! grep -qF -- "$2" <<<"$OUT" || { echo "FAIL: $1: '$2' in:"; echo "$OUT"; fails=$((fails + 1)); }
}
# called/not_called TEST TEXT: a gcloud call held TEXT, or none did.
called() {
  grep -qF -- "$2" "$FAKE/calls" || { echo "FAIL: $1: no gcloud call with '$2'"; fails=$((fails + 1)); }
}
not_called() {
  ! grep -qF -- "$2" "$FAKE/calls" || { echo "FAIL: $1: gcloud was called with '$2'"; fails=$((fails + 1)); }
}

# 1. A failed update moves traffic back only while the latest ready revision
# is still the one from before the run.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
echo env >"$FAKE/secret_MERGEPACE_SUPPORT_URL"
touch "$FAKE/fail_update_1"
SUPPORT=help@example.com run p --pages
has "1, nothing new ready" "Stopped: the Cloud Run service didn't update"
called "1, nothing new ready" "--to-latest --remove-tags mergepace-held"
# The revision serving before is tagged before the hold, so a later run knows
# the hold is its own (#2172).
called "1, nothing new ready" "run services update-traffic mergepace --region us-central1 --quiet --update-tags mergepace-held=rev-1"

fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_1"
echo rev-2 >"$FAKE/ready_update_1"
SUPPORT=help@example.com run p --pages
not_called "1, a new revision ready" "--to-latest"
has "1, a new revision ready" "Visitors stay on the revision from before this run (rev-1)"

fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_2"
echo rev-2 >"$FAKE/ready_update_1"
echo rev-3 >"$FAKE/ready_update_3"
SUPPORT=help@example.com run p --pages
not_called "1, second update failed" "--to-latest"
has "1, second update failed" "Putting the old Report a problem address back."

# 1b. Once the old address is back on the newest revision (its template is
# checked), traffic moves there: no --to-latest left for a person to run.
# Without the address there, or when that revision can't be read (above),
# it stays put.
revision() { echo '{"spec": {"containers": [{"ports": [{}], "env": ['"$1"']}]}}'; }
fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_2"
echo rev-2 >"$FAKE/ready_update_1"
echo rev-3 >"$FAKE/ready_update_3"
revision "$SECRET_ENV" >"$FAKE/rev_rev-3.json"
SUPPORT=help@example.com run p --pages
called "1b, address put back" "run services update-traffic mergepace --region us-central1 --quiet --to-latest"
lacks "1b, address put back" "Visitors stay"
lacks "1b, address put back" "--to-latest"

fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_2"
echo rev-2 >"$FAKE/ready_update_1"
echo rev-3 >"$FAKE/ready_update_3"
revision '{"name": "OTHER", "value": "x"}' >"$FAKE/rev_rev-3.json"
SUPPORT=help@example.com run p --pages
not_called "1b, no address on the newest" "--to-latest"
has "1b, no address on the newest" "a newer one may lack"

# An empty address there counts as none: traffic stays put.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_2"
echo rev-2 >"$FAKE/ready_update_1"
echo rev-3 >"$FAKE/ready_update_3"
revision '{"name": "MERGEPACE_SUPPORT_URL", "value": ""}' >"$FAKE/rev_rev-3.json"
SUPPORT=help@example.com run p --pages
not_called "1b, empty address on the newest" "--to-latest"
has "1b, empty address on the newest" "a newer one may lack"

# The main container is the one that lists ports: when none does (sidecars,
# say), the address isn't looked for in a guessed one, and traffic stays put.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_2"
echo rev-2 >"$FAKE/ready_update_1"
echo rev-3 >"$FAKE/ready_update_3"
echo '{"spec": {"containers": [{"env": ['"$SECRET_ENV"']}, {"name": "sidecar"}]}}' >"$FAKE/rev_rev-3.json"
SUPPORT=help@example.com run p --pages
not_called "1b, no container lists ports" "--to-latest"
has "1b, no container lists ports" "a newer one may lack"

# 1c. When the newest revision can't be read at all, traffic stays put and
# it says so, without guessing that a newer one lacks the address.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_1" "$FAKE/no_latest"
SUPPORT=help@example.com run p --pages
not_called "1c" "--to-latest"
has "1c" "couldn't read the"
lacks "1c" "may lack"

# 1d. A rerun after a run that held the traffic and stopped (rev-2, made
# without the address, is the latest ready; visitors are on rev-1, which that
# run tagged): it holds the traffic again and moves it itself once the newest
# revision has the address, with nothing left for a person to copy.
held() {
  cat <<JSON
{"metadata": {}, "spec": {"template": {"metadata": {"annotations": {}}, "spec": {"containers": [{"ports": [{}], "env": []}]}}},
 "status": {"latestReadyRevisionName": "rev-2", "latestCreatedRevisionName": "rev-2",
  "conditions": [{"type": "Ready", "status": "True"}],
  "traffic": [{"revisionName": "rev-1", "percent": 100, "latestRevision": false}, {"revisionName": "${1:-rev-1}", "tag": "${2:-mergepace-held}"}]}}
JSON
}
fake
held >"$FAKE/service.json"
echo rev-2 >"$FAKE/latest"
echo rev-3 >"$FAKE/ready_update_1"
revision "$PLAIN_ENV" >"$FAKE/rev_rev-3.json"
SUPPORT=help@example.com run p --pages
called "1d, held before" "--no-traffic"
called "1d, held before" "run services update-traffic mergepace --region us-central1 --quiet --to-latest --remove-tags mergepace-held"
lacks "1d, held before" "--to-latest"
lacks "1d, held before" "Visitors"

# The newest revision still lacks the address (or can't be read): traffic
# stays held, with the one next step.
fake
held >"$FAKE/service.json"
echo rev-2 >"$FAKE/latest"
echo rev-3 >"$FAKE/ready_update_1"
revision '{"name": "OTHER", "value": "x"}' >"$FAKE/rev_rev-3.json"
SUPPORT=help@example.com run p --pages
not_called "1d, newest without the address" "--to-latest"
has "1d, newest without the address" "Visitors stay on rev-1, where an earlier run of this script held them"
lacks "1d, newest without the address" "--to-latest"

# A pin made by hand (no tag of this script's, or its tag on another
# revision) is left as it is: only the note with the command.
for pin in "rev-1 other-tag" "rev-0 mergepace-held"; do
  fake
  held $pin >"$FAKE/service.json"
  echo rev-2 >"$FAKE/latest"
  echo rev-3 >"$FAKE/ready_update_1"
  revision "$PLAIN_ENV" >"$FAKE/rev_rev-3.json"
  SUPPORT=help@example.com run p --pages
  not_called "1d, pinned by hand ($pin)" "--no-traffic"
  not_called "1d, pinned by hand ($pin)" "--to-latest"
  has "1d, pinned by hand ($pin)" "gcloud run services update-traffic mergepace --region us-central1 --to-latest"
done

# 1e. A hold tag left behind while all traffic is on the latest revision
# (moved there by hand after a run stopped) is removed, so a later pin by
# hand to that revision isn't taken for this script's hold. No tag, nothing
# removed.
fake
service "$PLAIN_ENV" | python3 -c 'import json,sys
s = json.load(sys.stdin)
s["status"]["traffic"].append({"revisionName": "rev-0", "tag": "mergepace-held"})
print(json.dumps(s))' >"$FAKE/service.json"
SUPPORT=help@example.com run p --pages
called "1e, stale tag" "run services update-traffic mergepace --region us-central1 --quiet --remove-tags mergepace-held"
not_called "1e, stale tag" "--to-latest"
lacks "1e, stale tag" "Couldn't remove"
touch "$FAKE/fail_tag"
SUPPORT=help@example.com run p --pages
has "1e, stale tag stays" "Couldn't remove the old mergepace-held tag from the service (visitors aren't affected): the next run tries again."

fake
service "$PLAIN_ENV" >"$FAKE/service.json"
SUPPORT=help@example.com run p --pages
not_called "1e, no tag" "--remove-tags"

# 1f. When the hold can't be marked, it says so, and still holds and moves
# the traffic.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_tag"
echo rev-2 >"$FAKE/ready_update_2"
SUPPORT=help@example.com run p --pages
has "1f" "Couldn't mark the traffic hold on rev-1: if this run stops before moving visitors, the next run says how to move them."
called "1f" "--no-traffic"
called "1f" "run services update-traffic mergepace --region us-central1 --quiet --to-latest"
not_called "1f" "--remove-tags"

# 1g. The service's main container is the one that lists ports, as for a
# revision (1b): when none does, the address isn't read from a guessed one,
# so it doesn't count as there and the service is updated.
fake
echo '{"metadata": {}, "spec": {"template": {"metadata": {"annotations": {}}, "spec": {"containers": [{"env": ['"$PLAIN_ENV"']}, {"name": "sidecar"}]}}},
 "status": {"latestReadyRevisionName": "rev-1", "latestCreatedRevisionName": "rev-1",
  "conditions": [{"type": "Ready", "status": "True"}], "traffic": [{"percent": 100, "latestRevision": true}]}}' >"$FAKE/service.json"
SUPPORT=help@example.com run p --pages
called "1g, no container lists ports" "--update-env-vars MERGEPACE_SUPPORT_URL=mailto:help@example.com"
lacks "1g, no container lists ports" "already goes to"

# 2. When putting the old address back fails too, one next step and no
# command that would send visitors to a revision without the address.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
touch "$FAKE/fail_update_2" "$FAKE/fail_update_3"
echo rev-2 >"$FAKE/ready_update_1"
SUPPORT=help@example.com run p --pages
not_called "2" "--to-latest"
lacks "2" "--to-latest"
has "2" "Visitors stay on the revision from before this run, which has the old address."
[ "$(grep -c "run this again" <<<"$OUT")" -eq 1 ] ||
  { echo "FAIL: 2: not one next step:"; echo "$OUT"; fails=$((fails + 1)); }

# 3. A secret left behind by a run that stopped mid-switch: its delete
# command, once nothing uses it.
fake
service "$PLAIN_ENV" >"$FAKE/service.json"
echo env >"$FAKE/secret_MERGEPACE_SUPPORT_URL"
SUPPORT=help@example.com run p --pages
has "3" "gcloud secrets delete MERGEPACE_SUPPORT_URL --project p"
not_called "3" "secrets delete"
echo '[{"spec": {"template": {"spec": {"containers": [{"env": ['"$SECRET_ENV"']}]}}}}]' >"$FAKE/services.json"
SUPPORT=help@example.com run p --pages
lacks "3, still used" "secrets delete"

# 4. --pages counts the address as there only when the service settled.
fake
service "$PLAIN_ENV" rev-2 >"$FAKE/service.json"
SUPPORT=help@example.com run p --pages
has "4" "Report a problem goes to mailto:help@example.com."
lacks "4" "already goes to"
called "4" "--update-env-vars MERGEPACE_SUPPORT_URL=mailto:help@example.com"

# 5. A long peerings list is read whole (no broken pipe), so a full run
# doesn't try to connect the network again.
fake
touch "$FAKE/many_peerings"
echo 'MERGEPACE_PUBLIC_URL=https://example.com' >"$FAKE/mergepace.env"
echo key >"$FAKE/app.pem"
REPO_ID=1 run p o/r
has "5" "Done. Last step"
not_called "5" "vpc-peerings connect"

# 6. Ctrl-C says the run stopped, not that a step failed. (Needs setsid, so
# the Ctrl-C reaches only the run.) The fake's step exits 1 after the Ctrl-C,
# which on_exit reads alone; that is what the INTERRUPTED flag is for. The
# flag is also a safeguard for a step that ends with another code below 129
# after a Ctrl-C; that case isn't tested.
if [ ${#SETSID[@]} -gt 0 ]; then
  fake
  touch "$FAKE/interrupt"
  echo 'MERGEPACE_PUBLIC_URL=https://example.com' >"$FAKE/mergepace.env"
  echo key >"$FAKE/app.pem"
  REPO_ID=1 run p o/r
  has "6" "Stopped before it finished: run this again"
  lacks "6" "the step above failed"
else
  echo "skipped 6: no setsid here"
fi

# 7. When the worker pools can't be listed, it says so.
fake
service "$SECRET_ENV" >"$FAKE/service.json"
echo env >"$FAKE/secret_MERGEPACE_SUPPORT_URL"
touch "$FAKE/no_pools"
echo rev-2 >"$FAKE/ready_update_2"
SUPPORT=help@example.com run p --pages
called "7" "update-traffic"
has "7" "couldn't list the Cloud Run worker pools"

# 8. Request-based billing: the tick secret, the background mode and a
# Cloud Scheduler job calling the tick every minute. The secret goes only in
# the flags file, never on a command line or in the output.
# full ARGS…: a full run against the fake (mergepace.env and app.pem there).
full() {
  printf 'MERGEPACE_PUBLIC_URL=https://example.com\n%s' "${1:-}" >"$FAKE/mergepace.env"
  echo key >"$FAKE/app.pem"
  REPO_ID=1 run p o/r
}
# flags_are TEST WANT: the job's flags file matches the regular expression WANT.
flags_are() {
  grep -qxE -- "$2" "$FAKE/flags" 2>/dev/null ||
    { echo "FAIL: $1: flags file isn't '$2': $(cat "$FAKE/flags" 2>/dev/null)"; fails=$((fails + 1)); }
}
# tick_service ENV [ANNOTATIONS]: a service with these env entries and template annotations.
tick_service() {
  service "$1" | python3 -c 'import json,sys
s = json.load(sys.stdin)
s["spec"]["template"]["metadata"]["annotations"] = json.loads(sys.argv[1])
print(json.dumps(s))' "${2:-{\}}"
}
# job URI SECRET: the scheduler job as Cloud Scheduler describes it.
job() {
  echo '{"name": "projects/p/locations/us-central1/jobs/mergepace-tick", "schedule": "* * * * *", "state": "ENABLED",
 "httpTarget": {"uri": "'"$1"'", "httpMethod": "POST", "headers": {"Authorization": "Bearer '"$2"'", "User-Agent": "Google-Cloud-Scheduler"}}}'
}
TICK_URI=https://mergepace-abc.a.run.app/internal/tick
BG_ENV='{"name": "MERGEPACE_BACKGROUND", "value": "requests"}'

# 8a. Picked on a first run: everything is made.
fake
CLOUD_RUN_BILLING=request full
has "8a" "Done. Last step"
called "8a" "cloudscheduler.googleapis.com"
called "8a" "secrets create MERGEPACE_TICK_SECRET"
called "8a" "MERGEPACE_TICK_SECRET=MERGEPACE_TICK_SECRET:latest"
called "8a" "MERGEPACE_BACKGROUND=requests"
called "8a" "scheduler jobs create http mergepace-tick --location us-central1"
called "8a" "--schedule * * * * * --uri $TICK_URI --http-method POST"
flags_are "8a" '\{"--headers": "Authorization=Bearer [0-9a-f]{64}"\}'
not_called "8a" "Bearer"
lacks "8a" "Bearer"
has "8a" "made mergepace-tick: it calls $TICK_URI every minute"
has "8a" "gh variable set CLOUD_RUN_BILLING --repo o/r --body request"

# 8b. A later run reads it from the service (no CLOUD_RUN_BILLING), keeps
# the secret an earlier run made and updates a job that differs.
fake
tick_service "$BG_ENV" >"$FAKE/service.json"
echo env >"$FAKE/secret_MERGEPACE_TICK_SECRET"
echo -n abc123 >"$FAKE/value_MERGEPACE_TICK_SECRET"
job https://old.example.com/internal/tick abc123 >"$FAKE/job.json"
full
not_called "8b" "secrets create MERGEPACE_TICK_SECRET"
not_called "8b" "secrets versions add MERGEPACE_TICK_SECRET"
called "8b" "MERGEPACE_TICK_SECRET=MERGEPACE_TICK_SECRET:latest"
called "8b" "scheduler jobs update http mergepace-tick --location us-central1 --schedule * * * * * --uri $TICK_URI"
not_called "8b" "scheduler jobs create"
flags_are "8b" '\{"--update-headers": "Authorization=Bearer abc123"\}'
lacks "8b" "abc123"

# A job with another secret is updated too.
fake
tick_service "$BG_ENV" >"$FAKE/service.json"
echo env >"$FAKE/secret_MERGEPACE_TICK_SECRET"
echo -n abc123 >"$FAKE/value_MERGEPACE_TICK_SECRET"
job "$TICK_URI" old-secret >"$FAKE/job.json"
full
called "8b, other secret" "scheduler jobs update http mergepace-tick"
flags_are "8b, other secret" '\{"--update-headers": "Authorization=Bearer abc123"\}'

# 8c. Run again with the job as it should be: the job isn't touched.
fake
tick_service "$BG_ENV" >"$FAKE/service.json"
echo env >"$FAKE/secret_MERGEPACE_TICK_SECRET"
echo -n abc123 >"$FAKE/value_MERGEPACE_TICK_SECRET"
job "$TICK_URI" abc123 >"$FAKE/job.json"
full
not_called "8c" "scheduler jobs update"
not_called "8c" "scheduler jobs create"
has "8c" "mergepace-tick already calls $TICK_URI every minute"

# 8d. CPU only while requests run (set by the deploy) counts as picked.
fake
tick_service "$PLAIN_ENV" '{"run.googleapis.com/cpu-throttling": "true"}' >"$FAKE/service.json"
full
called "8d" "scheduler jobs create http mergepace-tick"
called "8d" "MERGEPACE_BACKGROUND=requests"

# 8e. The default (CPU always on): no scheduler, no tick secret, no mode.
fake
tick_service "$PLAIN_ENV" '{"run.googleapis.com/cpu-throttling": "false"}' >"$FAKE/service.json"
full
has "8e" "Done. Last step"
not_called "8e" "cloudscheduler"
not_called "8e" "scheduler jobs create"
not_called "8e" "MERGEPACE_TICK_SECRET"
not_called "8e" "MERGEPACE_BACKGROUND"
lacks "8e" "CLOUD_RUN_BILLING"

# 8f. Back to CPU always on: the mode goes, and the leftover job gets its
# delete command (never deleted by the script).
fake
tick_service "$BG_ENV" >"$FAKE/service.json"
job "$TICK_URI" abc123 >"$FAKE/job.json"
CLOUD_RUN_BILLING=instance full
called "8f" "--remove-env-vars MERGEPACE_BACKGROUND"
not_called "8f" "MERGEPACE_BACKGROUND=requests"
not_called "8f" "scheduler jobs update"
not_called "8f" "scheduler jobs delete"
has "8f" "gcloud scheduler jobs delete mergepace-tick --location us-central1 --project p"

# 8g. mergepace.env can pick it and hold the secret; MERGEPACE_BACKGROUND
# stays a plain setting, not a secret.
fake
full $'MERGEPACE_BACKGROUND=requests\nMERGEPACE_TICK_SECRET=from-env.1\n'
not_called "8g" "secrets create MERGEPACE_BACKGROUND"
called "8g" "MERGEPACE_BACKGROUND=requests"
called "8g" "scheduler jobs create http mergepace-tick"
flags_are "8g" '\{"--headers": "Authorization=Bearer from-env.1"\}'

# 8h. Values it can't use stop the run before anything changes, saying why.
# Each case: CLOUD_RUN_BILLING's value (empty: not set), then | and a
# mergepace.env line.
for c in "yes|" "instance|MERGEPACE_BACKGROUND=requests" "|MERGEPACE_BACKGROUND=sometimes" \
  "request|MERGEPACE_TICK_SECRET=a,b" "request|MERGEPACE_TICK_SECRET=a b"; do
  fake
  CLOUD_RUN_BILLING=${c%%|*} full "${c#*|}"$'\n'
  has "8h ($c)" "Stopped: "
  not_called "8h ($c)" "services enable"
done

# 9. The privacy and terms texts come only from a folder here: with none,
# the run says where to put them, changes nothing and fetches nothing.
fake
service "$PLAIN_ENV" >"$FAKE/service.json"
run p --pages
has "9" "nothing to update: add privacy.md and terms.md to $FAKE/nolegal, or"
not_called "9" "run services update"
if grep -n "github" <<<"$(grep -E 'LEGAL|legal' "$SETUP")"; then
  echo "FAIL: 9: the script takes privacy or terms texts from GitHub"
  fails=$((fails + 1))
fi

if [ "$fails" -gt 0 ]; then
  echo "$fails failed"
  exit 1
fi
echo "ok"
