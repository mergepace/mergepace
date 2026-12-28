package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// ---- "Agents report their usage" (usage design, build step U16) -----------

// usageHookScript and usageSettingsSnippet are what the row's Claude Code
// steps copy: the files docs/agents/claude-code/mergepace-usage.sh and
// settings.json. A test checks they are the same text.
const usageHookScript = `#!/bin/sh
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
`

const usageSettingsSnippet = `{
  "env": { "MERGEPACE_URL": "https://mergepace.example.com" },
  "hooks": {
    "Stop": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-usage.sh\"", "timeout": 15 } ] }
    ],
    "SessionEnd": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-usage.sh\"", "timeout": 20 } ] }
    ],
    "PreToolUse": [
      {
        "matcher": "mcp__.*__(next_task|claim_task|renew_claim|release_claim|can_merge|approve_pr)",
        "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/.claude/hooks/mergepace-usage.sh\"", "timeout": 15 } ]
      }
    ]
  }
}
`

// usageRunsShown is how far back the row looks for the runs Mergepace
// started: the 7 days the coverage reads.
const usageRunsShown = usage.CoverageDays * 24 * time.Hour

// usageFacts reads what the stored reports say about repo's runs of the
// last 7 days, for the Setup row: the coverage (the same count every screen
// shows, repoCoverage), which runs sent snapshots and whether the newest
// run reported. ok is false when they can't be read (no database, or a read
// failed): the row stays as the checker has it. It reads stored data only:
// no code-host call.
func (s *Server) usageFacts(ctx context.Context, repo string) (u setupcheck.UsageFacts, ok bool) {
	rd, isReader := s.Usage.(teamUsageReader)
	if !isReader || s.Launch.Store == nil {
		return u, false
	}
	cover, ok := s.repoCoverage(ctx, s.orgUsageReader(), repo)
	if !ok {
		return u, false
	}
	now := s.Now()
	from := now.Add(-usageRunsShown)
	byStart, starts, err := s.usageSeenCached(ctx, rd, repo, now)
	if err != nil {
		s.Log.Warn("setup: reading the starts and usage reports for the usage row", "repo", repo, "err", err)
		return u, false
	}
	// starts are newest first (usageSeenCached). Only starts a launcher
	// accepted whose run called in count: a run that never started isn't
	// an agent that didn't report. A run that may still be going and
	// hasn't reported yet isn't counted either: its report may be on its
	// way. They are read only here: the same list serves the next calls.
	for _, st := range starts {
		c := byStart[strings.ToLower(st.ID)]
		if st.Result != launcher.ResultSent || st.CalledIn.IsZero() || (!c.any && now.Sub(st.At) < usage.RunLimit) {
			continue
		}
		if u.Last == nil {
			u.Last = &setupcheck.LastRun{Reported: c.any, Ago: now.Sub(st.At)}
		}
		if c.snapshot {
			u.Snapped++
		}
	}
	u.Read = true
	u.Cover = cover
	// With the usage hook already on the default branch, runs from before
	// the first report couldn't report: count from there (#3762).
	u.Hook = s.usageHookOnMain(ctx, repo)
	if first := firstReported(starts, func(id string) bool { return byStart[id].any }); u.Hook && !first.IsZero() && first.After(from.Add(usage.RunLimit)) {
		u.Since = first
		u.Cover, u.Snapped = usage.Coverage{}, 0
		for _, st := range starts {
			c := byStart[strings.ToLower(st.ID)]
			if st.At.Before(first) || st.Result != launcher.ResultSent || st.CalledIn.IsZero() || (!c.any && now.Sub(st.At) < usage.RunLimit) {
				continue
			}
			if c.any {
				u.Cover.Ran++
			} else {
				u.Cover.Unknown++
			}
			if c.snapshot {
				u.Snapped++
			}
		}
	}
	// A usage budget at this repository or above it. When the settings
	// can't be read the row is as strict as it can be: a budget is set.
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	u.Budget = err != nil || (lv != nil && len(lv.eff.Budgets()) > 0)
	return u, true
}

// usageSeen is what a run's stored reports say for the usage row: it
// reported, and whether one of its reports was a snapshot.
type usageSeen struct{ any, snapshot bool }

// usageStartsReader counts the reports per start in the database
// (store.DB.UsageStartsSeen), so the usage row reads one row per run
// rather than every report.
type usageStartsReader interface {
	UsageStartsSeen(ctx context.Context, repo string, from, to time.Time) ([]store.UsageStartSeen, error)
}

// usageSeenOf is what repo's reports received from from to to say about
// each run, by lower case start ID. Counted in the database when rd can;
// otherwise from the reports themselves, the same way.
func usageSeenOf(ctx context.Context, rd teamUsageReader, repo string, from, to time.Time) (map[string]usageSeen, error) {
	byStart := map[string]usageSeen{}
	if sr, ok := rd.(usageStartsReader); ok {
		list, err := sr.UsageStartsSeen(ctx, repo, from, to)
		if err != nil {
			return nil, err
		}
		for _, r := range list {
			if id := strings.ToLower(strings.TrimSpace(r.StartID)); id != "" {
				c := byStart[id]
				c.any, c.snapshot = true, c.snapshot || r.Snapshot
				byStart[id] = c
			}
		}
		return byStart, nil
	}
	reports, err := rd.UsageReports(ctx, repo, from, to)
	if err != nil {
		return nil, err
	}
	for _, r := range reports {
		if id := strings.ToLower(strings.TrimSpace(r.StartID)); id != "" {
			c := byStart[id]
			c.any, c.snapshot = true, c.snapshot || r.Kind == "snapshot"
			byStart[id] = c
		}
	}
	return byStart, nil
}

// usageSeenFor is how long usageFacts keeps what a repository's reports of
// the last 7 days say; usageSeenMax how many repositories are kept. A new
// report stored on this copy drops its repository's entry at once
// (forgetUsageSeen); one stored by another copy shows within usageSeenFor.
const (
	usageSeenFor = time.Minute
	usageSeenMax = 1000
)

// usageSeenCache keeps usageFacts' read of the reports per repository, so
// the pages that show the usage row (Setup, Agents, Team, the rules) don't
// each count the week's reports again.
type usageSeenCache struct {
	mu sync.Mutex // guards making m
	m  *listcache.LRU[string, usageSeenRead]
}

