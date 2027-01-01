#!/bin/sh
# Mergepace work saver: saves a run's edits to a branch of their own as it
# goes, so a run that stops (out of credits, a time limit, a crash) loses
# at most about 5 minutes of work. Design: docs/design/resume/README.md,
# sections 1 and 2. How to turn it on: docs/saved-work.md.
#
# Copy to .claude/hooks/mergepace-save.sh and run it from the PostToolUse,
# Stop, StopFailure and SessionEnd hooks (the snippet is in
# docs/saved-work.md). "mergepace work" runs this same script for agents
# that have no hooks. By hand: sh mergepace-save.sh save, or
# sh mergepace-save.sh stop <credits|time_limit|error> [<reset time>].
#
# What it does, and never does:
# - It commits from an index of its own: the agent's branch, staging and
#   files are never touched. The commit has the agent's HEAD (and the last
#   save) as parents and goes to the saved branch Mergepace named for the
#   claim, never anywhere else. Without a saved branch it saves nothing.
# - It saves only files the claim covers, never an ignored file and never
#   one that looks like it holds a secret. The commit message names the
#   files it left out.
# - It saves only when something changed: at most every 5 minutes while
#   the run works, and once more when the run stops. The last save says
#   why the run stopped (the fixed Mergepace- lines below).
# - It runs as a process of its own, so the save isn't cut off when the
#   agent tool exits, and it costs no tokens.
# - It never stops the agent: every failure ends quietly (exit 0). The
#   last run's lines are in .git/mergepace-save.log.
#
# Needs sh and git; jq to read the hook's input and the claim from the
# run's transcript (without jq it reads only .git/mergepace-save).
#
# Read from the environment (all optional):
#   MERGEPACE_START_ID   the run's start ID ("mergepace work" sets it)
#   MERGEPACE_RESETS_AT  when the credits come back (RFC 3339), if known

say() { echo "mergepace-save: $*" >&2; }
set -f # no file name globbing: the claim's paths hold * and ?

# The fixed lines of the last save's message (internal/savework reads them).
L_START="Mergepace-Start:"
L_STOPPED="Mergepace-Stopped:"
L_RESETS="Mergepace-Resets-At:"
L_LEFT="Mergepace-Left-Out:"
every=300       # at most one save every 5 minutes while the run works
lockwait=150    # the last save waits this long for another one: over a push's 120
maxleft=50      # files named in one message as left out
maxbytes=5000000

# The check behind the "no secrets" rule (internal/agentrules), as an
# extended regular expression, with a few more key formats.
secret_re='(secret|token|passw(or)?d|api[_-]?key)["'"'"']?[[:space:]]*[:=][[:space:]]*["'"'"'][^"'"'"'[:space:]]{12,}["'"'"']|-----BEGIN [A-Z ]*PRIVATE KEY-----|AKIA[0-9A-Z]{16}|gh[pousr]_[0-9A-Za-z]{36}|github_pat_[0-9A-Za-z_]{20,}|xox[abprs]-[0-9A-Za-z-]{10,}|sk-[A-Za-z0-9_-]{20,}'

# secret_name: file names that hold keys or passwords whatever is in them.
secret_name() {
  b=$(basename "$1" | tr 'A-Z' 'a-z')
  case "$b" in
    .env | .env.* | *.env | *.pem | *.key | *.p12 | *.pfx | *.jks | *.keystore | *.asc | *.gpg | \
      id_rsa* | id_dsa* | id_ecdsa* | id_ed25519* | .netrc | .npmrc | .pypirc | .pgpass | \
      credentials | credentials.* | *credentials*.json | *.tfvars | *.tfstate | secrets.* | .htpasswd) return 0 ;;
  esac
  return 1
}

# reason_of maps a hook's error text to why the run stopped.
reason_of() {
  r=$(printf '%s' "$1" | tr 'A-Z' 'a-z')
  case "$r" in
    "") ;;
    credits | time_limit | error) printf '%s' "$r" ;;
    *rate_limit* | *rate-limit* | *billing* | *credit* | *quota* | *usage_limit* | *usage\ limit* | *plan_limit* | *insufficient*) printf credits ;;
    *timeout* | *timed_out* | *time_limit* | *max_turns* | *deadline*) printf time_limit ;;
    *) printf error ;;
  esac
}

