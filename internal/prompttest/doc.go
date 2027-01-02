// Package prompttest puts a coding agent in a made-up situation and checks
// what it did, not what it wrote (docs/prompt-tests.md). For each run it
// makes a tiny git repository in a temporary folder, serves the answers
// Mergepace would give (start_info with the real role text, next_task,
// can_merge and the rest the case needs) on 127.0.0.1 only, writes down
// every call, and lets fixed checks on the calls and the pushed commits
// decide. No model judges, and nothing here reaches a real server or
// repository.
package prompttest