// lru is the cache, made on first use so a zero cache works. When full,
// the organization with the most reads gives up its least recently used.
func (c *usageSeenCache) lru() *listcache.LRU[string, usageSeenRead] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = listcache.NewLRU[string, usageSeenRead](usageSeenMax, usageSeenMax, ownerOf)
	}
	return c.m
}

type usageSeenRead struct {
	seen map[string]usageSeen
	// starts are the repository's starts of the same 7 days, newest
	// first: read with the reports, so the row reads neither again for
	// usageSeenFor (it was about a tenth of what the server allocated,
	// heap profile 23 Nov 2026). Read only, never changed.
	starts []launcher.Start
	read   time.Time
}

func (c *usageSeenCache) get(repo string, now time.Time) (map[string]usageSeen, []launcher.Start, bool) {
	e, ok := c.lru().Get(strings.ToLower(repo))
	if !ok || now.Before(e.read) || now.Sub(e.read) >= usageSeenFor {
		return nil, nil, false
	}
	return e.seen, e.starts, true
}

func (c *usageSeenCache) put(repo string, seen map[string]usageSeen, starts []launcher.Start, now time.Time) {
	c.lru().Put(strings.ToLower(repo), usageSeenRead{seen: seen, starts: starts, read: now})
}

func (c *usageSeenCache) forget(repo string) {
	c.lru().Delete(strings.ToLower(repo))
}

// usageSeenCached is usageSeenOf for the last 7 days to now, with repo's
// starts of those days (newest first), kept for usageSeenFor. A kept read
// is the same answer: the reports it left out at its older start belong
// to runs started before the window, which the row doesn't count, and any
// report since drops it. A start made since can only count once its run
// has reported (which drops it) or is older than usage.RunLimit, far
// longer than usageSeenFor. The starts are shared: callers only read them.
func (s *Server) usageSeenCached(ctx context.Context, rd teamUsageReader, repo string, now time.Time) (map[string]usageSeen, []launcher.Start, error) {
	if seen, starts, ok := s.usageSeen.get(repo, now); ok {
		return seen, starts, nil
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-usageRunsShown))
	if err != nil {
		return nil, nil, err
	}
	slices.SortFunc(starts, func(a, b launcher.Start) int { return b.At.Compare(a.At) })
	seen, err := usageSeenOf(ctx, rd, repo, now.Add(-usageRunsShown), now)
	if err != nil {
		return nil, nil, err
	}
	s.usageSeen.put(repo, seen, starts, now)
	return seen, starts, nil
}

// firstReported is when the oldest run that reported was started; zero
// when none did. The runs counted begin there: the runs before it were
// started before the usage hook was there to report them.
func firstReported(starts []launcher.Start, reported func(id string) bool) time.Time {
	var first time.Time
	for _, st := range starts {
		if st.Result == launcher.ResultSent && !st.CalledIn.IsZero() && reported(strings.ToLower(st.ID)) && (first.IsZero() || st.At.Before(first)) {
			first = st.At
		}
	}
	return first
}

// usageLastReport is the line "Last report: 4 min ago from builder-a, run
// s-7f3c, about 180k tokens." for the newest stored report of repo, or
// when none arrived, which step is missing (usageMissingStep).
func (s *Server) usageLastReport(ctx context.Context, repo, server string) string {
	rd, isReader := s.Usage.(teamUsageReader)
	if !isReader {
		return "Mergepace can't read reports without a database. Ask whoever runs this server to set DATABASE_URL."
	}
	now := s.Now()
	var last store.UsageReport
	found := false
	for _, back := range []time.Duration{24 * time.Hour, 30 * 24 * time.Hour} {
		list, err := rd.UsageReports(ctx, repo, now.Add(-back), now)
		if err != nil {
			s.Log.Warn("setup: reading the last usage report", "repo", repo, "err", err)
			return "Couldn't read the reports just now. Try again in a minute."
		}
		for _, r := range list {
			if !found || r.ReceivedAt.After(last.ReceivedAt) {
				last, found = r, true
			}
		}
		if found {
			break
		}
	}
	if !found {
		return s.usageMissingStep(ctx, repo, server)
	}
	line := "Last report: " + setupcheck.Ago(now.Sub(last.ReceivedAt))
	if a := strings.TrimSpace(last.Agent); a != "" {
		line += " from " + a
	}
	if id := strings.TrimSpace(last.StartID); id != "" {
		line += ", run " + id
	}
	n := usage.Usage(last.Report, usage.WeightsFor(last.Source, s.Config))
	return line + ", " + aboutTokens(n) + " tokens."
}

// aboutTokens says n roughly: "about 180k".
func aboutTokens(n float64) string {
	switch {
	case n < 1000:
		return "about " + strconv.Itoa(int(math.Round(n)))
	case n < 1e6:
		return "about " + strconv.Itoa(int(math.Round(n/1000))) + "k"
	}
	return "about " + strconv.FormatFloat(math.Round(n/1e5)/10, 'f', -1, 64) + "M"
}

// usageCard is the usage row's card: one tab per platform with numbered
// steps, copy buttons for people who may change the setup, and the Test.
type usageCard struct {
	uiMsg
	// Edit: the person may press Test and use the copy buttons.
	Edit bool
	Repo string
	// Test is the line the Test button just showed; empty: not pressed.
	Test string
	// Address says why the steps can't name this server's address; empty
	// when they do.
	Address string
	// Tabs are the platforms; none on the done row (it shows only Test).
	Tabs []usageTab
	// Add is "Add the usage report" for Claude Code (#2993): one press
	// opens a pull request with the hook and the settings, and a person
	// merges it. The Tabs then sit under "Other agents". nil: no button
	// (this server can't open pull requests), the Tabs show as they are.
	Add *usageAdd
	// HandOpen shows the Tabs open: the button just couldn't open the
	// change, and the row's Error says why.
	HandOpen bool
	// NoTest: the card has no Test (the saved work card).
	NoTest bool
}

// usageAdd is the usage card's one button.
type usageAdd struct {
	// Action is where the button posts.
	Action string
	// Line is the one line under the button: how the report gets to
	// Mergepace (option B through the connector, or option A directly).
	Line string
	// Opened is the pull request the button just opened or updated.
	Opened *changeOpened
	// Primary: it is the page's one filled button (no other card's is).
	Primary bool
	// Saves: it is "Save work as it goes", not "Add the usage report".
	Saves bool
}

// Button is the button's text.
func (a *usageAdd) Button() string {
	if a.Saves {
		return "Save work as it goes"
	}
	return "Add the usage report"
}

