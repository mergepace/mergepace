#!/usr/bin/env bash
# Sets up Google Cloud for Mergepace on Cloud Run, once. Safe to run again:
# it skips what exists, adds new secret versions only for changed values and
# makes no new revision of the service when nothing changed.
# See docs/hosting.md, step 5.
#
# Run it in Google Cloud Shell (gcloud is already signed in there), from a
# folder holding these two files:
#   mergepace.env   the settings from docs/hosting.md step 4, one KEY=value
#                   per line (MERGEPACE_PUBLIC_URL set to your domain);
#   app.pem         the GitHub App's private key.
#
#   bash setup.sh PROJECT_ID OWNER/REPO
#
# Later, to update only the privacy and terms pages and the "Report a problem"
# address (no mergepace.env or app.pem needed, nothing else changes; texts and
# an address the service already has make no new versions and no new revision):
#   bash setup.sh PROJECT_ID --pages
# The texts are your own: none come with Mergepace.
#
# To see how it reads a "Report a problem" address, without changing anything:
#   bash setup.sh --check-support ADDRESS
#
# PROJECT_ID is a Google Cloud project with billing turned on. OWNER/REPO is
# the GitHub repository whose deploy workflow deploys (only its `production`
# environment may sign in). Optional settings, as environment variables:
#   REGION=us-central1   SERVICE=mergepace   BUDGET=60 (US$ a month)
#   DATABASE=cloudsql    or DATABASE=none when mergepace.env has DATABASE_URL
#                        (Neon or any other Postgres)
#   REPO_ID=<number>     (private repositories)
#   LEGAL_DIR=<folder>   holding privacy.md and terms.md, your server's
#                        privacy and terms pages (default: legal/ beside this
#                        script; skipped, and the service's pages left as they
#                        are, when the two files aren't there)
#   SUPPORT=<address>    where "Report a problem" goes: an https:// page or an
#                        email address (or MERGEPACE_SUPPORT_URL in
#                        mergepace.env); without it the service keeps what it
#                        has (none at first: the link stays hidden)
#   CLOUD_RUN_BILLING=request   pay only while requests run (docs/hosting.md,
#                        "Pay-per-request hosting"): sets
#                        MERGEPACE_BACKGROUND=requests, makes the tick secret
#                        and a Cloud Scheduler job calling the tick every
#                        minute. Needed once: later runs read it from the
#                        service. CLOUD_RUN_BILLING=instance (CPU always on)
#                        is the default.
#
# Makes: an image repository, a Cloud SQL Postgres (smallest size, private
# address on its own network, daily backups), the secrets, a service account for the server and one for
# deploys, the GitHub sign-in (workload identity, no stored key), the Cloud
# Run service (a placeholder until the first deploy), a budget alert and,
# with request-based billing, the tick secret and its Cloud Scheduler job.
# Prints the repository variables to set at the end.
set -euo pipefail
# Never wait on a question: some prompts go to the hidden error output.
export CLOUDSDK_CORE_DISABLE_PROMPTS=1

say() { printf '\n== %s\n' "$*"; }
# STOPPED: the run already said why it stops, so the exit line below stays quiet.
STOPPED=""
stop() { STOPPED=1; exit 1; }
die() { printf 'Stopped: %s\n' "$*" >&2; stop; }

# support_address ADDRESS prints the "Report a problem" address as the server
# takes it: an https:// page or a mailto: address. The scheme is read as the
# server reads it, in any case (HTTPS://… becomes https://…), and a bare email
# address becomes a mailto: one. Empty stays empty (the service keeps what it
# has). Anything else stops the script.
support_address() {
  local v=$1 scheme
  case "$v" in
    *[[:space:],]*) die "the support address can't hold spaces or commas." ;;
  esac
  if [[ "$v" == *:* ]]; then
    scheme=$(printf '%s' "${v%%:*}" | tr '[:upper:]' '[:lower:]')
    v="$scheme:${v#*:}"
  fi
  case "$v" in
    ''|https://?*|mailto:?*) ;;
    *://*|*:*) die "the support address must be an https:// page or an email address." ;;
    ?*@?*) v="mailto:$v" ;;
    *) die "the support address must be an https:// page or an email address." ;;
  esac
  printf '%s\n' "$v"
}
if [ "${1:-}" = --check-support ]; then
  support_address "${2:-}"
  exit 0
fi

if [ -z "${1:-}" ] || [ -z "${2:-}" ]; then
  printf '%s\n' "usage: bash setup.sh PROJECT_ID OWNER/REPO" \
    "   or: bash setup.sh PROJECT_ID --pages   (only the privacy and terms pages and Report a problem)" \
    "   or: bash setup.sh --check-support ADDRESS   (checks a Report a problem address)" >&2
  exit 2
fi
PROJECT=$1
REPO=$2
PAGES_ONLY=""
[ "$REPO" = --pages ] && PAGES_ONLY=1
REGION=${REGION:-us-central1}
SERVICE=${SERVICE:-mergepace}
BUDGET=${BUDGET:-60}
DATABASE=${DATABASE:-cloudsql}
ENV_FILE=${ENV_FILE:-mergepace.env}
PEM=${PEM:-app.pem}
LEGAL_DIR=${LEGAL_DIR:-$(dirname "${BASH_SOURCE[0]}")/legal}
TMP=$(mktemp -d)
# Any step that fails without saying how to go on (set -e ends the run) still
# ends with one plain "Stopped" line.
# HELD: an update of this run holds the service's traffic on the revision from
# before it (update_service), and nothing has said so yet.
HELD=""
# HELD_NOTED: move_if_supported already said why traffic stays held and the
# next step, so traffic_note says nothing more.
HELD_NOTED=""
# MARKED: the revision traffic is held on carries the HOLD_TAG traffic tag
# (mark_hold), so a later run knows this script held it, not a person.
MARKED=""
# HOLD_TAG marks a hold this script made (#2172): a later run that finds all
# traffic on the tagged revision moves it to the latest revision once that
# has the "Report a problem" address. A pin or split made by hand has no such
# tag, so it is left as it is.
HOLD_TAG=mergepace-held
# INTERRUPTED: Ctrl-C (or a stop signal) ended the run. The step running then
# may fail first and end the run with its own code, so the signal is noted
# rather than read from the exit code alone.
INTERRUPTED=""
on_exit() {
  local rc=$?
  rm -rf "$TMP"
  if [ "$rc" -ne 0 ] && [ -z "$STOPPED" ]; then
    if [ -n "$INTERRUPTED" ] || [ "$rc" -ge 129 ]; then
      printf 'Stopped before it finished: run this again (it skips what is already done).\n' >&2
    else
      printf 'Stopped: the step above failed (the reason is above). Fix that and run this again: it skips what is already done.\n' >&2
    fi
  fi
  if [ -n "$HELD" ]; then
    if [ -n "$MARKED" ]; then
      printf 'Traffic stays on the revision from before this run. Run this again: it moves it once the newest revision has the Report a problem address.\n' >&2
    else
      printf 'Traffic stays on the revision from before this run. Run this again: at the end it says how to move it.\n' >&2
    fi
  fi
}
trap on_exit EXIT
trap 'INTERRUPTED=1; exit 130' INT
trap 'INTERRUPTED=1; exit 143' TERM
trap 'INTERRUPTED=1; exit 129' HUP

command -v python3 >/dev/null ||
  die "python3 isn't installed here. Run this in Cloud Shell (it has python3), or install python3 first."

if [ -z "$PAGES_ONLY" ]; then
  [ -f "$ENV_FILE" ] || die "no $ENV_FILE here. Make it as docs/hosting.md step 4 says."
  [ -f "$PEM" ] || die "no $PEM here. Download the GitHub App's private key and name it $PEM."
  case "$DATABASE" in
    cloudsql) ;;
    none) grep -q '^DATABASE_URL=' "$ENV_FILE" || die "DATABASE=none needs DATABASE_URL in $ENV_FILE." ;;
    *) die "DATABASE must be cloudsql or none." ;;
  esac
