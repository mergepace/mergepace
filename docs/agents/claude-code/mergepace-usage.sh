#!/bin/sh
# Mergepace usage reporter for Claude Code (a hook script).
#
# Copy to .claude/hooks/mergepace-usage.sh and wire it up with
# settings.json (see settings.json in this folder and docs/usage.md).
#
# Claude Code does not send token numbers to hooks. They sit in the
# session's transcript on this machine. This script adds them up and sends
# numbers only to Mergepace: it never reads or sends message text.
#
# Needs sh, jq and curl. If anything is missing or fails it exits 0 with
# one line on stderr, so it never blocks the agent (the one exception is
# option B's single "please report" block, see docs/usage.md).
#
# Tested with Claude Code 2.x transcripts (one JSON object per line, with
# "type":"assistant" lines holding message.id, message.model and
# message.usage). The transcript format is private and may change.
#
# Settings read from the environment:
#   MERGEPACE_URL         Mergepace address, e.g. https://mergepace.example.com
#                         (the settings snippet on Mergepace's Setup page sets it)
#   MERGEPACE_TOKEN       agent access key (leave unset when the network adds it)
#   MERGEPACE_REPO        owner/name; default: taken from the "origin" remote
#   MERGEPACE_USAGE_MODE  "agent" for option B (ask the agent to send the report)

say() { echo "mergepace-usage: $*" >&2; }
docs=https://github.com/mergepace/mergepace/blob/main/docs/usage.md