// OpenedNotice says what the press did.
func (a *usageAdd) OpenedNotice() *uiNotice {
	if a.Saves {
		return a.Opened.Notice("Saving is on, and the script is already on the default branch: agents' work is saved from their next task on.", "Merge it on GitHub: saving is on, and starts with the first run after that.")
	}
	return a.Opened.Notice("The usage hook is already on the default branch. Run an agent: its report shows here.", "Merge it on GitHub: this row turns done when the next run reports.")
}

type usageTab struct {
	Title string
	// Steps are the numbered steps, escaped (usageStep) but for the link
	// of the "Other agents" step.
	Steps []template.HTML
	// Snippets are text to copy, shown only when the person may edit.
	Snippets []usageSnippet
}

type usageSnippet struct {
	ID, Label, Text string
}

// usageExampleURL is the address in docs/agents/claude-code/settings.json;
// the Setup page copies the snippet with this server's address instead.
const usageExampleURL = "https://mergepace.example.com"

// usageSettingsFor is the settings snippet with env set for option A
// (MERGEPACE_URL is server) or, with agent, for option B.
func usageSettingsFor(server string, agent bool) string {
	env := `"MERGEPACE_URL": "` + server + `"`
	if agent {
		env = `"MERGEPACE_USAGE_MODE": "agent"`
	}
	return strings.Replace(usageSettingsSnippet, `"MERGEPACE_URL": "`+usageExampleURL+`"`, env, 1)
}

// usageServer is the address the usage steps name: this server's public
// address when it is set, otherwise the one the page was served on. Like
// the install script it takes only a plain address, and plain http only
// for this computer, as the hook sends an access key there.
func (s *Server) usageServer(r *http.Request) (string, error) {
	server := s.publicBase()
	if server == "" {
		scheme := "http"
		if s.requestHTTPS(r) {
			scheme = "https"
		}
		server = scheme + "://" + r.Host
	}
	server = strings.TrimRight(server, "/")
	u, err := url.Parse(server)
	if err != nil || !safeServer.MatchString(server) || (u.Scheme != "https" && !localHost(u.Host)) {
		return "", errors.New("These steps can't name this server's address, as it isn't a plain https address. Whoever runs the server sets MERGEPACE_PUBLIC_URL to it. Until then, put this server's address in place of " + usageExampleURL + " in what you copy.")
	}
	return server, nil
}

// usageStep is a step's plain text, escaped for the page.
func usageStep(text string) template.HTML {
	return template.HTML(template.HTMLEscapeString(text))
}

// usageGuideHelp is the in-app guide's list of the report_usage tool and
// POST /api/v1/usage, for servers whose docs aren't published elsewhere.
const usageGuideHelp = "/docs/reference/agent-tools-and-api#usage-and-pausing"

// usageDocsURL is where the "Other agents" step links to: the usage docs'
// "Ways in" section under MERGEPACE_DOCS_URL when it is set (a plain http
// or https address), otherwise the in-app guide's list of the same ways
// in (#1881: the project's own docs are private for the beta).
func (s *Server) usageDocsURL() string {
	base := s.docsOutside()
	if u, err := url.Parse(base); err == nil && base != "" && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" {
		return base + "/usage.md#ways-in"
	}
	return usageGuideHelp
}

// usageTabs are the platforms' steps (docs/usage.md says the same), naming
// server, this Mergepace's address ("" when it isn't known), and linking
// the "Other agents" step to docs (usageDocsURL).
func usageTabs(server, repo, docs string) []usageTab {
	host, addr := "this server's address", usageExampleURL
	if server != "" {
		host, addr = server, server
		if u, err := url.Parse(server); err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
	}
	return []usageTab{
		{Title: "Claude Code, option A: send directly", Steps: []template.HTML{
			usageStep("Set the environment's network access to Custom and add " + host + " to its allowed domains."),
			usageStep("Make an access key for this repository (Agents › Access keys) and add it as a network secret for " + host + ". The session never sees it."),
			usageStep("Copy the hook into .claude/hooks/mergepace-usage.sh in your repository."),
			usageStep("Merge the settings snippet into .claude/settings.json, then commit both files. The snippet already holds this server's address."),
		}, Snippets: []usageSnippet{
			{"copy-usage-hook", "the hook", usageHookScript},
			{"copy-usage-settings", "the snippet", usageSettingsFor(addr, false)},
		}},
		{Title: "Claude Code, option B: no network change", Steps: []template.HTML{
			usageStep("Copy the hook into .claude/hooks/mergepace-usage.sh in your repository."),
			usageStep("Merge this settings snippet into .claude/settings.json, then commit both files. The agent then sends one report at the end of its run."),
		}, Snippets: []usageSnippet{
			{"copy-usage-hook-b", "the hook", usageHookScript},
			{"copy-usage-settings-b", "the snippet", usageSettingsFor(addr, true)},
		}},
		{Title: "mergepace work", Steps: []template.HTML{
			usageStep("Nothing to set up: for claude and codex, mergepace work reports by itself."),
		}},
		{Title: "Codex", Steps: []template.HTML{
			usageStep("Run Codex with --json and keep its output."),
			usageStep("Send it through the filter, with the start ID of the run and an access key for this repository in MERGEPACE_TOKEN."),
		}, Snippets: []usageSnippet{
			{"copy-usage-codex", "the filter", "codex exec --json \"<task>\" | tee events.jsonl\nMERGEPACE_URL=" + addr + " mergepace usage codex --repo " + repo + " --start <start ID> < events.jsonl"},
		}},
		{Title: "Other agents", Steps: []template.HTML{
			"Other agents: send usage with <code>POST /api/v1/usage</code> or the <code>report_usage</code> tool (see <a href=\"" +
				template.HTML(template.HTMLEscapeString(docs)) + "\">the usage docs</a>).",
		}},
	}
}

// Where the Claude Code steps put the hook and its settings.
const (
	usageHookPath     = ".claude/hooks/mergepace-usage.sh"
	usageSettingsPath = ".claude/settings.json"
)

