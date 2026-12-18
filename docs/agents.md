# BlondieBuilder for AI agents

BlondieBuilder is built so an agent can test and build a game in a couple of calls and get back only what it needs to act on. A person can watch, cancel or take over in the dashboard at any time; everything an agent does appears under its name in **Activity** and on the jobs it starts.

## Why it saves tokens

- **Digests, not logs.** A finished job comes back as one small JSON object: each stage's state, test counts per suite, every failing test with a 3-line message and the file and line in the project where it failed, and, when a step failed for another reason, the compiler errors parsed into file, line, code and message (duplicates collapsed). Engine logs run to megabytes; a digest is kilobytes (measured sizes are in the [README case study](../README.md#spending-fewer-tokens)).
- **One call instead of polling.** `start_build` with `wait: true`, or `wait_for_job`, blocks until the job ends and returns the digest.
- **Logs only on request, in slices.** `get_log` returns error lines, the tail, or lines matching a pattern, optionally for one stage, capped at 400 lines.
- **Saved setups.** `start_build {template: "Release for itch"}` runs a setup a person saved in the dashboard, so the agent doesn't need to restate kinds, targets and credentials.
- **Re-check only what failed.** `rerun_failed_tests` runs just the failed tests on the same commit, without building.

## Connect over MCP

1. Dashboard → **Agents** → name the agent (for example `claude-code`) → **Create key**. The key is shown once.
2. Run the command the page shows. For Claude Code:

   ```
   claude mcp add --transport http blondiebuilder http://127.0.0.1:7420/mcp --header "Authorization: Bearer bbk_..."
   ```

   Other clients take the JSON config the page shows (`type: http`, the URL, and the `Authorization` header).

The endpoint is MCP's streamable HTTP transport, answering with JSON. Keys are stored only as hashes; revoke one on the Agents page and it stops working at once.

### Tools

| Tool | Does |
|---|---|
| `add_project` | Register a game from a Git URL or local folder. Finds the default branch, the project folder and the engine version itself; warns when the Editor isn't installed or builds would need the Unity package (Unity), or when there's no .NET 10 SDK or nothing says where Entro comes from (Entro). In a repository with several projects, `folder` picks one, and its engine with it. Starts nothing |
| `list_projects` | Projects with targets, saved setups, last and running job |
| `start_build` | Run tests and/or a build; `template`, `ref`, `kind`, `targets`, `tests`, `build`, `suites`, `filter`, `auto_publish`, `note`; `wait: true` returns the finished digest |
| `wait_for_job` | Block until a job ends (default 600 s, max 3600 s), then return its digest |
| `get_job` | A job's digest now |
| `get_log` | `mode`: `errors` (default), `tail` or `search` with `pattern`; `stage`; `lines` |
| `rerun_failed_tests` | Only the failed tests, same commit, no build; `wait` |
| `cancel_job` | Cancel; the engine process tree is killed |
| `list_builds` | Kept builds with paths and play links |
| `list_templates` | The build default and templates |
| `test_history` | One test's recent results, to tell flaky from broken |
| `publish_build` | Ask a person to publish a build (`build_id`, `destination` from `list_builds`); returns an approval request |
| `delete_build` | Ask a person to delete a kept build |
| `request_approval` | Ask a person for anything else (or to release a project they took control of), with a reason |
| `wait_for_approval` | Block until the person decides; returns the decision, their note and the started job |
| `list_automations` | Saved automations: what they do and when they run next |
| `get_resources` | The PC's free memory and CPU load, and each running job's processes with their memory and CPU. Check it before starting another build on a busy PC |
| `run_automation` | Run one now (`name` or id), e.g. a maintenance script; `wait`. Skipped while its last job still runs |

`project` takes a name (any case) or id; `job` defaults to the newest. Errors come back as tool errors that name the valid choices ("no project "x"; projects: Game, Tools").

Unset `start_build` options come from the template, else the project's **build default**, else its settings.

## Human takeover

- **Take control.** On a project's page, **✋ Take control** makes agents read-only there: status, results and logs still work, but `start_build`, `cancel_job` and the other tools that change something are refused with a message saying a person has taken over. "Stop agent jobs" (on by default) also cancels jobs agents queued or started. **Release control** hands it back. `list_projects` shows `lockedBy` so agents can tell.
- **Approvals.** Agents never publish or delete on their own. `publish_build`, `delete_build` and `request_approval` file a request in the dashboard's **Approvals** inbox (with a badge in the sidebar and a Discord message); nothing happens until a person approves or rejects it, and an optional note goes back to the agent. An approved publish starts the upload job right away; `wait_for_approval` returns its job number.
- **Activity** shows every action with who did it, and filters to people or agents.

The dashboard's decision buttons accept only real browser form posts, so an agent that follows its tools cannot approve its own requests. This is a guard rail, not a security boundary: any program running as you on this PC could, with effort, act as you.

## Automations

The **Automations** page holds builds and script tasks that run by themselves:

- **When:** on a schedule (a time of day, every day or on chosen weekdays), every N hours, on each new commit to the project's branch (it checks with `git ls-remote` every few minutes; the first check only remembers the current commit), or manual only.
- **Does:** a build setup (the project's settings, its build default, or a saved template), or a **script task**: your own command, run in a fresh checkout of the project or a scratch folder, with only the credentials you pick. Recurring chores belong here, so a person or an agent runs them with one click or one `run_automation` call instead of redoing them by hand.
- An automation never starts while its previous job is still queued or running. Runs show as `automation:<name>` in history and Activity. Script tasks run in their own queue lane, so they never wait behind a build.

## Command line

Agents with a shell but no MCP use the same operations from the command line. It talks to the running service with this PC's command-line key (made automatically in the data folder), so there is nothing to set up:

```
blondiebuilder projects
blondiebuilder add "My Game" https://github.com/me/my-game.git
blondiebuilder build "My Game" --wait
blondiebuilder build "My Game" --template "Release for itch" --wait
blondiebuilder build "My Game" --kind compile --no-tests --wait
blondiebuilder log "My Game" --grep NullReference --stage "Test: PlayMode"
blondiebuilder rerun-failed "My Game" --wait
blondiebuilder publish "My Game" 42 "itch.io" --reason "release 1.0"
blondiebuilder approval 7 --wait
blondiebuilder help
```

Output is the same compact JSON as the MCP tools (`--pretty` to indent). Exit codes: 0 success, 1 the job failed or was cancelled, 2 usage or connection error, 3 still running when the wait ended. Set `BB_API_KEY` to act as a named agent.

## A typical agent loop

1. `start_build {project, wait: true}`.
2. If `failures` is set: open each `at.file` at `at.line`, fix, commit and push, then go to 1. To check a fix before pushing a full run, `rerun_failed_tests` on the same commit.
3. If `log.errors` is set (compile errors, failed build): fix those files and lines.
4. If `state` is `succeeded`, `builds` lists the outputs; WebGL builds have a `play` link a person can open.