main() {
  for tool in jq curl; do
    command -v "$tool" >/dev/null 2>&1 || { say "$tool is missing, so no usage report was sent. Install it, or see $docs"; return 0; }
  done

  input=$(cat) || return 0
  field() { printf '%s' "$input" | jq -r "$1 // empty" 2>/dev/null; }

  event=$(field .hook_event_name)
  transcript=$(field .transcript_path)
  cwd=$(field .cwd)
  session=$(field .session_id)
  active=$(field .stop_hook_active)
  [ -n "$cwd" ] || cwd=$(pwd)

  case "$event" in
    SessionEnd) kind=final ;;
    Stop | PreToolUse) kind=snapshot ;;
    *) say "unknown hook event '$event', so no usage report was sent."; return 0 ;;
  esac
  # Option B sends no snapshots before tool calls: its one report is the
  # final one at Stop (see docs/usage.md).
  [ "${MERGEPACE_USAGE_MODE:-}" = "agent" ] && [ "$event" = "PreToolUse" ] && return 0
  if [ -z "$transcript" ] || [ ! -r "$transcript" ]; then
    say "no readable transcript, so no usage report was sent."
    return 0
  fi

  # The session's transcript plus the subagents' transcripts, which sit in
  # a folder named like the transcript without ".jsonl".
  files="$transcript"
  subdir="${transcript%.jsonl}/subagents"
  if [ -d "$subdir" ]; then
    for f in "$subdir"/*.jsonl; do [ -r "$f" ] && files="$files
$f"; done
  fi

  # Keep only ids, model, usage numbers, tool-call ids and the time.
  # No text field is ever selected.
  sums=$(printf '%s\n' "$files" | while IFS= read -r f; do
    jq -R -c 'fromjson? | select(type == "object" and .type == "assistant"
        and (.message | type) == "object" and (.message.id | type) == "string"
        and (.message.usage | type) == "object")
      | {id: .message.id, model: (.message.model | strings // null), ts: (.timestamp | strings // null),
         r: (.message.usage.input_tokens // 0), w: (.message.usage.output_tokens // 0),
         cr: (.message.usage.cache_read_input_tokens // 0),
         cw: (.message.usage.cache_creation_input_tokens // 0),
         tools: [.message.content[]? | select(type == "object" and .type == "tool_use") | .id | strings]}' "$f" 2>/dev/null
  done | jq -s -c '
      def num: if type == "number" then floor else 0 end;
      def ok: test("^[A-Za-z0-9._:/@-]{1,100}$");
      (group_by(.id) | map({
          model: ([.[].model | select(. != null and ok)] | last),
          r: (map(.r | num) | max), w: (map(.w | num) | max),
          cr: (map(.cr | num) | max), cw: (map(.cw | num) | max)})) as $m
      | {n: ($m | length),
         read: ($m | map(.r) | add // 0), written: ($m | map(.w) | add // 0),
         cache_read: ($m | map(.cr) | add // 0), cache_write: ($m | map(.cw) | add // 0),
         steps: ([.[].tools[]] | unique | length),
         started: ([.[].ts | select(. != null)] | min), ended: ([.[].ts | select(. != null)] | max),
         models: ($m | map(select(.model != null)) | group_by(.model) | map({model: .[0].model,
            read: (map(.r) | add), written: (map(.w) | add),
            cache_read: (map(.cr) | add), cache_write: (map(.cw) | add)})
            | sort_by(-.written) | .[:8])}' 2>/dev/null) || sums=""
  if [ -z "$sums" ] || [ "$(printf '%s' "$sums" | jq -r .n 2>/dev/null)" = "0" ] || [ "$(printf '%s' "$sums" | jq -r .n 2>/dev/null)" = "" ]; then
    say "no token numbers in the transcript yet, so no usage report was sent."
    return 0
  fi

  # Start ID and agent name: from .git/mergepace-agent, which
  # "mergepace work" writes before the agent starts. A run without it (a
  # scheduled cloud session, say) names both in its own Mergepace calls:
  # the start_id and agent fields of those tool calls are read, nothing else.
  gitdir=$(git -C "$cwd" rev-parse --absolute-git-dir 2>/dev/null) || gitdir="$cwd/.git"
  agent=""; start=""
  if [ -r "$gitdir/mergepace-agent" ]; then
    agent=$(sed -n 's/^agent=//p' "$gitdir/mergepace-agent" | head -n 1 | tr -d '\r')
    start=$(sed -n 's/^start_id=//p' "$gitdir/mergepace-agent" | head -n 1 | tr -d '\r')
  fi
  if [ -z "$start" ] || [ -z "$agent" ]; then
    ids=$(jq -R -c 'fromjson? | select(type == "object" and .type == "assistant" and (.message | type) == "object")
        | .message.content[]? | select(type == "object" and .type == "tool_use" and (.name | type) == "string"
            and (.name | test("^mcp__.+__(start_info|next_task|claim_task|renew_claim|release_claim|add_files|can_merge|approve_pr|report_checks|report_usage)$"))
            and (.input | type) == "object")
        | {s: ((.input.start_id | strings | select(test("^s-[0-9a-f]{4,32}$"))) // null),
           a: ((.input.agent | strings | select(test("^[A-Za-z0-9._/-]{1,100}$"))) // null)}' "$transcript" 2>/dev/null |
      jq -s -r '([.[].s | select(. != null)] | first // ""), ([.[].a | select(. != null)] | first // "")' 2>/dev/null) || ids=""
    [ -n "$start" ] || start=$(printf '%s\n' "$ids" | sed -n 1p)
    [ -n "$agent" ] || agent=$(printf '%s\n' "$ids" | sed -n 2p)
  fi
  # An agent name ends with its start ID (builder-a-s-7f3c): the start ID
  # when none was named, and the name without it. Mergepace puts the login
  # in front of the name itself.
  agent=${agent##*/}
  if [ -z "$start" ]; then
    start=$(printf '%s' "$agent" | tr 'A-Z' 'a-z' | sed -n 's/^.*-\(s-[0-9a-f]\{4,32\}\)$/\1/p')
  fi
  agent=$(printf '%s' "$agent" | tr 'A-Z' 'a-z' | sed 's/-s-[0-9a-f]*$//')
  printf '%s' "$agent" | grep -Eq '^[a-z0-9._-]{1,60}$' || agent=""
  printf '%s' "$start" | grep -Eq '^s-[0-9a-f]{4,32}$' || start=""
  # Option B: one final report per session. Once one was sent, or the agent
  # was asked to send it, later Stop and SessionEnd events send nothing.
  finalmark=""
  if [ "${MERGEPACE_USAGE_MODE:-}" = "agent" ]; then
    finalmark="$gitdir/mergepace-usage-final-${session:-session}"
    [ -e "$finalmark" ] && return 0
  fi

  role=""
  case "$agent" in builder*) role=builder ;; reviewer*) role=reviewer ;; planner*) role=planner ;; esac

  repo="${MERGEPACE_REPO:-}"
  if [ -z "$repo" ]; then
    remote=$(git -C "$cwd" remote get-url origin 2>/dev/null) || remote=""
    repo=$(printf '%s' "$remote" | sed -E 's#/*$##; s#\.git$##; s#^.*[:/]([^/:]+/[^/:]+)$#\1#')
  fi
  printf '%s' "$repo" | grep -Eq '^[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$' || {
    say "can't tell which repository this is. Set MERGEPACE_REPO to owner/name."; return 0; }

  rid=$(od -An -N12 -tx1 /dev/urandom 2>/dev/null | tr -d ' \n')
  [ -n "$rid" ] || { say "can't make a random report ID here (/dev/urandom can't be read), so no usage report was sent."; return 0; }

  # Option B asks the agent to send a final report once; it is a final
  # report because the session ends after that turn.
  sendkind="$kind"
  [ "${MERGEPACE_USAGE_MODE:-}" = "agent" ] && [ "$event" = "Stop" ] && sendkind=final

  body=$(printf '%s' "$sums" | jq -c --arg repo "$repo" --arg rid "$rid" --arg kind "$sendkind" \
    --arg start "$start" --arg agent "$agent" --arg role "$role" --arg run "$session" '
    {repo: $repo, report_id: $rid, kind: $kind, source: "claude-code-hook",
     tokens: {read: .read, written: .written, cache_read: .cache_read, cache_write: .cache_write},
     models: .models, steps: .steps}
    + (if $start != "" then {start_id: $start} else {} end)
    + (if $agent != "" then {agent: $agent} else {} end)
    + (if $role != "" then {role: $role} else {} end)
    + (if $run != "" then {run: $run} else {} end)
    + (if .started != null then {started_at: .started} else {} end)
    + (if $kind == "final" and .ended != null then {ended_at: .ended} else {} end)') || { say "could not build the report."; return 0; }
  [ -n "$body" ] || return 0

  sent=""
  if [ -n "${MERGEPACE_URL:-}" ]; then
    tmp=$(mktemp 2>/dev/null) || tmp=""
    if [ -n "$tmp" ]; then
      printf '%s' "$body" > "$tmp"
      # The key goes in through a config on stdin, not the command line.
      code=$( { if [ -n "${MERGEPACE_TOKEN:-}" ] && printf '%s' "$MERGEPACE_TOKEN" | grep -Eq '^[A-Za-z0-9._~+/=-]{1,500}$'; then printf 'header = "Authorization: Bearer %s"\n' "$MERGEPACE_TOKEN"; fi
                printf 'header = "Content-Type: application/json"\n'; } |
        curl -sS -m 8 -o /dev/null -w '%{http_code}' -K - --data-binary "@$tmp" \
          "${MERGEPACE_URL%/}/api/v1/usage" 2>/dev/null) || code=""
      rm -f "$tmp"
      case "$code" in
        200 | 202) sent=yes; [ -n "$finalmark" ] && [ "$sendkind" = "final" ] && : > "$finalmark" 2>/dev/null ;;
        "" | 000) say "could not reach Mergepace at ${MERGEPACE_URL%/}, so this usage report was not sent. In a cloud session, add its host to the environment's allowed domains (or use option B). See $docs" ;;
        401) say "Mergepace answered 401: no access key came with the usage report. In a cloud session, add an access key as a network secret for Mergepace's host; on your machine, set MERGEPACE_TOKEN. See $docs" ;;
        403) say "the usage report was refused (403). In a cloud session, check Mergepace's host is in the environment's allowed domains; then check the access key is for this repository. See $docs" ;;
        *) say "Mergepace answered $code to the usage report. Check MERGEPACE_URL, the access key and the repository name. See $docs" ;;
      esac
    fi
  elif [ "${MERGEPACE_USAGE_MODE:-}" != "agent" ]; then
    # Option B doesn't use MERGEPACE_URL, so it never asks for it.
    say "MERGEPACE_URL is not set, so this usage report was not sent. Copy the settings snippet from Mergepace's Setup page into .claude/settings.json: it sets MERGEPACE_URL. See $docs"
  fi

  # Option B: block the stop once and ask the agent to send the report.
  if [ -z "$sent" ] && [ "${MERGEPACE_USAGE_MODE:-}" = "agent" ] && [ "$event" = "Stop" ] && [ "$active" != "true" ]; then
    if [ -n "$finalmark" ] && [ ! -e "$finalmark" ]; then
      : > "$finalmark" 2>/dev/null
      jq -n -c --arg body "$body" '{decision: "block",
        reason: ("Before you stop: call the Mergepace report_usage tool once with exactly these fields, and change nothing in them. " + $body)}'
    fi
  fi
  return 0
}

main "$@" || true
exit 0