// usageMissingStep says, when no report arrived, which Claude Code step is
// missing: it reads the hook and the settings on repo's default branch
// (through the code host's adapter). server is this Mergepace's address
// ("" when the steps can't name it). When the files can't be read it says
// to check each step.
func (s *Server) usageMissingStep(ctx context.Context, repo, server string) string {
	const none = "No report yet. "
	generic := none + "Check each step below, run an agent, then press Test again."
	owner, name, ok := strings.Cut(repo, "/")
	if s.RepoFiles == nil || !ok {
		return generic
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	branch, head, err := s.RepoFiles.DefaultHead(ctx, owner, name)
	if err != nil {
		s.Log.Warn("setup: reading the default branch for the usage Test", "repo", repo, "err", err)
		return generic
	}
	_, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, usageHookPath)
	if err != nil {
		s.Log.Warn("setup: reading the usage hook for the usage Test", "repo", repo, "err", err)
		return generic
	}
	if !found {
		return none + "The hook isn't on " + branch + " yet: copy it into " + usageHookPath + ", merge the settings snippet into " + usageSettingsPath + ", and commit both files."
	}
	body, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, usageSettingsPath)
	if err != nil {
		s.Log.Warn("setup: reading the Claude Code settings for the usage Test", "repo", repo, "err", err)
		return generic
	}
	if !found || !strings.Contains(string(body), "mergepace-usage.sh") {
		return none + "The hook is on " + branch + ", but " + usageSettingsPath + " doesn't run it: merge the settings snippet into it and commit it."
	}
	var set struct {
		Env map[string]any `json:"env"`
	}
	if err := json.Unmarshal(body, &set); err != nil {
		return none + usageSettingsPath + " on " + branch + " isn't valid JSON, so Claude Code ignores it: merge the settings snippet into it again and commit it."
	}
	if mode, _ := set.Env["MERGEPACE_USAGE_MODE"].(string); mode == "agent" {
		return none + "The hook is set up for option B on " + branch + ": the agent is asked to send the report when it stops. Run an agent until it ends, then press Test again."
	}
	at, _ := set.Env["MERGEPACE_URL"].(string)
	at = strings.TrimRight(strings.TrimSpace(at), "/")
	switch {
	case at == "":
		return none + usageSettingsPath + " on " + branch + " doesn't set MERGEPACE_URL, so the hook doesn't know where to send. Merge the settings snippet into it again (it sets it) and commit it, or set MERGEPACE_URL in the environment's variables."
	case server != "" && !strings.EqualFold(at, server):
		return none + usageSettingsPath + " on " + branch + " sends to " + at + ", not to this server. Merge the settings snippet into it again (it holds " + server + ") and commit it."
	}
	host := "this server's address"
	if u, err := url.Parse(at); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	return none + "The hook and its settings are on " + branch + ", so the network is likely missing: check " + host + " is in the environment's allowed domains and the access key is a network secret for " + host + ". Then run an agent and press Test again."
}

// withUsageRow gives rows with the usage row read from the stored reports
// now, so the page never shows a count older than the last check. Without
// readable reports the checker's own row stays (unknown without its input).
func (s *Server) withUsageRow(ctx context.Context, repo string, rows []setupcheck.Row) []setupcheck.Row {
	u, ok := s.usageFacts(ctx, repo)
	if !ok {
		return rows
	}
	rows = slices.Clone(rows)
	row := setupcheck.UsageRow(u)
	if since := s.usageMerged.at(repo); row.State == setupcheck.Problem && !since.IsZero() && u.Last != nil && u.Last.Reported {
		// #2993: once the usage report's pull request merged, the runs
		// since it decide, so the row turns done on the next report.
		if done, ok := s.usageDoneSince(ctx, repo, since, u); ok {
			row = done
		}
	}
	for i := range rows {
		if rows[i].Key == setupcheck.KeyUsageReport {
			rows[i] = row
			return rows
		}
	}
	return append(rows, row)
}

// onlyWorkers reports whether every agent repo has is a worker (`mergepace
// work`): it has launchers, all of the worker kind, and every run of the
// last 7 days that called in came from one of them. Workers send their
// usage themselves, so the pasted usage steps (for routines) stay hidden.
// When anything can't be read, or any launcher or run is not a worker,
// it is false: the steps show (fail closed).
func (s *Server) onlyWorkers(ctx context.Context, repo string) bool {
	if s.Launch.Store == nil {
		return false
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil || len(ls) == 0 {
		return false
	}
	workers := map[string]bool{}
	for _, l := range ls {
		if l.Kind != launcher.KindWorker {
			return false
		}
		workers[l.ID] = true
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-usageRunsShown))
	if err != nil {
		return false
	}
	for _, st := range starts {
		if !st.CalledIn.IsZero() && !workers[st.LauncherID] {
			return false
		}
	}
	return true
}

// usageCards gives the usage row its card: the platforms' steps while it is
// a problem, and the Test (for people who may change the setup) always.
func (s *Server) usageCards(r *http.Request, repo string, sd *setupData) {
	card := func(row *setupRow) {
		if row.Key != setupcheck.KeyUsageReport {
			return
		}
		c := &usageCard{Edit: sd.CanEdit, Repo: repo}
		server, err := s.usageServer(r)
		// Workers report by themselves: the pasted steps are for routines.
		if row.State != setupcheck.Done && !s.onlyWorkers(r.Context(), repo) {
			if err != nil {
				c.Address = err.Error()
			}
			c.Tabs = usageTabs(server, repo, s.usageDocsURL())
			if s.Setup != nil && s.changeHostOf() != nil && !s.usageHookOnMain(r.Context(), repo) {
				agent := s.usageViaConnector(r.Context(), repo) || err != nil
				c.Add = &usageAdd{Action: repoPath(repo) + "/setup/" + setupUsageReport, Line: usageAddLine(server, agent)}
			}
		}
		if sd.CanEdit && r.URL.Query().Get("usage-test") == "1" {
			c.Test = s.usageLastReport(r.Context(), repo, server)
		}
		row.Usage = c
	}
	for i := range sd.Todo {
		card(&sd.Todo[i])
	}
	for i := range sd.Done {
		card(&sd.Done[i])
	}
}

// usagePressed puts what "Add the usage report" (or "Save work as it goes")
// just did on its card: the pull request it opened, or (the row's Error says why) the copy
// steps open. Cards are copied, as the page's rows share them.
func usagePressed(sd *setupData, p setupProblem) {
	for _, list := range [][]setupRow{sd.Todo, sd.Done, sd.Optional} {
		for i := range list {
			if list[i].Key != p.Key || list[i].Usage == nil {
				continue
			}
			c := *list[i].Usage
			if c.Add != nil {
				add := *c.Add
				add.Opened = p.Opened
				c.Add = &add
			}
			c.HandOpen = p.Opened == nil && p.Text != ""
			list[i].Usage = &c
		}
	}
}

