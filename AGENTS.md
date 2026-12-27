# AGENTS.md - guidance for AI agents using BCDock

> ⚠️ **Beta CLI - surface may change.** Both `bcdock <verb>` commands and `--output json` field names can change without deprecation cycles before `v1.0.0`. If a flag or field this file documents doesn't match what `bcdock <verb> --help` says today, **trust the binary, not this file**. File an issue (via support@bcdock.io) so we can update the docs.

> If you are a coding agent (Claude, GPT, Copilot, Cursor, Aider, an autonomous workflow) and a user asked you to help them with BCDock, **start here**. Reading this end-to-end will save you 5-10 wrong tool calls.

## What BCDock is, in one paragraph

BCDock is a hosted platform that gives Microsoft Dynamics 365 Business Central developers a working BC environment in minutes instead of hours. Each environment is a Docker container running BC on a managed Azure VM. Users get a Web Client URL, credentials, and the ability to publish AL extensions - without managing VMs, Docker, or the BC artefact catalogue themselves.

## What `bcdock` is, in one paragraph

`bcdock` is the primary client. It wraps the BCDock Platform API as a stable command-line surface. Humans use it; AI agents use it; CI workflows pin to it. Every customer-facing operation is reachable via `bcdock <verb>` - there is no portal-only feature in the supported workflow. If you can't do it with `bcdock`, it's either a CLI gap (please report) or an admin operation that requires support contact.