fi

# "Report a problem": SUPPORT, else MERGEPACE_SUPPORT_URL from mergepace.env.
# It isn't secret (every page shows it), so it's a plain setting, not a
# secret. A bare email address becomes a mailto: one.
SUPPORT=${SUPPORT:-}
if [ -z "$SUPPORT" ] && [ -f "$ENV_FILE" ]; then
  SUPPORT=$(sed -n 's/^MERGEPACE_SUPPORT_URL=//p' "$ENV_FILE" | tail -n 1 | tr -d '\r')
fi
SUPPORT=$(support_address "$SUPPORT") || stop

gcloud config set project "$PROJECT" >/dev/null
RUN_SA="$SERVICE-run@$PROJECT.iam.gserviceaccount.com"
DEPLOY_SA="$SERVICE-deploy@$PROJECT.iam.gserviceaccount.com"

# What the service has now. A service that isn't there yet reads as none: in
# a project where Cloud Run isn't turned on yet (a first run turns it on
# further down), or one Cloud Run lists without it. Any other failure (no
# permission, wrong project) stops the run: a live service must never be taken
# for a missing one (a full run would put the placeholder image over it).
SERVICE_JSON=""
if ! SERVICE_JSON=$(gcloud run services describe "$SERVICE" --region "$REGION" --format=json 2>"$TMP/describe.err"); then
  SERVICE_JSON=""
  if ! run_on=$(gcloud services list --enabled --filter=config.name=run.googleapis.com \
    --format='value(config.name)' 2>>"$TMP/describe.err"); then
    run_on=unknown
  fi
  if [ -z "$run_on" ]; then
    : # Cloud Run is off, so there is no service yet.
  elif ! found=$(gcloud run services list --region "$REGION" --format='value(metadata.name)' 2>>"$TMP/describe.err") ||
    grep -qxF -- "$SERVICE" <<<"$found"; then
    cat "$TMP/describe.err" >&2
    die "couldn't read the Cloud Run service $SERVICE in $REGION (the reason is above). Check that this account can see Cloud Run in $PROJECT (Cloud Run Viewer at least) and run this again."
  fi
fi

# MAIN_PY defines main_container(spec) for the Python below: a revision's
# main container, the one taking requests (the one that lists ports), or None
# when no container lists ports. With sidecars, guessing could read the wrong
# one, so then nothing is read from it: the address and pages count as not
# there and the service as not up to date (fail closed).
MAIN_PY='def main_container(spec):
    return next((c for c in spec.get("containers") or [] if c.get("ports")), None)
'

# From the service's main container (the one taking requests): its latest
# ready revision, whether that is also its latest revision and ready (an
# update whose revision never started leaves the template ahead of what
# runs), whether all its traffic goes to the latest revision, its
# "Report a problem" address (a plain setting, or a secret an earlier run or a
# hand-made setup mounted, with the secret's full name when it's mounted under
# an alias) and whether the privacy and terms pages are on.
service_state() {
  printf '%s' "$SERVICE_JSON" | python3 -c "$MAIN_PY"'import json,sys
svc = json.load(sys.stdin)
tmpl = svc["spec"]["template"]
spec = tmpl["spec"]
aliases = {}
for a in ((tmpl.get("metadata") or {}).get("annotations") or {}).get("run.googleapis.com/secrets", "").split(","):
    if ":" in a:
        k, v = a.split(":", 1)
        aliases[k.strip()] = v.strip()
main = main_container(spec) or {}
print("service")
status = svc.get("status") or {}
print("revision=" + (status.get("latestReadyRevisionName") or ""))
ready = any(c.get("type") == "Ready" and c.get("status") == "True" for c in status.get("conditions") or [])
if ready and status.get("latestReadyRevisionName") and status.get("latestCreatedRevisionName") == status.get("latestReadyRevisionName"):
    print("settled")
serving = [t for t in status.get("traffic") or [] if t.get("percent")]
if serving and all(t.get("latestRevision") is True for t in serving):
    print("traffic_latest")
    # A HOLD_TAG left behind (traffic moved to latest by hand after a run
    # stopped): stale, and a later pin by hand to that revision must not
    # read as a hold made by this script.
    if any(t.get("tag") == sys.argv[1] for t in status.get("traffic") or []):
        print("stale_hold_tag")
elif len(serving) == 1 and serving[0].get("percent") == 100 and serving[0].get("revisionName"):
    # All traffic on one revision that this script tagged when it held it
    # (HOLD_TAG): an earlier run held it and stopped before moving it.
    held = serving[0]["revisionName"]
    if any(t.get("tag") == sys.argv[1] and t.get("revisionName") == held for t in status.get("traffic") or []):
        print("held_by_setup=" + held)
# Request-based billing: CPU only while a request runs (deploys with
# --cpu-throttling), or the background mode an earlier run set.
if str(((tmpl.get("metadata") or {}).get("annotations") or {}).get("run.googleapis.com/cpu-throttling", "")).lower() == "true":
    print("cpu_throttled")
for e in main.get("env") or []:
    if e.get("name") == "MERGEPACE_BACKGROUND" and "valueFrom" not in e:
        print("background=" + e.get("value", ""))
    if e.get("name") != "MERGEPACE_SUPPORT_URL":
        continue
    ref = (e.get("valueFrom") or {}).get("secretKeyRef")
    if ref:
        name, key = ref.get("name", ""), ref.get("key", "latest")
        print("support_secret=%s:%s" % (name, key))
        # A name from another project, mounted under an alias: not ours to delete.
        if name in aliases:
            print("support_secret_alias")
        print("support_secret_ref=%s:%s" % (aliases.get(name, name), key))
    elif "valueFrom" not in e:
        print("support=" + e.get("value", ""))
secrets = [(v.get("secret") or {}).get("secretName") for v in spec.get("volumes") or []]
if "MERGEPACE_PRIVACY" in secrets and "--config=/etc/mergepace/server/mergepace.yml" in (main.get("args") or []):
    print("legal")' "$HOLD_TAG"
}
HAS_SERVICE="" SUPPORT_NOW="" SUPPORT_SECRET="" SUPPORT_SECRET_REF="" SUPPORT_SECRET_ALIAS=""
LEGAL_ON="" REVISION="" SETTLED="" TRAFFIC_LATEST="" HELD_BEFORE="" STALE_HOLD_TAG="" state=""
CPU_THROTTLED="" BACKGROUND_NOW=""
if [ -n "$SERVICE_JSON" ]; then
  state=$(service_state) ||
    die "couldn't read the Cloud Run service $SERVICE in $REGION. Check that gcloud works here and run this again."