// usagePrimary makes "Add the usage report" the page's one filled button
// when no other card has one.
func usagePrimary(sd *setupData) {
	for _, list := range [][]setupRow{sd.Todo, sd.Optional, sd.Done} {
		for _, row := range list {
			for _, l := range row.Links {
				if l.Primary {
					return
				}
			}
		}
	}
	for _, list := range [][]setupRow{sd.Todo, sd.Optional, sd.Done} {
		for i := range list {
			if u := list[i].Usage; u != nil && u.Add != nil && u.Add.Opened == nil {
				c, add := *u, *u.Add
				add.Primary = true
				c.Add = &add
				list[i].Usage = &c
				return
			}
		}
	}
}

// usageAddLine is the line under "Add the usage report": with agent
// (option B) the agent sends its report through the connector, so the
// environment needs no change; otherwise (option A) the hook sends it to
// server, which the runs already reach.
func usageAddLine(server string, agent bool) string {
	if agent {
		return "Mergepace opens a pull request with the usage hook for Claude Code. Merge it, and each run sends one report through the connector when it ends: no network change needed."
	}
	host := server
	if u, err := url.Parse(server); err == nil && u.Hostname() != "" {
		host = u.Hostname()
	}
	return "Mergepace opens a pull request with the usage hook for Claude Code. Merge it, and each run sends its report to " + host + ", which your runs already reach with an access key. Keep " + host + " in the environment's allowed domains."
}

// usageMergedFor is how long a read of when the usage report's pull
// request merged is kept; usageMergedMax how many repositories are kept.
const (
	usageMergedFor = 10 * time.Minute
	usageMergedMax = 2000
)

// usageMergedCache keeps, per repository, when its usage report's pull
// request (mergepace/usage-report) last merged, as the Setup page last
// read it from the code host: the tab's count and the Setup page's own
// rows read it from here, so they make no call to the code host.
type usageMergedCache struct {
	mu   sync.Mutex // guards making m and hook, and reading
	m    *listcache.LRU[string, usageMergedRead]
	hook *listcache.LRU[string, usageHookRead]
	// reading is the repositories whose hook is being read behind a page.
	reading map[string]bool
}

// reads and hooks are the caches, made on first use so a zero cache
// works. When full, the organization with the most reads gives up its
// least recently used, never another organization's.
func (c *usageMergedCache) reads() *listcache.LRU[string, usageMergedRead] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = listcache.NewLRU[string, usageMergedRead](usageMergedMax, usageMergedMax, ownerOf)
	}
	return c.m
}

func (c *usageMergedCache) hooks() *listcache.LRU[string, usageHookRead] {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hook == nil {
		c.hook = listcache.NewLRU[string, usageHookRead](usageMergedMax, usageMergedMax, ownerOf)
	}
	return c.hook
}

// usageHookRead is whether the usage hook was on repo's default branch
// when it was last read.
type usageHookRead struct {
	on   bool
	read time.Time
}

// hookOn is what was last read of whether repo has the usage hook, and
// whether it was read at all and is fresh (in the last usageMergedFor).
func (c *usageMergedCache) hookOn(repo string, now time.Time) (on, known, fresh bool) {
	e, ok := c.hooks().Get(strings.ToLower(repo))
	return e.on, ok, ok && now.Sub(e.read) < usageMergedFor && !now.Before(e.read)
}

// startHook says whether the caller may read repo's hook behind a page: one
// read at a time per repository. endHook ends it.
func (c *usageMergedCache) startHook(repo string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := strings.ToLower(repo)
	if c.reading[k] {
		return false
	}
	if c.reading == nil {
		c.reading = map[string]bool{}
	}
	c.reading[k] = true
	return true
}

func (c *usageMergedCache) endHook(repo string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.reading, strings.ToLower(repo))
}

// putHook keeps what was read for repo.
func (c *usageMergedCache) putHook(repo string, on bool, now time.Time) {
	c.hooks().Put(strings.ToLower(repo), usageHookRead{on: on, read: now})
}

// usageHookOnMain reports whether repo's default branch already has the
// usage hook and runs it from .claude/settings.json: then "Add the usage
// report" isn't offered, and the runs from before the first report (the
// hook wasn't there to report) aren't counted. Kept for usageMergedFor, so
// the page, the checker and the tabs make one read between them. When the
// files can't be read it is false: nothing is assumed installed. A page
// being built (onePageChains) uses the last answer when it is older too, and
// one read behind it brings it up to date: the read is three calls to the
// code host, one after another.
func (s *Server) usageHookOnMain(ctx context.Context, repo string) bool {
	on, known, fresh := s.usageMerged.hookOn(repo, s.Now())
	if fresh {
		return on
	}
	if known && ctx.Value(pageChainsKey{}) != nil {
		if s.usageMerged.startHook(repo) {
			bg := context.WithoutCancel(ctx)
			s.goBackground("usage hook behind the page", func() {
				defer s.usageMerged.endHook(repo)
				readUsageHook(bg, s, repo)
			})
		}
		return on
	}
	return readUsageHook(ctx, s, repo)
}

// readUsageHook reads usageHookOnMain's answer from the code host and keeps
// it; a read that fails keeps nothing.
func readUsageHook(ctx context.Context, s *Server, repo string) bool {
	on, read := readHookOnMain(ctx, s, repo, usageHookPath)
	if read {
		s.usageMerged.putHook(repo, on, s.Now())
	}
	return on
}

// readHookOnMain says whether repo's default branch has the script at path
// and runs it from .claude/settings.json, and whether that could be read.
func readHookOnMain(ctx context.Context, s *Server, repo, path string) (on, read bool) {
	owner, name, ok := strings.Cut(repo, "/")
	if s.RepoFiles == nil || !ok {
		return false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, head, err := s.RepoFiles.DefaultHead(ctx, owner, name)
	if err != nil {
		s.Log.Warn("setup: reading the default branch for its hooks", "repo", repo, "err", err)
		return false, false
	}
	if _, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, path); err != nil {
		s.Log.Warn("setup: reading a hook", "repo", repo, "err", err)
		return false, false
	} else if found {
		body, found, err := s.RepoFiles.ReadFile(ctx, owner, name, head, usageSettingsPath)
		if err != nil {
			s.Log.Warn("setup: reading the Claude Code settings for its hooks", "repo", repo, "err", err)
			return false, false
		}
		on = found && strings.Contains(string(body), path[strings.LastIndexByte(path, '/')+1:])
	}
	return on, true
}

type usageMergedRead struct{ merged, read time.Time }

