# Link Git commits to a ticket

[Русский](./ticket-commits.ru.md) · [MCP contract](./integration.md#7-mcp-contract)

Agent and Harness can link commits to a ticket. A link keeps the current ticket status and does not certify a test result. Scrolls reads local Git objects at the project’s `workspace_root`. It does not switch branches or fetch missing objects.

## Read the ticket and add links

Use this object as the `params` of `tools/call`. A ticket with no links returns an empty list even in a project without Git.

```json
{"name":"list_ticket_commits","arguments":{"project":"demo","ticket_id":"APP-001"}}
```

Use the returned `revision` as `expected_revision`. It identifies the ticket file. Select full Git commit IDs from the local output of `git log --format="%H %s"`. Replace the values in angle brackets. For one commit, keep only one array item.

```json
{
  "name": "link_ticket_commits",
  "arguments": {
    "project": "demo",
    "ticket_id": "APP-001",
    "actor": "alex",
    "run_id": "change-1",
    "expected_revision": "<ticket-revision>",
    "commits": [
      {"commit_id": "<full-id-A>"},
      {"commit_id": "<full-id-B>"}
    ]
  }
}
```

Each ID must identify a local `commit` object by its full SHA-1 or SHA-256. Scrolls rejects `HEAD`, short IDs, tags and unknown objects. If a check fails, the server saves none of the links. Add `"dry_run": true` for a preview. On `CONFLICT`, read the ticket again. A retry with the current revision keeps the original link details. The same commit can belong to several tickets.

## Check the changes

Call `list_ticket_commits` again. Each item in `commits[]` has a `commit_id`, `actor`, `run_id` and link time `linked_at`. Its `git` object contains the committer date `committed_at`, `subject`, changed `paths` and `diff_command`. The ticket has a `closed_at` value only when the audit log records a transition to its current `done` or `canceled` status.

To read the patch, run `git.diff_command` at the repository root with a Git version that supports `--no-lazy-fetch`. It compares a commit with its first parent and a root commit with the empty tree. A rename gives two paths. The comparison excludes local edits and unrelated commits.

## Keep history after a squash or rebase

To replace A and B with C, put the old IDs in `replaces` when you link C. To replace only one commit, give one old ID. A and B remain in the history. Only active links on this ticket can be replaced.

```json
{
  "name": "link_ticket_commits",
  "arguments": {
    "project": "demo",
    "ticket_id": "APP-001",
    "actor": "alex",
    "run_id": "squash-1",
    "expected_revision": "<new-ticket-revision>",
    "commits": [
      {"commit_id": "<full-id-C>", "replaces": ["<full-id-A>", "<full-id-B>"]}
    ]
  }
}
```

If Git, the directory or an object is unavailable, the entry includes an `error` with the reason in `details.reason`. Use the list of changes only if the entry has no error. Git reads have a time limit of 15 seconds per request and an output limit of 8 MiB per command. The ticket file keeps the links.

## Record a test run

Agent and Harness can report a run. At test time, save the full output of `git rev-parse HEAD` and check `git status --porcelain`. Use `worktree: "dirty"` if local changes were present. Scrolls records what the caller reports. It never runs the command in `scope` or infers the tested revision from the current checkout.

In this example B follows A. Both commits belong to the ticket. The tests ran on B and covered both changes.

```json
{
  "name": "record_ticket_verification",
  "arguments": {
    "project": "demo",
    "ticket_id": "APP-001",
    "actor": "alex",
    "run_id": "tests-2",
    "expected_revision": "<ticket-revision>",
    "tested_commit": "<full-id-B>",
    "covered_commits": ["<full-id-A>", "<full-id-B>"],
    "scope": "go test ./...",
    "worktree": "clean",
    "outcome": "passed"
  }
}
```

Use `scope` for the command or test suite. Choose `passed` for success over the entire stated scope, `failed` for a failure, `partial` for an incomplete run or `skipped` for a skipped run. Each ID in `covered_commits` must appear once, belong to the ticket and equal or be an ancestor of `tested_commit`. The local repository must contain the objects and enough history to confirm this. Report only the changes actually covered.

For evidence, first use `collect_ticket_artifacts`. Add the returned `artifact_id` and use the updated ticket revision. Use `dry_run: true` to preview. The server saves the report in the ticket with `recorded_at`, `actor` and `run_id` and appends a Worklog entry in the same write. A report does not change the ticket status or its review requirements.

## Find tickets that need verification

```json
{"name":"list_entities","arguments":{"project":"demo","needs_verification":true,"limit":25}}
```

The filter applies before pagination. It excludes tickets without commits. For a ticket with links, read `verification` and the history `verifications[]` in `list_ticket_commits` or in the card’s parsed `frontmatter_json`. The card shows each commit and its latest reported result. `verification.commits[].active` excludes replaced links from the current set. `last_run` for each commit and `verification.current_run` are zero-based indices into the history. An absent index means there is no matching report.

The last report for the exact active set determines `verification.state`. Only `passed` on a clean checkout removes the ticket from the queue. A run with local edits shows `dirty` and retains its outcome in the history. `no_record` means no report is available. Tests might still have run. `stale` means no report covers the current set exactly.

After a clean pass on A, linking B puts the ticket back in the queue. A later report for A stays in the history and cannot override a failure on A and B. Separate passes for A and B do not prove that they work together. After replacing A and B with C, report a new run covering C. An attachment, a Worklog note or a status such as `review` or `done` cannot substitute for a report.