fi
while IFS= read -r line; do
  case "$line" in
    service) HAS_SERVICE=1 ;;
    revision=*) REVISION=${line#revision=} ;;
    settled) SETTLED=1 ;;
    traffic_latest) TRAFFIC_LATEST=1 ;;
    held_by_setup=*) HELD_BEFORE=${line#held_by_setup=} ;;
    stale_hold_tag) STALE_HOLD_TAG=1 ;;
    support=*) SUPPORT_NOW=${line#support=} ;;
    support_secret=*) SUPPORT_SECRET=${line#support_secret=} ;;
    support_secret_ref=*) SUPPORT_SECRET_REF=${line#support_secret_ref=} ;;
    support_secret_alias) SUPPORT_SECRET_ALIAS=1 ;;
    legal) LEGAL_ON=1 ;;
    cpu_throttled) CPU_THROTTLED=1 ;;
    background=*) BACKGROUND_NOW=${line#background=} ;;
  esac
done <<<"$state"
# SERVING: the revision visitors get before this run, when all traffic goes to
# one: the latest ready one, or the one an earlier run held it on.
SERVING=$REVISION
[ -n "$TRAFFIC_LATEST" ] || SERVING=$HELD_BEFORE
[ -z "$HELD_BEFORE" ] || MARKED=1
# All traffic is on the latest revision but this script's hold tag is still
# there (a person moved the traffic by hand after a run stopped): remove it,
# so a later pin by hand to that revision isn't taken for this script's hold.
# It doesn't change who gets which revision.
if [ -n "$STALE_HOLD_TAG" ] &&
  ! gcloud run services update-traffic "$SERVICE" --region "$REGION" --quiet --remove-tags "$HOLD_TAG" >/dev/null 2>&1; then
  echo "  Couldn't remove the old $HOLD_TAG tag from the service (visitors aren't affected): the next run tries again."
fi
# A new address replaces one that is a secret by a plain setting.
SUPPORT_SWITCH=""
[ -z "$SUPPORT" ] || [ -z "$SUPPORT_SECRET" ] || SUPPORT_SWITCH=1

# secret_in_use NAME prints yes when a Cloud Run service, job or worker pool in
# any region of the project mounts the secret NAME, or when a service keeps
# traffic on an older revision (pinned, split or tagged: that revision may
# still mount it, and the lists show only current templates); else no. It
# fails when it can't tell, with IN_USE_WHY saying which check couldn't run.
# Call it as `secret_in_use NAME >"$TMP/in_use"`, not in $(…), so IN_USE_WHY
# stays.
IN_USE_WHY=""
secret_in_use() {
  local services jobs pools
  IN_USE_WHY=""
  # Lists cover every region only when no default region narrows them.
  if [ -n "$(CLOUDSDK_RUN_REGION='' gcloud config get-value run/region 2>/dev/null)" ]; then
    IN_USE_WHY="gcloud has a default Cloud Run region (run/region), so it couldn't list every region"
    return 1
  fi
  services=$(CLOUDSDK_RUN_REGION='' gcloud run services list --format=json 2>/dev/null) ||
    { IN_USE_WHY="couldn't list the Cloud Run services"; return 1; }
  jobs=$(CLOUDSDK_RUN_REGION='' gcloud run jobs list --format=json 2>/dev/null) ||
    { IN_USE_WHY="couldn't list the Cloud Run jobs"; return 1; }
  pools=$(CLOUDSDK_RUN_REGION='' gcloud run worker-pools list --format=json 2>/dev/null) ||
    pools=$(CLOUDSDK_RUN_REGION='' gcloud beta run worker-pools list --format=json 2>/dev/null) ||
    { IN_USE_WHY="couldn't list the Cloud Run worker pools"; return 1; }
  IN_USE_WHY="couldn't read the Cloud Run lists"
  printf '%s\n%s\n%s\n' "$services" "$jobs" "$pools" | python3 -c 'import json,sys
name, text, dec, i, docs = sys.argv[1], sys.stdin.read(), json.JSONDecoder(), 0, []
while True:
    while i < len(text) and text[i].isspace():
        i += 1
    if i >= len(text):
        break
    d, i = dec.raw_decode(text, i)
    docs.append(d)
if len(docs) != 3:
    sys.exit(1)
pinned = any(t.get("latestRevision") is not True
             for svc in (docs[0] if isinstance(docs[0], list) else [])
             for t in (svc.get("status") or {}).get("traffic") or [])
def uses(x):
    if isinstance(x, dict):
        for k in ("secretKeyRef", "secret"):
            ref = x.get(k)
            if isinstance(ref, dict) and name in (ref.get("name"), ref.get("secretName"), ref.get("secret")):
                return True
            if isinstance(ref, str) and (ref == name or ref.endswith("secrets/" + name)):
                return True
        return any(uses(v) for v in x.values())
    if isinstance(x, list):
        return any(uses(v) for v in x)
    return isinstance(x, str) and "secrets/" + name in x
print("yes" if pinned or uses(docs) else "no")' "$1" || return 1
  IN_USE_WHY=""
}

# leftover_support_secret: a run that stopped while it made the "Report a
# problem" address a plain setting can leave the MERGEPACE_SUPPORT_URL secret
# this script made behind, with nothing mounting it; a later run then sees a
# plain address (or none) and drop_old_support_secret never runs. When nothing
# uses that secret any more, it prints the command to delete it (never deletes
# it itself: it wasn't this run that took it off the service). Quiet when it
# can't tell.
leftover_support_secret() {
  local label
  [ -n "$HAS_SERVICE" ] && [ -z "$SUPPORT_SECRET" ] || return 0
  label=$(gcloud secrets describe MERGEPACE_SUPPORT_URL --format='value(labels.mergepace)' 2>/dev/null) &&
    [ "$label" = env ] || return 0
  secret_in_use MERGEPACE_SUPPORT_URL >"$TMP/in_use" && [ "$(cat "$TMP/in_use")" = no ] || return 0
  echo "The secret MERGEPACE_SUPPORT_URL held Report a problem before and nothing uses it now."
  echo "Delete it once you won't roll back to a revision from before the change:"
  echo "  gcloud secrets delete MERGEPACE_SUPPORT_URL --project $PROJECT"
}

# drop_old_support_secret deletes the secret that held the "Report a problem"
# address, but only one this script made (named MERGEPACE_SUPPORT_URL, with
# the mergepace=env label secret() puts on it, mounted by its own name) and
# only once nothing uses it (secret_in_use). Any other secret may be used
# outside Cloud Run, and a deleted secret can't come back, so for those, and
# when a check or the delete fails, it says how to delete it by hand. It never
# stops the run: the new address is already set.
drop_old_support_secret() {
  local name=${SUPPORT_SECRET%%:*} project=$PROJECT ref=${SUPPORT_SECRET_REF%:*} label used why back
  if [ -n "$SUPPORT_SECRET_ALIAS" ]; then
    project=${ref#projects/}
    project=${project%%/*}
    name=${ref##*/}
  fi
  back="a revision from before this run"
  [ -z "$REVISION" ] || back="$REVISION or an older revision"
  if [ -n "$SUPPORT_SECRET_ALIAS" ] || [ "$name" != MERGEPACE_SUPPORT_URL ]; then
    why="This script didn't make the secret $name that held it before, so it stays (it may be used elsewhere)."
  elif ! label=$(gcloud secrets describe "$name" --format='value(labels.mergepace)' 2>/dev/null); then
    why="Couldn't check the secret $name that held it before, so it stays."
  elif [ "$label" != env ]; then
    why="This script didn't make the secret $name that held it before, so it stays (it may be used elsewhere)."
  elif ! secret_in_use "$name" >"$TMP/in_use"; then
    why="Couldn't check whether the secret $name that held it before is still used ($IN_USE_WHY), so it stays."
  elif [ "$(cat "$TMP/in_use")" != no ]; then
    why="The secret $name that held it before may still be used, so it stays."
  elif ! gcloud secrets delete "$name" --quiet >/dev/null; then
    why="Couldn't delete the secret $name that held it before (the reason is above)."
  else
    echo "  Deleted the secret $name that held it before: nothing uses it now."
    echo "  Rolling back to $back won't start any more (it reads that secret)."
    return 0
  fi
  echo "  $why"
  echo "  Once nothing uses it (rolling back to $back needs it), delete it:"
  echo "    gcloud secrets delete $name --project $project"
}

# update_service FLAGS… updates the service. gcloud can't turn a secret into a
# plain setting in one update (it applies the plain setting first and refuses),
# so an address that is still a secret is unmounted in an update of its own
# just before. When all the service's traffic goes to its latest revision,
# both updates make revisions that take no traffic yet, and the traffic moves
# once, after the second: no visitor meets a revision without the address.
# The revision serving before is tagged first (mark_hold), so if the run stops
# before moving the traffic, the next run knows the hold is its own: it holds
# the traffic again and moves it once the newest revision has the address
# (revision_has_support). A service whose traffic a person pinned or split
# keeps it as it is. The secret itself stays until the new address is set: if
# that update fails, it's mounted again by its full name (an alias went with
# the unmount).
update_service() {
  local hold=()
  [ -z "$HELD_BEFORE" ] || hold=(--no-traffic)
  if [ -n "$SUPPORT_SWITCH" ]; then
    [ -z "$TRAFFIC_LATEST" ] || { hold=(--no-traffic); mark_hold; }
    echo "  Report a problem was a secret: making it a plain setting"
    # Held from the call on: a stop during it may still leave the traffic held.
    [ ${#hold[@]} -eq 0 ] || HELD=1
    if ! gcloud run services update "$SERVICE" --region "$REGION" --quiet "${hold[@]}" --remove-secrets MERGEPACE_SUPPORT_URL; then
      release_hold
      die "the Cloud Run service didn't update (the reason is above): it still has the old Report a problem address. Fix that and run this again."
    fi
  fi
  [ ${#hold[@]} -eq 0 ] || HELD=1
  if ! gcloud run services update "$SERVICE" --region "$REGION" --quiet "${hold[@]}" "$@"; then
    if [ -n "$SUPPORT_SWITCH" ]; then
      echo "Putting the old Report a problem address back." >&2
      if ! gcloud run services update "$SERVICE" --region "$REGION" --quiet "${hold[@]}" \
        --update-secrets "MERGEPACE_SUPPORT_URL=$SUPPORT_SECRET_REF" >/dev/null; then
        # Moving traffic now would serve a revision without the address, so
        # it stays where it was, and the one next step is running this again:
        # it sets the address, then says how to move the traffic (traffic_note).
        HELD=""
        if [ ${#hold[@]} -eq 0 ]; then
          die "the Cloud Run service didn't update, and putting the old Report a problem address back failed too (the reasons are above). Fix that and run this again: it sets the address."
        fi
        if [ -n "$MARKED" ]; then
          die "the Cloud Run service didn't update, and putting the old Report a problem address back failed too (the reasons are above). Visitors stay on the revision from before this run, which has the old address. Fix that and run this again: it sets the address, then moves visitors to it."
        fi
        die "the Cloud Run service didn't update, and putting the old Report a problem address back failed too (the reasons are above). Visitors stay on the revision from before this run, which has the old address. Fix that and run this again: it sets the address, then says how to move visitors to it."
      fi
    fi
    release_hold
    die "the Cloud Run service didn't update (the reason is above). Fix that and run this again."
  fi
  if [ -n "$HELD_BEFORE" ]; then
    # An earlier run's hold: traffic moves only to a newest revision that has
    # the address; otherwise it stays where it is (fail closed).
    move_if_supported ||
      die "the service is updated but its traffic didn't move to the new revision (the command to run is above)."
  elif [ ${#hold[@]} -gt 0 ]; then
    to_latest ||
      die "the service is updated but its traffic didn't move to the new revision (the command to run is above)."
  fi
  [ -z "$SUPPORT_SWITCH" ] || drop_old_support_secret
}

# mark_hold tags the revision serving now (HOLD_TAG) just before an update
# holds the traffic on it, so a later run can tell this script's hold from a
# pin made by hand. It doesn't change who gets which revision. If tagging
# fails, the hold goes on unmarked and it says so: a later run then only says
# how to move the traffic, as for a pin made by hand.
mark_hold() {
  [ -n "$REVISION" ] || return 0
  if gcloud run services update-traffic "$SERVICE" --region "$REGION" --quiet     --update-tags "$HOLD_TAG=$REVISION" >/dev/null 2>&1; then
    MARKED=1
  else
    echo "  Couldn't mark the traffic hold on $REVISION: if this run stops before moving visitors, the next run says how to move them."
  fi
}

# move_if_supported, after an update that held the traffic an earlier run of
# this script held (HELD_BEFORE): moves it to the latest ready revision when
# that revision has a "Report a problem" address (revision_has_support).
# Otherwise, or when it can't be read, the traffic stays held and it says the
# one next step. Fails only when moving the traffic failed (held_note says
# how).
move_if_supported() {
  local latest
  if latest=$(gcloud run services describe "$SERVICE" --region "$REGION"     --format='value(status.latestReadyRevisionName)' 2>/dev/null) && [ -n "$latest" ] &&
    revision_has_support "$latest"; then
    to_latest
    return
  fi
  HELD=""
  echo "  Visitors stay on $HELD_BEFORE, where an earlier run of this script held them: the newest"
  echo "  revision has no Report a problem address (or couldn't be checked). Run this again with"
  echo "  SUPPORT=<https:// page or email address> in front: it sets the address, then moves them."
  HELD_NOTED=1
}

# release_hold, after an update that failed while it held the traffic: sends
# the traffic to the latest ready revision again when that is still
# $REVISION, the one serving before this run, or when its template has a
# "Report a problem" address (revision_has_support: the old address put back
# after a failed update, say). A failed update may have left a newer revision
# ready without the address, and no visitor must get that one, so when the
# latest ready revision lacks it, or it can't be read or checked, the traffic
# stays where it is (fail closed) and it says so.
release_hold() {
  local latest
  [ -n "$HELD" ] || return 0
  if ! latest=$(gcloud run services describe "$SERVICE" --region "$REGION" \
    --format='value(status.latestReadyRevisionName)' 2>/dev/null) || [ -z "$latest" ]; then
    HELD=""
    echo "Visitors stay on the revision from before this run${SERVING:+ ($SERVING)}: couldn't read the" >&2
    echo "service's newest revision to check it. $(rerun_moves)" >&2
    return 0
  fi
  if { [ -n "$SERVING" ] && [ "$latest" = "$SERVING" ]; } || revision_has_support "$latest"; then
    to_latest || true
    return 0
  fi
  HELD=""
  echo "Visitors stay on the revision from before this run${SERVING:+ ($SERVING)}: a newer one may lack" >&2
  echo "the Report a problem address. $(rerun_moves)" >&2
}

# rerun_moves is what running this again does about held traffic: moves it
# when the hold is marked (MARKED), else says how.
rerun_moves() {
  if [ -n "$MARKED" ]; then
    echo "Run this again: it moves them once the newest revision has the address."
  else
    echo "Once this runs to the end, it says how to move them."
  fi
}

# revision_has_support REVISION: succeeds only when the revision's main
# container (main_container in MAIN_PY: the one that lists ports) sets a
# "Report a problem" address, plain or from a secret. Fails when it doesn't,
# when no container lists ports (with sidecars, guessing could check the
# wrong one), or when it can't be read.
revision_has_support() {
  gcloud run revisions describe "$1" --region "$REGION" --format=json 2>/dev/null | python3 -c "$MAIN_PY"'import json,sys
spec = json.load(sys.stdin).get("spec") or {}
main = main_container(spec)
if main is None:
    sys.exit(1)
for e in main.get("env") or []:
    if e.get("name") == "MERGEPACE_SUPPORT_URL" and (e.get("value") or ((e.get("valueFrom") or {}).get("secretKeyRef") or {}).get("name")):
        sys.exit(0)
sys.exit(1)' 2>/dev/null
}

# to_latest sends all traffic to the latest ready revision again, as it was
# before update_service held it. Until then later deploys take no traffic, so
# a failure says how to do it by hand.
to_latest() {
  local untag=()
  [ -z "$MARKED" ] || untag=(--remove-tags "$HOLD_TAG")
  if gcloud run services update-traffic "$SERVICE" --region "$REGION" --quiet --to-latest "${untag[@]}" >/dev/null; then
    HELD=""
    MARKED=""
    TRAFFIC_LATEST=1
    return 0
  fi
  held_note
  return 1
}

# held_note says traffic is still held on the revision from before this run,
# and the command that sends it to the latest revision again.
held_note() {
  HELD=""
  echo "Traffic stays on the revision from before this run, and later deploys take none until you run:" >&2
  echo "  gcloud run services update-traffic $SERVICE --region $REGION --to-latest" >&2
}

# traffic_note: at the end of a run on an existing service whose traffic
# didn't all go to its latest revision (pinned or split by hand, or held by an
# earlier run that stopped before moving it), says that what this run set
# isn't live yet and how to send traffic there.
traffic_note() {
  [ -n "$HAS_SERVICE" ] && [ -z "$TRAFFIC_LATEST" ] && [ -z "$HELD_NOTED" ] || return 0
  echo "Visitors aren't all sent to the latest revision, so what this run set may not be live yet, and"
  echo "later deploys take no traffic. If you didn't set that up on purpose (an earlier run may have"
  echo "stopped before moving it), send all traffic to the latest revision:"
  echo "  gcloud run services update-traffic $SERVICE --region $REGION --to-latest"
}

# secret NAME, value on stdin (use `secret X < file`, not a pipe: NAMES must
# stay). A value equal to the latest version adds no new version. Sets CHANGED
# when it adds one.
CHANGED=""
secret() {
  local value old
  value=$(cat; printf .)
  value=${value%.}
  if gcloud secrets describe "$1" >/dev/null 2>&1; then
    old=$(gcloud secrets versions access latest --secret "$1" 2>/dev/null && printf .) || old=""
    if [ -n "$old" ] && [ "${old%.}" = "$value" ]; then
      echo "  $1 (unchanged)"
    else
      printf '%s' "$value" | gcloud secrets versions add "$1" --data-file=- >/dev/null
      echo "  $1"
      CHANGED=1
    fi
  else
    printf '%s' "$value" | gcloud secrets create "$1" --labels mergepace=env --replication-policy automatic --data-file=- >/dev/null
    echo "  $1"
    CHANGED=1
  fi
  gcloud secrets add-iam-policy-binding "$1" --member "serviceAccount:$RUN_SA" \
    --role roles/secretmanager.secretAccessor >/dev/null
  NAMES+=("$1")
}
NAMES=()

# The hosted server's privacy and terms pages: each text is its own secret
# mounted as a file (Cloud Run wants one folder per secret), and the server's
# own settings file points at them. Nothing is baked into the image, so
# self-hosters' servers don't get them. The settings file is made once and
# then left alone, so changes you make to it stay (add a secret version with
# `gcloud secrets versions add MERGEPACE_SERVER_YML --data-file=...`).
# Sets LEGAL_VOLUMES and LEGAL_ARGS for the service.
LEGAL_VOLUMES=""
LEGAL_ARGS=()

legal_pages() {
  if [ -f "$LEGAL_DIR/privacy.md" ] && [ -f "$LEGAL_DIR/terms.md" ]; then
    say "Privacy and terms pages"
    local keep=${#NAMES[@]}
    secret MERGEPACE_PRIVACY <"$LEGAL_DIR/privacy.md"
    secret MERGEPACE_TERMS <"$LEGAL_DIR/terms.md"
    if gcloud secrets describe MERGEPACE_SERVER_YML >/dev/null 2>&1; then
      echo "  MERGEPACE_SERVER_YML already there: left as it is"
      gcloud secrets add-iam-policy-binding MERGEPACE_SERVER_YML --member "serviceAccount:$RUN_SA" \
        --role roles/secretmanager.secretAccessor >/dev/null
    else
      secret MERGEPACE_SERVER_YML < <(printf 'privacy_file: /etc/mergepace/privacy/privacy.md\nterms_file: /etc/mergepace/terms/terms.md\n')
    fi
    NAMES=("${NAMES[@]:0:keep}") # these are files, not environment variables
    LEGAL_VOLUMES=/etc/mergepace/privacy/privacy.md=MERGEPACE_PRIVACY:latest,/etc/mergepace/terms/terms.md=MERGEPACE_TERMS:latest,/etc/mergepace/server/mergepace.yml=MERGEPACE_SERVER_YML:latest
    LEGAL_ARGS=(--args=--config=/etc/mergepace/server/mergepace.yml)
  else
    if [ -n "$LEGAL_ON" ]; then
      echo "No privacy.md and terms.md in $LEGAL_DIR: the privacy and terms pages are left as they are."
      echo "To use texts in another folder, run it again with LEGAL_DIR=<folder> in front."
    else
      echo "No privacy.md and terms.md in $LEGAL_DIR: the privacy and terms pages stay off."
    fi
  fi
}

# loaded SECRET…: whether the running revision already has the latest version
# of each secret. The server reads them once, when it starts, so a secret
# counts as loaded only when its latest version is older than the service's
# latest ready revision, that revision is the service's latest one and ready
# (else the template holds a change that never started), and all traffic goes
# to it (else visitors may get an older revision without them). Anything that
# can't be read counts as not loaded (the service is updated).
loaded() {
  local rev s t
  [ -n "$REVISION" ] && [ -n "$SETTLED" ] && [ -n "$TRAFFIC_LATEST" ] || return 1
  rev=$(gcloud run revisions describe "$REVISION" --region "$REGION" \
    --format='value(metadata.creationTimestamp)' 2>/dev/null) && [ -n "$rev" ] || return 1
  for s in "$@"; do
    t=$(gcloud secrets versions describe latest --secret "$s" --format='value(createTime)' 2>/dev/null) &&
      [ -n "$t" ] || return 1
    python3 -c 'import datetime,re,sys
def at(v):
    m = re.fullmatch(r"(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d)(\.\d+)?(Z|[+-]\d\d:\d\d)", v.strip())
    frac = (m.group(2) or ".0")[1:7].ljust(6, "0")
    tz = "+00:00" if m.group(3) == "Z" else m.group(3)
    return datetime.datetime.fromisoformat(m.group(1) + "." + frac + tz)
sys.exit(0 if at(sys.argv[1]) < at(sys.argv[2]) else 1)' "$t" "$rev" 2>/dev/null || return 1
  done
}

# legal_loaded: whether the running revision already shows the latest texts.
legal_loaded() {
  [ -n "$LEGAL_ON" ] && loaded MERGEPACE_PRIVACY MERGEPACE_TERMS MERGEPACE_SERVER_YML
}

# support_current: whether every visitor already gets SUPPORT as the
# "Report a problem" address: the template has it as a plain setting, the
# revision made from that template is ready (a failed update leaves the
# template ahead of what runs) and all traffic goes to it.
support_current() {
  [ -z "$SUPPORT_SWITCH" ] && [ "$SUPPORT" = "$SUPPORT_NOW" ] && [ -n "$SETTLED" ] && [ -n "$TRAFFIC_LATEST" ]
}

# service_current: whether a full run's update would bring nothing new: the
# service already has the server's account, the public site, the network, the
# settings and every secret below (mounted as the update mounts them) and runs
# with their latest versions, and the "Report a problem" address is the one it
# has. Anything it can't read counts as not current (the service is updated).
service_current() {
  [ -z "$CHANGED" ] || return 1
  [ -z "$SUPPORT" ] || support_current || return 1
  [ -z "$LEGAL_VOLUMES" ] || legal_loaded || return 1
  printf '%s' "$SERVICE_JSON" | python3 -c "$MAIN_PY"'import json,sys
svc = json.load(sys.stdin)
sa, net, legal, bg, names = sys.argv[1], sys.argv[2], sys.argv[3], sys.argv[4], sys.argv[5:]
tmpl = svc["spec"]["template"]
ann = (tmpl.get("metadata") or {}).get("annotations") or {}
spec = tmpl["spec"]
main = main_container(spec)
if main is None:
    sys.exit(1)
env = {e.get("name"): e for e in main.get("env") or []}
ok = spec.get("serviceAccountName") == sa
ok = ok and ((svc.get("metadata") or {}).get("annotations") or {}).get("run.googleapis.com/invoker-iam-disabled") == "true"
ok = ok and (env.get("MERGEPACE_CLIENT_IP_HEADER") or {}).get("value") == "X-Forwarded-For"
background = (env.get("MERGEPACE_BACKGROUND") or {}).get("value")
ok = ok and (background == "requests") == (bg == "requests")
for n in names:
    ref = ((env.get(n) or {}).get("valueFrom") or {}).get("secretKeyRef") or {}
    ok = ok and ref.get("name") == n and ref.get("key") == "latest"
if net:
    try:
        nis = json.loads(ann.get("run.googleapis.com/network-interfaces") or "[]")
    except ValueError:
        nis = []
    ok = ok and any(isinstance(x, dict) and x.get("network") == net and x.get("subnetwork") == net for x in nis)
    ok = ok and ann.get("run.googleapis.com/vpc-access-egress") == "private-ranges-only"
if legal:
    vols = {v.get("name"): v.get("secret") or {} for v in spec.get("volumes") or []}
    mounts = {m.get("mountPath"): m.get("name") for m in main.get("volumeMounts") or []}
    for item in legal.split(","):
        path, ref = item.split("=", 1)
        secret, key = ref.split(":", 1)
        folder, f = path.rsplit("/", 1)
        v = vols.get(mounts.get(folder)) or {}
        ok = ok and v.get("secretName") == secret and any(
            i.get("key") == key and i.get("path") == f for i in v.get("items") or [])
    ok = ok and "--config=/etc/mergepace/server/mergepace.yml" in (main.get("args") or [])
sys.exit(0 if ok else 1)' "$RUN_SA" "${NET:-}" "$LEGAL_VOLUMES" "$([ "$BILLING_MODE" != request ] || echo requests)" "${NAMES[@]}" 2>/dev/null || return 1
  loaded "${NAMES[@]}"
}

if [ -n "$PAGES_ONLY" ]; then
  [ -n "$HAS_SERVICE" ] ||
    die "no Cloud Run service $SERVICE in $REGION yet. Run bash setup.sh PROJECT_ID OWNER/REPO first."
  legal_pages
  [ -n "$LEGAL_VOLUMES" ] || [ -n "$SUPPORT" ] ||
    die "nothing to update: add privacy.md and terms.md to $LEGAL_DIR, or run it with SUPPORT=<https:// page or email address> in front."
  # Only what changed: texts and an address the running service already has
  # make no new revision.
  flags=()
  legal_new=""
  if [ -n "$LEGAL_VOLUMES" ] && { [ -n "$CHANGED" ] || ! legal_loaded; }; then
    flags+=(--update-secrets "$LEGAL_VOLUMES" "${LEGAL_ARGS[@]}")
    legal_new=1
  fi
  support_new=""
  if [ -n "$SUPPORT" ] && ! support_current; then
    flags+=(--update-env-vars "MERGEPACE_SUPPORT_URL=$SUPPORT")
    support_new=1
  fi
  if [ ${#flags[@]} -gt 0 ]; then
    say "Updating the Cloud Run service"
    update_service "${flags[@]}"
  fi
  say "Done"
  if [ -n "$legal_new" ]; then
    echo "The privacy and terms pages are on, with the texts from $LEGAL_DIR."
  elif [ -n "$LEGAL_VOLUMES" ]; then
    echo "The privacy and terms pages already have these texts: left as they are."
  fi
  if [ -n "$support_new" ]; then
    echo "Report a problem goes to $SUPPORT."
  elif [ -n "$SUPPORT" ]; then
    echo "Report a problem already goes to $SUPPORT: left as it is."
  fi
  leftover_support_secret
  traffic_note
  exit 0
fi

# Request-based billing (docs/hosting.md, "Pay-per-request hosting"):
# CLOUD_RUN_BILLING when given, else MERGEPACE_BACKGROUND in mergepace.env,
# else what the service already has (CPU only while requests run, or the
# background mode an earlier run set), so a later run keeps it without being
# told again. A person picks it once; nothing else is asked.
BILLING_MODE=${CLOUD_RUN_BILLING:-}
case "$BILLING_MODE" in
  ''|request|instance) ;;
  *) die "CLOUD_RUN_BILLING must be request (pay only while requests run) or instance (CPU always on, the default)." ;;
esac
BG_FILE=$(sed -n 's/^MERGEPACE_BACKGROUND=//p' "$ENV_FILE" | tail -n 1 | tr -d '\r')
case "$BG_FILE" in
  '') ;;
  requests|always)
    want=instance
    [ "$BG_FILE" = always ] || want=request
    [ -z "$BILLING_MODE" ] || [ "$BILLING_MODE" = "$want" ] ||
      die "CLOUD_RUN_BILLING=$BILLING_MODE and MERGEPACE_BACKGROUND=$BG_FILE in $ENV_FILE disagree. Remove the MERGEPACE_BACKGROUND line from $ENV_FILE and run this again."
    BILLING_MODE=$want ;;
  *) die "MERGEPACE_BACKGROUND in $ENV_FILE must be requests or always. Fix that line (or remove it) and run this again." ;;
esac
if [ -z "$BILLING_MODE" ]; then
  BILLING_MODE=instance
  if [ -n "$CPU_THROTTLED" ] || [ "$BACKGROUND_NOW" = requests ]; then BILLING_MODE=request; fi
fi
# tick_ok SECRET stops the run when the scheduler can't send SECRET: it takes
# headers as NAME=value pairs split at commas. Checked before anything changes
# for one from mergepace.env, and again for one an earlier run left.
tick_ok() {
  [[ "$1" =~ ^[A-Za-z0-9._~+/-]+$ ]] ||
    die "MERGEPACE_TICK_SECRET can hold only letters, digits and . _ ~ + / -. Make one with openssl rand -hex 32, put it in $ENV_FILE as MERGEPACE_TICK_SECRET=<it> and run this again."
}
if [ "$BILLING_MODE" = request ] && grep -q '^MERGEPACE_TICK_SECRET=' "$ENV_FILE"; then
  tick_ok "$(sed -n 's/^MERGEPACE_TICK_SECRET=//p' "$ENV_FILE" | tail -n 1 | tr -d '\r')"
fi
# Back to CPU always on: the service drops the background mode an earlier run set.
BG_FLAGS=()
[ "$BILLING_MODE" = request ] || [ "$BACKGROUND_NOW" != requests ] || BG_FLAGS=(--remove-env-vars MERGEPACE_BACKGROUND)

NUMBER=$(gcloud projects describe "$PROJECT" --format='value(projectNumber)')
# Retried: this call shares a busy per-minute limit with everyone using gcloud.
billing=""
for _ in 1 2 3 4 5 6; do
  billing=$(gcloud billing projects describe "$PROJECT" --format='value(billingEnabled)' 2>/dev/null) && break
  sleep 20
done
[ "$billing" = "True" ] ||
  die "billing is off for $PROJECT. Turn it on at https://console.cloud.google.com/billing/linkedaccount?project=$PROJECT and run this again."

say "Turning on the services Mergepace uses"
apis=(run.googleapis.com artifactregistry.googleapis.com secretmanager.googleapis.com
  iam.googleapis.com iamcredentials.googleapis.com sts.googleapis.com billingbudgets.googleapis.com)
[ "$DATABASE" = cloudsql ] && apis+=(sqladmin.googleapis.com compute.googleapis.com servicenetworking.googleapis.com)
[ "$BILLING_MODE" = request ] && apis+=(cloudscheduler.googleapis.com)
gcloud services enable "${apis[@]}"
# Newly turned-on services can take a minute to answer.
for _ in $(seq 30); do
  gcloud artifacts repositories list --location "$REGION" >/dev/null 2>&1 && break
  sleep 5
done

say "Image repository"
if ! gcloud artifacts repositories describe mergepace --location "$REGION" >/dev/null 2>&1; then
  gcloud artifacts repositories create mergepace --location "$REGION" \
    --repository-format docker --description "Mergepace server images"
fi
# Keep the 10 newest images; delete others after a week (storage costs money).
policy="$TMP/policy.json"
cat >"$policy" <<'JSON'
[{"name": "keep-newest", "action": {"type": "Keep"}, "mostRecentVersions": {"keepCount": 10}},
 {"name": "delete-old", "action": {"type": "Delete"}, "condition": {"olderThan": "604800s"}}]
JSON
gcloud artifacts repositories set-cleanup-policies mergepace --location "$REGION" \
  --policy "$policy" >/dev/null

say "Service accounts"
for sa in "$SERVICE-run" "$SERVICE-deploy"; do
  gcloud iam service-accounts describe "$sa@$PROJECT.iam.gserviceaccount.com" >/dev/null 2>&1 ||
    gcloud iam service-accounts create "$sa" --display-name "Mergepace ${sa##*-}"
done


NET_FLAGS=()
if [ "$DATABASE" = cloudsql ]; then
  # The database has only a private address, on a small network of its own;
  # Cloud Run reaches it through that network (Direct VPC egress, no extra
  # cost). Many organizations forbid public database addresses anyway.
  say "Private network for the database"
  NET="$SERVICE-net"
  gcloud compute networks describe "$NET" >/dev/null 2>&1 ||
    gcloud compute networks create "$NET" --subnet-mode custom
  gcloud compute networks subnets describe "$NET" --region "$REGION" >/dev/null 2>&1 ||
    gcloud compute networks subnets create "$NET" --network "$NET" --region "$REGION" \
      --range 10.10.0.0/24 --enable-private-ip-google-access
  gcloud compute addresses describe "$NET-google" --global >/dev/null 2>&1 ||
    gcloud compute addresses create "$NET-google" --global --purpose VPC_PEERING \
      --prefix-length 20 --network "$NET"
  peerings=$(gcloud services vpc-peerings list --network "$NET" --format='value(peering)') || peerings=""
  grep -q . <<<"$peerings" ||
    gcloud services vpc-peerings connect --service servicenetworking.googleapis.com \
      --ranges "$NET-google" --network "$NET"
  NET_FLAGS=(--network "$NET" --subnet "$NET" --vpc-egress private-ranges-only)
  # Deploys keep the service on this network.
  gcloud compute networks subnets add-iam-policy-binding "$NET" --region "$REGION" \
    --member "serviceAccount:$DEPLOY_SA" --role roles/compute.networkUser >/dev/null

  say "Database (Cloud SQL, takes about 10 minutes the first time)"
  INSTANCE="$SERVICE-db"
  if ! gcloud sql instances describe "$INSTANCE" >/dev/null 2>&1; then
    # Smallest size, private address only, encrypted connections only, daily
    # backups kept 7 days.
    gcloud sql instances create "$INSTANCE" --region "$REGION" \
      --database-version POSTGRES_17 --edition enterprise --tier db-f1-micro \
      --storage-type SSD --storage-size 10 --storage-auto-increase \
      --network "projects/$PROJECT/global/networks/$NET" --no-assign-ip \
      --ssl-mode ENCRYPTED_ONLY \
      --backup-start-time 08:00 --retained-backups-count 7
  fi
  IP=$(gcloud sql instances describe "$INSTANCE" --format=json |
    python3 -c 'import json,sys; print(next(a["ipAddress"] for a in json.load(sys.stdin)["ipAddresses"] if a["type"] == "PRIVATE"))')
  gcloud sql databases describe mergepace --instance "$INSTANCE" >/dev/null 2>&1 ||
    gcloud sql databases create mergepace --instance "$INSTANCE"
  if ! gcloud secrets describe DATABASE_URL >/dev/null 2>&1; then
    pw=$(openssl rand -hex 24)
    gcloud sql users create mergepace --instance "$INSTANCE" --password "$pw" >/dev/null 2>&1 ||
      gcloud sql users set-password mergepace --instance "$INSTANCE" --password "$pw" >/dev/null
    secret DATABASE_URL < <(printf 'host=%s user=mergepace password=%s dbname=mergepace sslmode=require' "$IP" "$pw")
    unset pw
  else
    NAMES+=(DATABASE_URL)
  fi
fi

say "Secrets"
while IFS= read -r line || [ -n "$line" ]; do
  line=${line%$'\r'}
  case "$line" in ''|'#'*) continue ;; esac
  key=${line%%=*}
  [[ "$key" =~ ^[A-Z_][A-Z0-9_]*$ ]] || die "a line in $ENV_FILE doesn't start with NAME=."
  [ "$key" = DATABASE_URL ] && [ "$DATABASE" = cloudsql ] && continue
  [ "$key" = MERGEPACE_SUPPORT_URL ] && continue # a plain setting, below
  [ "$key" = MERGEPACE_BACKGROUND ] && continue # a plain setting, below
  secret "$key" < <(printf '%s' "${line#*=}")
done <"$ENV_FILE"
secret MERGEPACE_APP_PRIVATE_KEY <"$PEM"
# The tick's secret (request-based billing): from mergepace.env, else the one
# an earlier run made, else a new one. The scheduler job sends it below.
TICK=""
if [ "$BILLING_MODE" = request ]; then
  TICK=$(sed -n 's/^MERGEPACE_TICK_SECRET=//p' "$ENV_FILE" | tail -n 1 | tr -d '\r')
  if [ -n "$TICK" ]; then
    : # made by the loop above
  elif gcloud secrets describe MERGEPACE_TICK_SECRET >/dev/null 2>&1; then
    TICK=$(gcloud secrets versions access latest --secret MERGEPACE_TICK_SECRET) && [ -n "$TICK" ] ||
      die "couldn't read the secret MERGEPACE_TICK_SECRET. Check that this account can read secrets in $PROJECT (Secret Manager Secret Accessor) and run this again."
    echo "  MERGEPACE_TICK_SECRET (unchanged)"
    NAMES+=(MERGEPACE_TICK_SECRET)
  else
    TICK=$(openssl rand -hex 32)
    secret MERGEPACE_TICK_SECRET < <(printf '%s' "$TICK")
  fi
  tick_ok "$TICK"
fi

legal_pages

say "Cloud Run service"
# Count wrong tries and bad webhook deliveries per visitor, not per Google
# front end: its address is the last entry of X-Forwarded-For. Deploys keep
# it (they only add their own settings). Remove it if you put a Google load
# balancer in front: then the last entry is the balancer's.
ENV_VARS=MERGEPACE_CLIENT_IP_HEADER=X-Forwarded-For
[ -z "$SUPPORT" ] || ENV_VARS="$ENV_VARS,MERGEPACE_SUPPORT_URL=$SUPPORT"
[ "$BILLING_MODE" != request ] || ENV_VARS="$ENV_VARS,MERGEPACE_BACKGROUND=requests"
secrets=$(for n in "${NAMES[@]}"; do printf '%s=%s:latest,' "$n" "$n"; done | sed 's/,$//')
[ -z "$LEGAL_VOLUMES" ] || secrets="$secrets,$LEGAL_VOLUMES"
if [ -n "$HAS_SERVICE" ]; then
  # Only what changed: a run that brings nothing new makes no new revision.
  if service_current; then
    echo "  already up to date: no new revision"
  else
    update_service \
      --service-account "$RUN_SA" --update-secrets "$secrets" --update-env-vars "$ENV_VARS" \
      "${BG_FLAGS[@]}" "${NET_FLAGS[@]}" "${LEGAL_ARGS[@]}" --no-invoker-iam-check
  fi
else
  # Public site: no sign-in check by Google (Mergepace does its own). This
  # also works where the organization forbids "allUsers" permissions.
  # A placeholder until the deploy workflow puts Mergepace on it with its
  # settings (one CPU always on, at least one copy, the health checks).
  gcloud run deploy "$SERVICE" --region "$REGION" --quiet \
    --image us-docker.pkg.dev/cloudrun/container/hello \
    --service-account "$RUN_SA" --set-secrets "$secrets" --update-env-vars "$ENV_VARS" "${NET_FLAGS[@]}" "${LEGAL_ARGS[@]}" \
    --no-invoker-iam-check --min-instances 0 --max-instances 1
fi

say "GitHub sign-in for deploys (no stored key)"
gcloud iam workload-identity-pools describe github --location global >/dev/null 2>&1 ||
  gcloud iam workload-identity-pools create github --location global --display-name "GitHub"
# By the repository's numeric id (stays if the repository is renamed) and the
# production environment, not by the token's "sub": organizations can change
# what "sub" holds.
# REPO_ID from the environment wins (a private repository can't be looked up
# without signing in; Cloud Shell has no GitHub sign-in).
REPO_ID=${REPO_ID:-}
[ -n "$REPO_ID" ] || REPO_ID=$(curl -fsS "https://api.github.com/repos/$REPO" 2>/dev/null |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["id"])' 2>/dev/null || true)
ID_HELP="Find the id (a number) with one of these, then run this again with REPO_ID=<the number> in front:
  gh api repos/$REPO --jq .id                       (if gh is installed and signed in)
  curl -H 'Authorization: Bearer <a GitHub token>' https://api.github.com/repos/$REPO   (the \"id\" line)
  or open https://github.com/$REPO, view the page source and search for repository_id"
if [ -z "$REPO_ID" ]; then
  # A private repository: ask, but only when someone can answer.
  echo "Couldn't look up the numeric id of $REPO (it may be private). $ID_HELP" >&2
  [ -t 0 ] || stop
  read -rp "Or type it here: " REPO_ID || true
  [ -n "$REPO_ID" ] || { echo "No id given. Run this again with REPO_ID=<the number> in front." >&2; stop; }
fi
case $REPO_ID in
  *[!0-9]*) echo "That isn't a repository id (a number). $ID_HELP" >&2; stop ;;
esac
COND="assertion.repository_id == '$REPO_ID' && assertion.environment == 'production'"
MAPPING=google.subject=assertion.sub,attribute.repository=assertion.repository,attribute.repository_id=assertion.repository_id
if gcloud iam workload-identity-pools providers describe github --location global \
    --workload-identity-pool github >/dev/null 2>&1; then
  gcloud iam workload-identity-pools providers update-oidc github --location global \
    --workload-identity-pool github --attribute-mapping "$MAPPING" --attribute-condition "$COND" >/dev/null
else
  gcloud iam workload-identity-pools providers create-oidc github --location global \
    --workload-identity-pool github --display-name "GitHub Actions" \
    --issuer-uri https://token.actions.githubusercontent.com \
    --attribute-mapping "$MAPPING" \
    --attribute-condition "$COND"
fi
PROVIDER="projects/$NUMBER/locations/global/workloadIdentityPools/github/providers/github"
gcloud iam service-accounts add-iam-policy-binding "$DEPLOY_SA" --role roles/iam.workloadIdentityUser \
  --member "principalSet://iam.googleapis.com/projects/$NUMBER/locations/global/workloadIdentityPools/github/attribute.repository_id/$REPO_ID" >/dev/null
# An earlier version of this script allowed the deploy by the token's subject;
# running it again must not leave that way in. Fine if it isn't there.
# (A repository renamed since the first run keeps its old subject binding:
# rare, and the binding by id above is the one that counts.)
gcloud iam service-accounts remove-iam-policy-binding "$DEPLOY_SA" --role roles/iam.workloadIdentityUser \
  --member "principal://iam.googleapis.com/projects/$NUMBER/locations/global/workloadIdentityPools/github/subject/repo:$REPO:environment:production" >/dev/null 2>&1 || true
# The deploy account may: push images, update the one service, and run it as
# the server's account. Nothing else (it can't read the secrets).
gcloud artifacts repositories add-iam-policy-binding mergepace --location "$REGION" \
  --member "serviceAccount:$DEPLOY_SA" --role roles/artifactregistry.writer >/dev/null
gcloud run services add-iam-policy-binding "$SERVICE" --region "$REGION" \
  --member "serviceAccount:$DEPLOY_SA" --role roles/run.developer >/dev/null
gcloud iam service-accounts add-iam-policy-binding "$RUN_SA" \
  --member "serviceAccount:$DEPLOY_SA" --role roles/iam.serviceAccountUser >/dev/null

say "Budget alert"
BILLING=$(gcloud billing projects describe "$PROJECT" --format='value(billingAccountName)')
BILLING=${BILLING#billingAccounts/}
if gcloud billing budgets list --billing-account "$BILLING" --format='value(displayName)' 2>/dev/null |
    grep -qx "Mergepace $PROJECT"; then
  echo "  already there"
elif gcloud billing budgets create --billing-account "$BILLING" \
    --display-name "Mergepace $PROJECT" --budget-amount "${BUDGET}USD" \
    --filter-projects "projects/$PROJECT" \
    --threshold-rule percent=0.8 --threshold-rule percent=1.0 >/dev/null 2>&1; then
  echo "  emails the billing admins at 80% and 100% of US\$$BUDGET a month"
else
  echo "  Couldn't make it (you need billing account admin). Make one by hand:"
  echo "  https://console.cloud.google.com/billing/$BILLING/budgets"
fi

URL=$(gcloud run services describe "$SERVICE" --region "$REGION" --format='value(status.url)')

# tick_job URI: the Cloud Scheduler job TICK_JOB posts to URI every minute
# with the tick secret. Made when it isn't there, updated when it differs
# (schedule, address, method or secret), left alone when it matches. The
# secret goes in a flags file only this account can read, never on the
# command line or in the output.
TICK_JOB="$SERVICE-tick"
tick_job() {
  local uri=$1 job="" flags="$TMP/tick-flags.json" key
  if job=$(gcloud scheduler jobs describe "$TICK_JOB" --location "$REGION" --format=json 2>/dev/null) && [ -n "$job" ]; then
    if printf '%s' "$job" | TICK_VALUE=$TICK python3 -c 'import json,os,sys
j = json.load(sys.stdin)
h = j.get("httpTarget") or {}
ok = j.get("schedule") == "* * * * *" and h.get("uri") == sys.argv[1] and h.get("httpMethod") == "POST"
ok = ok and (h.get("headers") or {}).get("Authorization") == "Bearer " + os.environ["TICK_VALUE"]
sys.exit(0 if ok else 1)' "$uri" 2>/dev/null; then
      echo "  $TICK_JOB already calls $uri every minute"
      return 0
    fi
    key=--update-headers
  else
    key=--headers
  fi
  (umask 077 && TICK_VALUE=$TICK python3 -c 'import json,os,sys
print(json.dumps({sys.argv[1]: "Authorization=Bearer " + os.environ["TICK_VALUE"]}))' "$key" >"$flags")
  if [ "$key" = --headers ]; then
    gcloud scheduler jobs create http "$TICK_JOB" --location "$REGION" \
      --description "Mergepace's background work (docs/hosting.md, Pay-per-request hosting)" \
      --schedule "* * * * *" --uri "$uri" --http-method POST --flags-file="$flags" >/dev/null
    echo "  made $TICK_JOB: it calls $uri every minute"
  else
    gcloud scheduler jobs update http "$TICK_JOB" --location "$REGION" \
      --schedule "* * * * *" --uri "$uri" --http-method POST --flags-file="$flags" >/dev/null
    echo "  updated $TICK_JOB: it calls $uri every minute"
  fi
  rm -f "$flags"
}

if [ "$BILLING_MODE" = request ]; then
  say "Background work every minute (Cloud Scheduler)"
  [ -n "$URL" ] || die "couldn't read the address of the Cloud Run service $SERVICE. Run this again."
  tick_job "${URL%/}/internal/tick"
elif gcloud scheduler jobs describe "$TICK_JOB" --location "$REGION" >/dev/null 2>&1; then
  echo
  echo "CPU stays always on, so the tick job $TICK_JOB isn't needed any more. To stop it:"
  echo "  gcloud scheduler jobs delete $TICK_JOB --location $REGION --project $PROJECT"
fi

say "Done. Last step: set these repository variables, then merge to main to deploy"
cat <<EOF
gh variable set CLOUD_RUN_SERVICE --repo $REPO --body $SERVICE
gh variable set GCP_WIF_PROVIDER --repo $REPO --body $PROVIDER
gh variable set GCP_DEPLOY_SA --repo $REPO --body $DEPLOY_SA
EOF
[ "$REGION" = us-central1 ] || echo "gh variable set CLOUD_RUN_REGION --repo $REPO --body $REGION"
[ "$BILLING_MODE" != request ] || echo "gh variable set CLOUD_RUN_BILLING --repo $REPO --body request"
cat <<EOF

The service's own address: $URL
Delete $ENV_FILE and $PEM from this folder now: the secrets are in Secret Manager.
EOF
leftover_support_secret
traffic_note