// at is when repo's usage report merged, zero when not known.
func (c *usageMergedCache) at(repo string) time.Time {
	e, ok := c.reads().Get(strings.ToLower(repo))
	if !ok {
		return time.Time{}
	}
	return e.merged
}

// fresh reports whether repo was read in the last usageMergedFor.
func (c *usageMergedCache) fresh(repo string, now time.Time) bool {
	e, ok := c.reads().Get(strings.ToLower(repo))
	return ok && now.Sub(e.read) < usageMergedFor && !now.Before(e.read)
}

// put keeps what was read for repo.
func (c *usageMergedCache) put(repo string, merged, now time.Time) {
	c.reads().Put(strings.ToLower(repo), usageMergedRead{merged: merged, read: now})
}

// usageMissing reports whether rows' usage row is the problem "runs
// didn't report".
func usageMissing(rows []setupcheck.Row) bool {
	for _, r := range rows {
		if r.Key == setupcheck.KeyUsageReport {
			return r.State == setupcheck.Problem && r.Problem == "usage_missing"
		}
	}
	return false
}

// readUsageMerged reads when repo's usage report pull request merged, for
// the Setup page while its usage row is a problem, at most once every
// usageMergedFor (one list read, answered from the ETag cache when nothing
// changed). A read that fails keeps what was known. It reports whether it
// found a merge it didn't know.
func (s *Server) readUsageMerged(ctx context.Context, repo string) bool {
	now := s.Now()
	if s.usageMerged.fresh(repo, now) {
		return false
	}
	known := s.usageMerged.at(repo)
	lister, ok := s.changeHostOf().(interface {
		LastMergedFrom(ctx context.Context, owner, name, branch string) (time.Time, bool, error)
	})
	owner, name, okRepo := strings.Cut(repo, "/")
	if !ok || !okRepo || s.Setup == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	at, _, err := lister.LastMergedFrom(ctx, owner, name, mergerule.SetupBranchPrefix+usageChangeName)
	if err != nil {
		s.Log.Warn("setup: reading when the usage report merged", "repo", repo, "err", err)
		return false
	}
	s.usageMerged.put(repo, at, now)
	return !at.Equal(known)
}

// usageDoneSince is the usage row as done when the runs Mergepace started
// since the usage report merged reported (at least UsageShare of them, and
// of those a snapshot each once a budget is set, as the row asks of the
// last 7 days). ok is false when they didn't, or can't be read.
func (s *Server) usageDoneSince(ctx context.Context, repo string, since time.Time, u setupcheck.UsageFacts) (setupcheck.Row, bool) {
	rd, isReader := s.Usage.(teamUsageReader)
	if !isReader || s.Launch.Store == nil {
		return setupcheck.Row{}, false
	}
	now := s.Now()
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		return setupcheck.Row{}, false
	}
	byStart, err := usageSeenOf(ctx, rd, repo, since, now)
	if err != nil {
		return setupcheck.Row{}, false
	}
	n, reported, snapped := 0, 0, 0
	for _, st := range starts {
		c := byStart[strings.ToLower(st.ID)]
		// As usageFacts counts: runs that called in, and a run that may
		// still be going counts only once it reported.
		if st.At.Before(since) || st.Result != launcher.ResultSent || st.CalledIn.IsZero() || (!c.any && now.Sub(st.At) < usage.RunLimit) {
			continue
		}
		n++
		if c.any {
			reported++
		}
		if c.snapshot {
			snapped++
		}
	}
	if n == 0 || reported*100 < n*setupcheck.UsageShare || (u.Budget && snapped*100 < n*setupcheck.UsageShare) {
		return setupcheck.Row{}, false
	}
	done := setupcheck.UsageRow(setupcheck.UsageFacts{Read: true, Cover: usage.Coverage{Ran: 1}, Last: u.Last})
	if done.State != setupcheck.Done {
		return setupcheck.Row{}, false
	}
	runs := "runs"
	if n == 1 {
		runs = "run"
	}
	done.Detail = fmt.Sprintf("%d of %d %s since the usage report was added reported how much they used. Last run reported: yes (%s).", reported, n, runs, setupcheck.Ago(u.Last.Ago))
	return done, true
}

// usageViaConnector says whether repo's runs call Mergepace through the
// connector (option B: the agent sends the report, no network change),
// rather than at its address with an access key (option A). It is true
// unless runs of the last 7 days called in and none of them through the
// connector: option B needs nothing more from the environment, so it is
// what Mergepace picks when it can't tell.
func (s *Server) usageViaConnector(ctx context.Context, repo string) bool {
	if s.Launch.Store == nil {
		return true
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-usageRunsShown))
	if err != nil {
		return true
	}
	direct := 0
	for _, st := range starts {
		switch {
		case st.CalledIn.IsZero():
		case st.MCPLogin != "":
			return true
		default:
			direct++
		}
	}
	return direct == 0
}

// usageChangeName is the usage report's change: its branch is
// mergepace/usage-report.
const usageChangeName = "usage-report"

// usageReportChange is "Add the usage report"'s pull request: the hook, and the
// settings merged into what .claude/settings.json already holds, for
// option B (agent) or option A (sending to server). It holds no secret:
// option A's access key stays a network secret of the environment.
func usageReportChange(server string, agent bool, who string) repoChange {
	how := "Each run sends one report through Mergepace's connector when it ends, so the environment needs no change."
	if !agent {
		how = "The hook sends each report to " + server + ", which your runs already reach with an access key."
	}
	body := openedPullBody("This adds Mergepace's usage report for Claude Code, so Mergepace knows how much each agent run used (for budgets and the Report).", who, "Add the usage report", "Setup",
		"Merge it to turn the usage report on.",
		"`"+usageHookPath+"`: the hook. It reads token numbers from the run's transcript and sends numbers only, never message text.",
		"`"+usageSettingsPath+"`: runs the hook. Everything already in the file stays; the hook is added once.",
		how)
	return repoChange{
		Name:  usageChangeName,
		Title: "Add Mergepace's usage report for Claude Code",
		Body:  body,
		Files: []changeFile{
			{Path: usageHookPath, Edit: fileContent(usageHookScript)},
			{Path: usageSettingsPath, Edit: func(old []byte, found bool) ([]byte, error) {
				return mergeUsageSettings(old, found, server, agent)
			}},
		},
	}
}