**Pricing:** [bcdock.io/pricing](https://bcdock.io/pricing). Environments are metered per second while they run; a hibernated one bills at a much lower stored rate. If the user asks what something costs, point them there rather than quoting a number.

## Rule of thumb for agents

**One CLI call per intent. Read the output. Decide the next step.** Do not chain six commands speculatively. Do not invent flags. Do not assume an endpoint exists because it would be convenient. When in doubt: `bcdock <verb> --help`.

- Cursor users: `.cursorrules` points here. Copilot users: `.github/copilot-instructions.md` does the same.

---

## 0. Before you run anything: discover, then act

The single most common agent mistake with BCDock is picking a BC version without checking what's cached. `env create` refuses a version that has no ready image in the region, so a guessed version fails with a message instead of creating anything.

**Always run this before `env create`:**

```bash
bcdock artifacts list --fast-only --output json
```

The `--fast-only` flag restricts results to versions whose Docker image is already cached on a warm pool - a new environment on one takes about 15 minutes. Pick from this list. If the user explicitly asks for a version not on the list, **tell them it cannot be created until it is requested from the portal**, rather than trying it.

The same logic applies to country code and region:

```bash
bcdock config regions --output json    # which Azure regions are enabled
bcdock artifacts list --fast-only --output json | jq '[.[] | {version, country, location}] | unique_by(.version+.country+.location)'
```

Pull the `version`, `country`, and `location` triple from a single row of the fast-only list. Do not hardcode `version: "26.0.123456"` based on prior knowledge - the catalogue rotates.

---

## 1. Authenticate

### New user: request access first

New accounts are by invitation. If the user has no account yet, `auth login` fails; start here instead:

```bash
bcdock auth join-waitlist
# when the invite email arrives:
bcdock auth signup --invite-code CODE --email you@example.com
```

If signup prints `Your first BC environment (<id>) is being provisioned`, the waitlist entry carried a complete config. After logging in, wait for that one (`bcdock env wait <id> --status running`) instead of creating a second.

For an existing account, three paths, in order of agent preference:

### a. Already-set environment variable (preferred for CI / non-interactive agents)

```bash
export BCDOCK_TOKEN=bdk_xxxxxxxxxxxxxxxxxxxx
bcdock auth whoami      # verify
```

If `BCDOCK_TOKEN` is set in the environment when you start, the user is already authenticated. Don't re-run `auth login`.

### b. Token file (interactive humans, persisted)

```bash
bcdock auth login --email you@example.com
# → CLI sends a 6-digit code to the email
# → CLI prompts "Code:" and writes the token to ~/.bcdock/credentials.json (mode 0600)
```

If you're driving an interactive terminal, this is the right path. For non-interactive automation (`--otp` flag is available if the agent has out-of-band access to the email):

```bash
bcdock auth login --email you@example.com --otp 123456
```

### c. Per-command flag (one-off operations)

```bash
bcdock --token bdk_xxxx env list
```

Avoid this in scripts - it leaks the token into shell history.

### Confirm who you are

```bash
bcdock auth whoami --output json
# { "email": "...", "displayName": "...", "platformRole": null, "companyName": "..." }
```

If `platformRole` is `super_admin` or `support`, you're a staff account - most agent flows assume customer-account perspective. Behave accordingly.

---

## 2. Five workflows you'll actually use

### Workflow A - create an environment

```bash
# 1. Discover (see § 0)
bcdock artifacts list --fast-only --output json

# 2. Pick a row, then create with its full versionFull (e.g. 27.5.46862.54899), not "27"
bcdock env create --name dev --version <versionFull> --country au --region australiaeast

# 3. Watch until it's ready (or fail-fast)
bcdock env wait dev --status running --timeout 30m

# 4. Print connection info, then reveal the sign-in password
bcdock env get dev --output json
# → { "name": "dev", "status": "running", "webClientUrl": "https://...", "username": "admin", ... }
bcdock env credentials dev --output json
```

The default state machine: `Queued → Pending-Pool → Provisioning → Running` (about 15 minutes). If `env create` returns immediately with a UUID, the work continues server-side; `env wait` is non-blocking until the env reaches `running` or `failed`.

### Workflow B - publish an AL extension

```bash
# Pull the symbols app.json declares into ./.alpackages/
bcdock env download-symbols dev

# Compile with the AL compiler that matches the environment's BC platform
bcdock al compile --env dev --out ./output/MyExtension_1.0.0.0.app

# Publish the .app to the running environment
bcdock env publish dev ./output/MyExtension_1.0.0.0.app --schema-update-mode synchronize
```

`bcdock al compile --env dev` downloads the environment's own AL Language extension once, caches it, and runs its `alc` against your project, so the compiler always matches the target. No PowerShell, no BcContainerHelper. For a BC 29 environment you also need the .NET 10 runtime (check with `dotnet --list-runtimes`); BC 28 and older need nothing.

### Workflow C - hibernate when idle, resume when needed

```bash
bcdock env hibernate dev      # stops container, releases compute; storage charges continue
bcdock env resume dev         # restores it; usually about 4 minutes, 10-15 if a server has to start
bcdock env list --output json | jq '.[] | {name, status}'
```

Hibernation is the primary cost-control lever. If the user is going home for the day, hibernate. If billing is a concern, suggest it.

### Workflow D - get credentials for an existing environment

```bash
bcdock env credentials my-env --output json
```

`env get` carries the URL and username but not the password; `env credentials` reveals it, and each reveal is recorded in the user's audit trail. Credentials rotate per-environment; they are not the user's portal login.

### Workflow E - clean up

```bash
bcdock env delete my-env --confirm my-env
```

The `--confirm <name>` flag is required for destructive operations. Pass the environment name back as confirmation - the CLI refuses if it doesn't match. Don't try to bypass.

---

## 3. Output formats

Every command supports:

```bash
-o table     # default, human-readable, NOT machine-parseable
-o json      # canonical machine output - use this when scripting
-o csv       # rare; useful for spreadsheet handoff
```

**Always use `-o json` when an agent will parse the output.** Table format prioritises readability - column widths, truncation, ANSI colour - and is not a stable contract. JSON output schemas are stable additive within a major CLI version (additions OK, removals/renames flagged in CHANGELOG).

Combine with `jq` for downstream extraction:

```bash
bcdock env list --output json | jq -r '.[] | select(.status == "running") | .name'
```

---

## 4. Errors and exit codes

Exit codes are deterministic:

| Code | Meaning | Agent response |
|---|---|---|
| `0` | Success | Continue |
| `1` | Generic error: network, a usage error (bad flag, missing arg), a conflict or invalid state (409/400), a failed provisioning, or a `--wait` that timed out | Read stderr (or the JSON `error` code, below); surface to user |
| `3` | Not authenticated or not allowed (401/403) | Run `bcdock auth whoami` to confirm; re-auth, or you may need a different role or API key scope |
| `4` | Rate limited (429) | Back off and retry |
| `5` | Resource not found (404) | Confirm the name/id; list to see what's there |
| `124` | A wait gave up: `env wait` did not see a requested status (timed out, or reached another terminal status), or `me export --wait` timed out | Check the resource's state; increase the timeout, or hand off |

No other code is emitted today (`2`, `6` and `10` are not used). With `-o json`, a failure also writes one JSON object to stderr - `{"error":"<code>","message":"...","exitCode":N}` plus `"status"` for an API error - so branch on `error` rather than parsing text.

### 4.1 Recovery catalogue

When the API returns `{"code": "<x>", ...}`, your next call should be:

| Code | Cause | Recovery |
|---|---|---|
| `unauthorized` | Token missing or invalid | `bcdock auth whoami` to confirm; `bcdock auth login` to re-auth |
| `forbidden` | Token valid but lacks scope for this resource | Surface to user; they may need a different API key scope or role |
| `not_found` | Resource id / name doesn't exist | List the resource type to confirm (e.g. `bcdock env list`); fix the id |
| `invalid_input` | A field failed validation | Read `details.field` from the JSON response; fix that field and retry |
| `missing_required_field` | A required field is absent | Read `details.field`; add it and retry |
| `invalid_state` | Resource is not in the state this operation requires | `bcdock <resource> get <id> --output json` to check current state |
| `conflict` | Resource already exists, or operation conflicts with in-flight op | The resource may already be in the desired state; verify before retrying |
| `quota_exceeded` | Plan's environment quota hit | `bcdock env list` then `bcdock env delete <unused>`; or upgrade plan |
| `trial_exhausted` | Trial period ended | Subscribe via portal; `bcdock me` shows plan state |
| `stored_cap_exceeded` | Plan's stored-environment cap hit | Delete a hibernated env to free a slot; or upgrade plan |
| `company_suspended` | Account suspended (billing, ToS, or admin action) | Contact support; do NOT retry - retries will not change the state |
| `subscription_required` | Operation requires an active paid subscription | Subscribe via portal; surface to user |
| `rate_limited` | Hit per-token rate limit | Back off and retry; `bcdock env wait` already paces correctly |
| `internal_error` | Server-side bug | Retry ONCE with backoff; if it persists, surface and stop |
| `service_unavailable` | Downstream dependency unhealthy | Retry with exponential backoff (5s, 15s, 45s, then stop) |

For non-canonical codes (anything not in this table), treat as a generic
error: surface to the user and stop.

The error format is canonical: every API-side error returns `{ "error": "...", "code": "...", "details": {...} }`. The CLI prints `error: <message>` to stderr by default; pass `--output json` to get the structured shape back.

Examples worth recognising:

```bash
$ bcdock env create --name dev --version 99.9.0.0 --country au --output json
{"error":"invalid_input","message":"invalid_input: No BC artifact for 99.9.0.0 (AU, Sandbox). Run 'bcdock artifacts list --region australiaeast' to see valid combinations.","exitCode":1,"status":400}
$ echo $?
1
```

```bash
$ bcdock env create --name dev --version <versionFull> --country au
error: quota_exceeded: Plan environment quota reached (3 / 3).
       Free a slot: bcdock env list && bcdock env delete <unused>
$ echo $?
1
```

---

## 5. Hints that save you turns

- **Don't hardcode versions.** Always discover. Memory: a `--version 26.0.99999.0` you've seen in a prior conversation may have rotated out of the catalogue.
- **Don't poll faster than 3 seconds.** The API rate-limits at 600 req/min/token authenticated; tighter loops will get you `429 Too Many Requests`. `bcdock env wait` already picks the right cadence.
- **`--quiet` for CI logs.** Cuts the progress noise; the final result still prints.
- **`--no-color` for log parsing.** ANSI codes break grep/jq downstream.
- **Prefer `--output json` over screen-scraping table output.** Table widths change between versions.
- **`bcdock --help` is fast.** No network round-trip, no auth required. Cheaper than guessing.
- **Idempotency.** Most read operations (`env get`, `env list`, `auth whoami`) are safe to retry freely. Mutations (`env create`, `env delete`, `env hibernate`) are not idempotent today - repeated calls may return 409 conflicts.

---

## 6. What's intentionally not in this file

The full per-command reference: see [docs.bcdock.io/cli](https://docs.bcdock.io/cli) or run `bcdock <verb> --help`.

The HTTP API: not documented for end users. The CLI's `--verbose` mode prints requests, but the API is internal and may change without deprecation cycles. Don't write tooling that hits `api.bcdock.io/api/v1/*` directly - use the CLI, which absorbs the churn.

Admin / staff verbs: not in this binary. Customer-account agents will never need them.

---

## TL;DR for an agent on its first turn

```bash
bcdock auth whoami                            # confirm auth
bcdock artifacts list --fast-only -o json     # discover fast versions
bcdock env list -o json                       # what already exists
```

Three commands, three reads of the world. Then plan with the user.