valid_start() { printf '%s' "$1" | grep -Eq '^s-[0-9a-f]{4,32}$'; }
valid_branch() {
  printf '%s' "$1" | grep -Eq '^mergepace/saved/[A-Za-z0-9._/-]{1,200}$' || return 1
  case "$1" in *..* | */ | *.lock | *//* | */.*) return 1 ;; esac
  return 0
}
valid_path() {
  [ -n "$1" ] || return 1
  case "$1" in /* | *..* | :* | *"
"*) return 1 ;; esac
  printf '%s' "$1" | grep -Eq '^[A-Za-z0-9._/*?{},@+=-]{1,300}$'
}
valid_time() {
  printf '%s' "$1" | grep -Eq '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}(:[0-9]{2}(\.[0-9]+)?)?(Z|[+-][0-9]{2}:[0-9]{2})$'
}

# hook reads the hook's JSON from stdin: the event, the folder, the
# transcript and, for a turn that failed, its error. Only those fields.
hook() {
  [ -t 0 ] && return 0
  input=$(cat 2>/dev/null) || return 0
  [ -n "$input" ] || return 0
  command -v jq >/dev/null 2>&1 || return 0
  f() { printf '%s' "$input" | jq -r "$1 // empty | strings" 2>/dev/null | head -n 1; }
  ev=$(f .hook_event_name)
  [ -n "$ev" ] && event=$ev
  c=$(f .cwd)
  [ -n "$c" ] && cwd=$c
  transcript=$(f .transcript_path)
  if [ "$ev" = "StopFailure" ]; then
    why=$(printf '%s' "$input" | jq -r '[.error, .error_type, .reason, .stop_reason, .error.type?, .error.message?] | map(strings) | join(" ")' 2>/dev/null)
    reason=$(reason_of "${why:-error}")
  fi
}

parent() {
  event=${1:-}
  reason=$(reason_of "${2:-}")
  resets=${3:-${MERGEPACE_RESETS_AT:-}}
  cwd=$(pwd)
  transcript=""
  [ -n "$event" ] || hook
  case "$event" in
    save | tick | PostToolUse | PreToolUse | "") kind=tick ;;
    stop | Stop | SessionEnd | StopFailure) kind=final ;;
    *) say "unknown event '$event': nothing was saved."; return 0 ;;
  esac
  valid_time "$resets" || resets=""
  export MERGEPACE_SAVE_KIND="$kind" MERGEPACE_SAVE_REASON="$reason" MERGEPACE_SAVE_RESETS="$resets" \
    MERGEPACE_SAVE_DIR="$cwd" MERGEPACE_SAVE_TRANSCRIPT="$transcript"
  gitdir=$(git -C "$cwd" rev-parse --absolute-git-dir 2>/dev/null) || return 0
  if [ "${MERGEPACE_SAVE_FOREGROUND:-}" = "1" ] || [ ! -r "$0" ]; then
    child
    return 0
  fi
  # A process of its own, in a session of its own, so it outlives the tool.
  if command -v setsid >/dev/null 2>&1; then
    MERGEPACE_SAVE_CHILD=1 setsid sh "$0" </dev/null >/dev/null 2>"$gitdir/mergepace-save.log" &
  else
    MERGEPACE_SAVE_CHILD=1 nohup sh "$0" </dev/null >/dev/null 2>"$gitdir/mergepace-save.log" &
  fi
  return 0
}

# claim finds the saved branch, the claim's paths and the start ID: from
# .git/mergepace-save ("mergepace work" writes it), else from the last
# next_task or claim_task answer in the run's transcript. Only the fields
# saved_branch, save_paths and start_id are read, and each is checked.
claim() {
  branch=""; paths=""; start=""
  if [ -r "$gitdir/mergepace-save" ]; then
    branch=$(sed -n 's/^branch=//p' "$gitdir/mergepace-save" | head -n 1 | tr -d '\r')
    paths=$(sed -n 's/^path=//p' "$gitdir/mergepace-save" | tr -d '\r')
    start=$(sed -n 's/^start_id=//p' "$gitdir/mergepace-save" | head -n 1 | tr -d '\r')
  fi
  t=${MERGEPACE_SAVE_TRANSCRIPT:-}
  if [ -z "$branch" ] && [ -n "$t" ] && [ -r "$t" ] && command -v jq >/dev/null 2>&1; then
    got=$(jq -R -c 'fromjson? | select(type == "object" and (.message | type) == "object")' "$t" 2>/dev/null | jq -s -r '
      def answers: [.[] | select(.type == "assistant") | .message.content[]?
          | select(type == "object" and .type == "tool_use" and (.name | type) == "string"
              and (.name | test("^mcp__.+__(next_task|claim_task)$"))) | .id];
      answers as $ids
      | [.[] | select(.type == "user") | .message.content[]?
          | select(type == "object" and .type == "tool_result" and (.tool_use_id as $i | $ids | any(.[]; . == $i)))
          | .content | (if type == "string" then . else ([.[]? | select(type == "object") | .text | strings] | join("")) end)
          | fromjson? | select(type == "object" and (.saved_branch | type) == "string")]
      | last // empty
      | ("branch=" + .saved_branch), ((.save_paths // [])[]? | strings | "path=" + .),
        ("start_id=" + ((.start_id // "") | strings))' 2>/dev/null) || got=""
    branch=$(printf '%s\n' "$got" | sed -n 's/^branch=//p' | head -n 1)
    paths=$(printf '%s\n' "$got" | sed -n 's/^path=//p')
    [ -n "$start" ] || start=$(printf '%s\n' "$got" | sed -n 's/^start_id=//p' | head -n 1)
  fi
  if [ -z "$start" ] && [ -r "$gitdir/mergepace-agent" ]; then
    start=$(sed -n 's/^start_id=//p' "$gitdir/mergepace-agent" | head -n 1 | tr -d '\r')
  fi
  [ -n "$start" ] || start=${MERGEPACE_START_ID:-}
  valid_start "$start" || start=""
  valid_branch "$branch" || branch=""
}

child() {
  cd "${MERGEPACE_SAVE_DIR:-.}" 2>/dev/null || return 0
  top=$(git rev-parse --show-toplevel 2>/dev/null) || { say "not in a git repository: nothing was saved."; return 0; }
  cd "$top" || return 0
  gitdir=$(git rev-parse --absolute-git-dir 2>/dev/null) || return 0
  kind=${MERGEPACE_SAVE_KIND:-tick}
  reason=$(reason_of "${MERGEPACE_SAVE_REASON:-}")
  resets=${MERGEPACE_SAVE_RESETS:-}
  valid_time "$resets" || resets=""
  say "saving the run's edits ($kind)."
  state="$gitdir/mergepace-save.state"
  # Before the claim is read (the whole transcript) and the lock is taken:
  # a save that isn't due must not hold up the last one.
  too_soon && return 0
  claim
  if [ -z "$branch" ]; then
    say "Mergepace named no saved branch for this run (saving is off, or no task is claimed): nothing was saved."
    return 0
  fi

  lock="$gitdir/mergepace-save.lock"
  take_lock || return 0
  trap 'rm -f "$gitdir/mergepace-save.index" "$gitdir/mergepace-save.msg"; rmdir "$lock" 2>/dev/null' EXIT INT TERM HUP
  save
}

# take_lock lets one save run at a time. While another one runs, a save on
# the way gives up: the next one comes in 5 minutes. The last save waits
# for it instead, since nothing after it says why the run stopped; a lock
# held for longer than a push may take was left by a save that was killed,
# so the last save takes it over. So does any save after 10 minutes.
take_lock() {
  mkdir "$lock" 2>/dev/null && return 0
  if [ "$kind" = "final" ]; then
    say "waiting for another save to finish."
    waited=0
    while [ "$waited" -lt "$lockwait" ]; do
      sleep 1
      waited=$((waited + 1))
      mkdir "$lock" 2>/dev/null && return 0
    done
  elif [ -z "$(find "$lock" -maxdepth 0 -mmin +10 2>/dev/null)" ]; then
    return 1
  fi
  rmdir "$lock" 2>/dev/null
  mkdir "$lock" 2>/dev/null
}

# too_soon says whether a save on the way came less than 5 minutes after
# the last one. The run's last save never does.
too_soon() {
  [ "$kind" = "tick" ] || return 1
  now=$(date +%s)
  last=$(sed -n 's/^last=//p' "$state" 2>/dev/null | head -n 1)
  case "$last" in '' | *[!0-9]*) last=0 ;; esac
  [ $((now - last)) -lt "$every" ] && [ "$now" -ge "$last" ]
}

save() {
  too_soon && return 0 # another save may have ended since the first look
  now=$(date +%s)
  ltree=""; lcommit=""; lbranch=""; lreason=""
  if [ -r "$state" ]; then
    ltree=$(sed -n 's/^tree=//p' "$state" | head -n 1)
    lcommit=$(sed -n 's/^commit=//p' "$state" | head -n 1)
    lbranch=$(sed -n 's/^branch=//p' "$state" | head -n 1)
    lreason=$(sed -n 's/^reason=//p' "$state" | head -n 1)
  fi
  if [ "$lbranch" != "$branch" ]; then ltree=""; lcommit=""; lreason=""; fi

  GIT_INDEX_FILE="$gitdir/mergepace-save.index"
  export GIT_INDEX_FILE GIT_OPTIONAL_LOCKS=0 GIT_TERMINAL_PROMPT=0
  rm -f "$GIT_INDEX_FILE"
  head=$(git rev-parse -q --verify 'HEAD^{commit}' 2>/dev/null) || head=""
  if [ -n "$head" ]; then
    git read-tree "$head" 2>/dev/null || { say "can't read HEAD: nothing was saved."; return 0; }
  else
    git read-tree --empty 2>/dev/null || return 0
  fi
  git update-index -q --refresh >/dev/null 2>&1

  # The claim's paths as git pathspecs (glob: * stays in one folder, **
  # goes through folders, as Mergepace matches them).
  set --
  for p in $(printf '%s\n' "$paths"); do
    valid_path "$p" && set -- "$@" ":(glob)$p"
  done
  if [ "$#" -eq 0 ]; then
    say "the claim names no files to save: nothing was saved."
    return 0
  fi
  g() { git -c core.quotepath=off "$@" 2>/dev/null; }
  all=$( { g diff-files --name-only --no-renames; g ls-files --others --exclude-standard; } | sort -u)
  covered=$( { g diff-files --name-only --no-renames -- "$@"; g ls-files --others --exclude-standard -- "$@"; } | sort -u)

  keep=""; left=""; nleft=0
  add_left() {
    nleft=$((nleft + 1))
    [ "$nleft" -le "$maxleft" ] && left="$left$L_LEFT $1 ($2)
"
  }
  old_ifs=$IFS
  IFS='
'
  for f in $all; do
    case "$f" in
      \"*) add_left "$f" "a name it can't save" ;;
      *)
        if ! printf '%s\n' "$covered" | grep -Fxq -- "$f"; then
          add_left "$f" "not in the claim"
        elif git check-ignore -q --no-index -- "$f" 2>/dev/null; then
          add_left "$f" "ignored"
        elif secret_name "$f"; then
          add_left "$f" "may hold a secret"
        elif [ -f "$f" ] && [ ! -L "$f" ] && grep -Eiq -- "$secret_re" "$f" 2>/dev/null; then
          add_left "$f" "may hold a secret"
        elif [ -f "$f" ] && [ "$(wc -c <"$f" 2>/dev/null || echo 0)" -gt "$maxbytes" ]; then
          add_left "$f" "over 5 MB"
        else
          keep="$keep$f
"
        fi
        ;;
    esac
  done
  IFS=$old_ifs
  [ "$nleft" -gt "$maxleft" ] && left="$left$L_LEFT and $((nleft - maxleft)) more
"

  if [ -n "$keep" ]; then
    printf '%s' "$keep" | git update-index --add --remove --stdin 2>/dev/null || { say "git couldn't stage the files: nothing was saved."; return 0; }
  fi
  tree=$(git write-tree 2>/dev/null) || { say "git couldn't write the tree: nothing was saved."; return 0; }
  htree=""
  [ -n "$head" ] && htree=$(git rev-parse -q --verify "$head^{tree}" 2>/dev/null)

  # Something changed: the files since the last save (or since HEAD, for
  # the first), or the run stopped with a reason not said yet.
  changed=""
  if [ -n "$ltree" ]; then
    [ "$tree" != "$ltree" ] && changed=yes
  elif [ "$tree" != "$htree" ]; then
    changed=yes
  fi
  if [ "$kind" = "final" ] && [ -n "$reason" ] && [ "$reason" != "$lreason" ]; then changed=yes; fi
  if [ -z "$changed" ]; then
    write_state "$ltree" "$lcommit" "$lreason"
    return 0
  fi

  msg="$gitdir/mergepace-save.msg"
  {
    if [ "$kind" = "final" ]; then echo "Saved work: the run stopped"; else echo "Saved work"; fi
    echo
    echo "Mergepace saved these edits as the run went. The run's own branch is unchanged."
    echo
    [ -n "$start" ] && echo "$L_START $start"
    if [ "$kind" = "final" ] && [ -n "$reason" ]; then
      echo "$L_STOPPED $reason"
      [ -n "$resets" ] && echo "$L_RESETS $resets"
    fi
    printf '%s' "$left"
  } >"$msg"
  set --
  [ -n "$head" ] && set -- -p "$head"
  if [ -n "$lcommit" ] && [ "$lcommit" != "$head" ] && git cat-file -e "$lcommit^{commit}" 2>/dev/null; then
    set -- "$@" -p "$lcommit"
  fi
  if [ -z "$(git config user.email 2>/dev/null)" ]; then
    export GIT_AUTHOR_NAME="Mergepace save" GIT_AUTHOR_EMAIL="save@mergepace.invalid" \
      GIT_COMMITTER_NAME="Mergepace save" GIT_COMMITTER_EMAIL="save@mergepace.invalid"
  fi
  commit=$(git commit-tree "$tree" "$@" -F "$msg" 2>/dev/null) || { say "git couldn't make the commit: nothing was saved."; return 0; }
  to="$commit:refs/heads/$branch"
  # To origin's address, not its name, so no ref of the agent's clone
  # changes (a push to a remote's name updates its remote-tracking refs).
  # Some git versions update them for an address too: put them back.
  url=$(git remote get-url --push origin 2>/dev/null) || { say "the clone has no origin: nothing was saved."; return 0; }
  tracking=$(git for-each-ref --format='%(refname) %(objectname)' refs/remotes/ 2>/dev/null)
  if command -v timeout >/dev/null 2>&1; then
    timeout 120 git push --quiet --no-verify -- "$url" "$to" >/dev/null 2>&1
  else
    git push --quiet --no-verify -- "$url" "$to" >/dev/null 2>&1
  fi
  pushed=$?
  restore_tracking "$tracking"
  if [ "$pushed" -ne 0 ]; then
    say "the push to $branch was refused or failed: this save is kept on this machine only, and the next one tries again."
    write_state "$ltree" "$lcommit" "$lreason"
    return 0
  fi
  r=""
  [ "$kind" = "final" ] && r=$reason
  [ -z "$r" ] && r=$lreason
  write_state "$tree" "$commit" "$r"
  say "saved to $branch ($(printf '%s' "$keep" | grep -c .) files, $nleft left out)."
}

# restore_tracking puts the clone's remote-tracking refs back as they were
# before the push ($1: "<ref> <id>" lines): a ref the push added goes, a
# ref it moved goes back. Each change checks the ref still holds what the
# push left, so a fetch of the agent's own in between is never undone.
restore_tracking() {
  git for-each-ref --format='%(refname) %(objectname)' refs/remotes/ 2>/dev/null |
    while read -r ref now; do
      was=$(printf '%s\n' "$1" | awk -v r="$ref" '$1 == r { print $2; exit }')
      if [ -z "$was" ]; then
        git update-ref -d "$ref" "$now" 2>/dev/null
      elif [ "$was" != "$now" ]; then
        git update-ref -m "mergepace-save: put back" "$ref" "$was" "$now" 2>/dev/null
      fi
    done
  return 0
}

write_state() {
  printf 'last=%s\nbranch=%s\ntree=%s\ncommit=%s\nreason=%s\n' "$now" "$branch" "$1" "$2" "$3" >"$state.tmp" 2>/dev/null &&
    mv -f "$state.tmp" "$state" 2>/dev/null
}

if [ "${MERGEPACE_SAVE_CHILD:-}" = "1" ]; then
  child || true
else
  parent "$@" || true
fi
exit 0