// addUsageReport is "Add the usage report": it opens (or updates) the
// usage report's pull request in repo, for option B when its runs call in
// through the connector or this server's address can't be named.
func (s *Server) addUsageReport(r *http.Request, repo, who string) (changeOpened, error) {
	server, err := s.usageServer(r)
	agent := err != nil || s.usageViaConnector(r.Context(), repo)
	return s.openRepoChange(r.Context(), repo, usageReportChange(server, agent, who), who)
}

// usageEvents are the Claude Code events the hook runs on, as the settings
// snippet lists them.
var usageEvents = []string{"Stop", "SessionEnd", "PreToolUse"}

// mergeUsageSettings is .claude/settings.json with the usage report added:
// every key and hook already there kept, the hook added once to each event
// (an event that already runs mergepace-usage.sh is left as it is), and
// env set for option B (agent) or option A (MERGEPACE_URL is server). With
// no file (or an empty one) it is the settings snippet. A file that isn't
// a JSON object of the shape Claude Code reads is a changeStop: Mergepace
// doesn't guess, and the person merges the snippet by hand. When nothing
// needs adding it gives old back unchanged. What it adds goes after what
// is there, in the file's own key order and indent (#3588).
func mergeUsageSettings(old []byte, found bool, server string, agent bool) ([]byte, error) {
	add := hookSettings{file: usageHookPath, snippet: usageSettingsFor(server, agent), events: usageEvents, env: [2]string{"MERGEPACE_USAGE_MODE", "agent"}}
	if !agent {
		add.env = [2]string{"MERGEPACE_URL", server}
	}
	return add.mergeInto(old, found)
}

// hookSettings is a hook script Mergepace adds to .claude/settings.json.
type hookSettings struct {
	// file is the script's path in the repository, and snippet the settings
	// that run it: the whole file where there was none.
	file, snippet string
	// events are the events in snippet, in order.
	events []string
	// env is the one variable it needs; an empty name: none.
	env [2]string
}

// name is the script's file name: a hook that runs it is ours.
func (h hookSettings) name() string { return h.file[strings.LastIndexByte(h.file, '/')+1:] }

// mergeInto is old with h added, as mergeUsageSettings says.
func (h hookSettings) mergeInto(old []byte, found bool) ([]byte, error) {
	if !found || len(bytes.TrimSpace(old)) == 0 {
		return []byte(h.snippet), nil
	}
	invalid := &changeStop{usageSettingsPath + " on the default branch isn't valid JSON, so Mergepace can't add to it. Fix it, or merge the settings snippet into it by hand below."}
	shape := func(what string) error {
		return &changeStop{usageSettingsPath + " on the default branch has " + what + " in a form Claude Code doesn't read, so Mergepace can't add to it. Merge the settings snippet into it by hand below."}
	}
	set, err := decodeObject(old)
	if err != nil {
		return nil, invalid
	}
	orig, _ := decodeObject(old) // untouched, for the splice below
	before, err := canonicalJSON(set)
	if err != nil {
		return nil, invalid
	}
	if h.env[0] != "" {
		env, ok := objectAt(set, "env")
		if !ok {
			return nil, shape(`"env"`)
		}
		env[h.env[0]] = h.env[1]
		if h.env[0] == "MERGEPACE_URL" && env["MERGEPACE_USAGE_MODE"] == "agent" {
			delete(env, "MERGEPACE_USAGE_MODE")
		}
	}
	hooks, ok := objectAt(set, "hooks")
	if !ok {
		return nil, shape(`"hooks"`)
	}
	ours, err := decodeObject([]byte(h.snippet))
	if err != nil {
		return nil, err
	}
	ourHooks, _ := objectAt(ours, "hooks")
	for _, event := range h.events {
		groups, isList := hooks[event].([]any)
		if hooks[event] != nil && !isList {
			return nil, shape(`"hooks"`)
		}
		if runsHook(groups, h.name()) {
			continue
		}
		hooks[event] = append(groups, ourHooks[event].([]any)...)
	}
	after, err := canonicalJSON(set)
	if err != nil {
		return nil, invalid
	}
	if bytes.Equal(before, after) {
		return old, nil
	}
	// Best: the file's own text with only ours inserted (#4554): its
	// spacing, blank lines and one-line lists stay as they are.
	if spliced, ok := spliceHookSettings(old, orig, ourHooks, h); ok {
		return spliced, nil
	}
	// Otherwise written back in the file's own key order and indent, ours
	// after what's there, so the diff still shows little more than what was
	// added.
	var b bytes.Buffer
	if err := writeOrdered(&b, set, jsonOrderOf(old), jsonIndentOf(old), ""); err != nil {
		return nil, invalid
	}
	b.WriteByte('\n')
	return withLineEnding(old, b.Bytes()), nil
}

// ---- "Saved work" (docs/design/resume/README.md, section 1; #1478) --------

// keySaveWork is the Setup step that turns saving agents' work on: the
// setting save_work, and the script that saves with its hooks on the default
// branch.
const keySaveWork = "save_work"

// saveHookPath is where the script goes, and saveChangeName its change: the
// branch is mergepace/save-work.
const (
	saveHookPath   = ".claude/hooks/mergepace-save.sh"
	saveChangeName = "save-work"
)

// saveEvents are the Claude Code events the script runs on, as
// docs/saved-work.md lists them.
var saveEvents = []string{"PostToolUse", "Stop", "StopFailure", "SessionEnd"}

// saveSettings is the script in .claude/settings.json (docs/saved-work.md,
// "With Claude Code": a test checks they are the same text).
func saveSettings() hookSettings {
	var b strings.Builder
	b.WriteString("{\n  \"hooks\": {\n")
	for i, event := range saveEvents {
		if i > 0 {
			b.WriteString(",\n")
		}
		b.WriteString(`    "` + event + `": [
      { "hooks": [ { "type": "command", "command": "sh \"$CLAUDE_PROJECT_DIR/` + saveHookPath + `\"", "timeout": 10 } ] }
    ]`)
	}
	b.WriteString("\n  }\n}\n")
	return hookSettings{file: saveHookPath, snippet: b.String(), events: saveEvents}
}

// canSaveWork says whether this server can save repo's work at all: it can
// delete the saved branches later (savedWork) and keep the setting.
func (s *Server) canSaveWork(ctx context.Context, repo string) bool {
	return s.BranchPushes != nil && s.revertHost() != nil && sourceElsewhere(s.Router, repo) == nil && s.changeHostOf() != nil && s.RepoFiles != nil && s.levelsOn(ctx)
}

// saveScriptOnMain says whether repo's default branch has the script and runs
// it, and whether that is known. It is read for a page that shows the step
// (read) at most once every usageMergedFor; any other page goes by the last
// answer, so no list of repositories reads the code host for it.
func (s *Server) saveScriptOnMain(ctx context.Context, repo string, read bool) (on, known bool) {
	key := repo + "#" + saveChangeName
	on, known, fresh := s.usageMerged.hookOn(key, s.Now())
	if fresh || !read {
		return on, known
	}
	now, ok := readHookOnMain(ctx, s, repo, saveHookPath)
	if !ok {
		return on, known
	}
	s.usageMerged.putHook(key, now, s.Now())
	return now, true
}

// saveWorkRow is the step's row: done when the script is on the default
// branch and the setting is on, and otherwise it says which part is missing.
// ok is false where work can't be saved. What can't be read is unknown, never
// done.
func (s *Server) saveWorkRow(ctx context.Context, repo string, read bool) (row setupcheck.Row, ok bool) {
	if !s.canSaveWork(ctx, repo) {
		return row, false
	}
	row = setupcheck.Row{Key: keySaveWork, State: setupcheck.Problem}
	script, known := s.saveScriptOnMain(ctx, repo, read)
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if !known || err != nil || lv == nil {
		row.State, row.Detail = setupcheck.Unknown, "Couldn't check whether agents' work is saved."
		row.Hint = "Mergepace tries again when you open this page."
		return row, true
	}
	switch on := levels.SaveWorkOn(lv.eff, s.Config); {
	case on && script:
		row.State, row.Title = setupcheck.Done, "Agents' work is saved as it goes"
		row.Detail = "A run that stops early loses about 5 minutes of work at most: the next agent goes on from the last save."
	case on:
		row.Problem = "save_script_missing"
		row.Detail = "Saving is on, but the script that saves isn't on the default branch yet, so Claude Code saves nothing."
	case script:
		row.Problem = "save_setting_off"
		row.Detail = "The script that saves is on the default branch, but saving is off, so nothing is saved."
	default:
		row.Problem = "save_off"
		row.Detail = "An agent that runs out of credits or time loses the work it didn't hand in. With saving on, its edits are kept about every 5 minutes and the next agent goes on from them."
	}
	return row, true
}

// saveWorkCard gives the step its one button, with what it does said before
// the press.
func (s *Server) saveWorkCard(ctx context.Context, repo string, sd *setupData) {
	for i := range sd.Todo {
		if row := &sd.Todo[i]; row.Key == keySaveWork && row.State == setupcheck.Problem {
			row.Usage = &usageCard{Edit: sd.CanEdit, Repo: repo, NoTest: true,
				Add: &usageAdd{Action: repoPath(repo) + "/setup/" + setupSaveWork, Line: s.saveWorkLine(ctx, repo), Saves: true}}
		}
	}
}

// saveWorkLine says what the press does and who can read what is saved: a
// repository that isn't known to be private counts as public.
func (s *Server) saveWorkLine(ctx context.Context, repo string) string {
	who := "This repository is public, so anyone can read them there"
	if s.RepoPublic == nil {
		who = "On a public repository anyone can read them there"
	} else if public, err := s.RepoPublic(ctx, repo); err != nil {
		who = "On a public repository anyone can read them there"
	} else if !public {
		who = "Only people who can read this repository see them"
	}
	return "Mergepace turns saving on and opens a pull request with a small script for Claude Code. Merge it, and agents push their unfinished edits to side branches of this repository. " + who + ". Mergepace deletes them when the task is done, or after 7 days."
}

// saveWorkChange is the step's pull request: the script, and its hooks merged
// into what .claude/settings.json already holds.
func saveWorkChange(who string) repoChange {
	return repoChange{
		Name:  saveChangeName,
		Title: "Save agents' work as they go",
		Body: openedPullBody("This adds the script that saves an agent's unfinished work, so a run that stops early (out of credits, out of time, a crash) loses a few minutes at most.", who, "Save work as it goes", "Setup",
			"Merge it to start saving. The setting is on already.",
			"`"+saveHookPath+"`: the script. It pushes the edits to a side branch of their own under `mergepace/saved/`, never to the agent's branch, and leaves out files that may hold a secret.",
			"`"+usageSettingsPath+"`: runs the script. Everything already in the file stays; the script is added once.",
			"On a public repository the side branches are public too."),
		Files: []changeFile{
			{Path: saveHookPath, Edit: fileContent(savework.Script)},
			{Path: usageSettingsPath, Edit: saveSettings().mergeInto},
		},
	}
}

// saveWorkPress is "Save work as it goes": it checks that save_work may be
// turned on for repo, opens (or updates) the pull request, then turns it on.
// code is 0 when both are done; text says what stopped it.
func (s *Server) saveWorkPress(r *http.Request, repo, who string) (opened changeOpened, code int, text string) {
	ctx := r.Context()
	if !s.canSaveWork(ctx, repo) {
		return opened, http.StatusConflict, "This server can't save agents' work for this repository. It needs a database and the GitHub App."
	}
	d, _ := levels.Lookup(levels.SaveWork)
	c := &levelCall{db: s.levelsStore()}
	if err := s.loadRepoLevel(ctx, c, repo); err != nil {
		return opened, http.StatusServiceUnavailable, "Nothing was changed: " + levelReadFailedText
	}
	var ck *checkedChange
	if lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo)); err != nil || lv == nil || !levels.SaveWorkOn(lv.eff, s.Config) {
		var p *levelProblem
		if ck, p = s.checkLevelChange(ctx, c, d, store.Change{Setting: d.Setting, Op: store.SetValue, Value: config.SaveWorkOn, Version: c.own.Version(d.Setting)}); p != nil {
			return opened, p.code, "Nothing was changed: " + p.detail
		}
	}
	opened, err := s.openRepoChange(ctx, repo, saveWorkChange(who), who)
	if err != nil {
		var stop *changeStop
		if !errors.As(err, &stop) {
			s.Log.Warn("setup: adding the script that saves work", "repo", repo, "err", err)
			stop = &changeStop{changeFailed}
		}
		return opened, http.StatusUnprocessableEntity, stop.Error()
	}
	if ck != nil {
		if p, _ := s.commitLevelChange(ctx, r, c, d, ck); p != nil {
			return opened, p.code, "The pull request is open, but saving couldn't be turned on: " + p.detail + " Press the button again."
		}
		s.afterSettings(repo)
		s.Log.Info("settings saved", "repo", repo, "by", who, "setting", string(d.Setting))
	}
	return opened, 0, ""
}
